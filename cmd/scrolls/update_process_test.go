package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/config"
	"scrolls/internal/managed"
	"scrolls/internal/release"
	"scrolls/internal/storage/datalock"
)

// The copied old release uses only the fixture transport. Abrupt exit from
// the progress writer leaves the journal and OS handles exactly as a crash.
type crashWriter struct {
	point string
	busy  net.Listener
}

func (w *crashWriter) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	point := w.point
	if point == "busy" || point == "rollback-busy" {
		version := "v1.2.4"
		if point == "rollback-busy" {
			version = "v1.2.3"
		}
		if addr, ok := strings.CutPrefix(string(p), "Starting "+version+" on "); ok {
			w.busy, err = net.Listen("tcp", strings.TrimSpace(addr))
			if err != nil {
				os.Exit(86)
			}
		}
		if strings.HasPrefix(string(p), "Recovering") && w.busy != nil {
			w.busy.Close()
		}
		return n, err
	}
	if point != "" && strings.Contains(string(p), point) {
		if point == "Checking the first startup" {
			c, err := managed.Load()
			if err != nil {
				os.Exit(86)
			}
			i, err := c.Inspect(context.Background())
			if err != nil || i.State != "starting" {
				os.Exit(86)
			}
			cmd := exec.Command(filepath.Join(c.Root, "bin", filepath.Base(os.Args[0])), "status")
			output, _ := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 4 || !bytes.Contains(output, []byte("State: starting")) {
				os.Exit(86)
			}
			if _, err := datalock.Acquire(c.Profile.DataDir); !errors.Is(err, datalock.ErrBusy) {
				os.Exit(86)
			}
			if _, _, _, err := managed.LockUpdate(context.Background(), nil); !errors.Is(err, datalock.ErrBusy) {
				os.Exit(86)
			}
			client := http.Client{Timeout: 3 * time.Second}
			resp, err := client.Post("http://"+i.Listen+"/mcp/harness", "application/json", nil)
			if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
				os.Exit(86)
			}
			resp.Body.Close()
		}
		os.Exit(85)
	}
	return n, err
}

func testUpdateCommand() {
	source := release.Source{Key: installKey, Transport: updateTransport(func(r *http.Request) (*http.Response, error) {
		var data []byte
		switch filepath.Base(r.URL.Path) {
		case "releases":
			data = []byte(`[{"tag_name":"v1.2.4"}]`)
		case "v1.2.4":
			data = fmt.Appendf(nil, `{"sha":%q}`, revision)
		default:
			var err error
			data, err = os.ReadFile(filepath.Join(os.Getenv("SCROLLS_TEST_SOURCE"), filepath.Base(r.URL.Path)))
			if err != nil {
				return nil, err
			}
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(data)), Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	os.Exit(runUpdate(context.Background(), os.Args[2:], slog.Default(), &crashWriter{point: os.Getenv("SCROLLS_TEST_CRASH")}, source))
}

func buildCandidate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := "scrolls"
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-ldflags", "-X main.version=v1.2.4 -X main.revision="+strings.Repeat("a", 40), "-o", filepath.Join(dir, bin), ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build release: %v %s", err, output)
	}
	if err := os.Mkdir(filepath.Join(dir, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test release"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	signTestTag(t, dir, "v1.2.4")
	return dir
}

func createUpdateProject(t *testing.T, listen, name string) {
	t.Helper()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "update-test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &sdkmcp.StreamableClientTransport{
		Endpoint: "http://" + listen + "/mcp/harness", HTTPClient: &http.Client{Transport: stopTestTransport{}, Timeout: 10 * time.Second},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "create_project", Arguments: map[string]any{
		"id": name, "prefix": strings.ToUpper(name), "title": name, "actor": "tester", "run_id": "update-test",
	}})
	if err != nil || result.IsError {
		t.Fatal("cannot seed project")
	}
}

func TestUpdateProcess(t *testing.T) {
	source := buildCandidate(t)
	key := os.Getenv("SCROLLS_TEST_PUBLIC")
	points := []string{"running", "stopped", "busy", "foreign", "Preparing the version", "Published the candidate", "Saving and testing",
		"Switching the installation", "Selected the stable", "Selected the installation",
		"Verifying the selected", "Starting v1.2.4", "Checking the first startup",
		"Allowing client writes", "Finalizing maintenance"}
	if runtime.GOOS == "windows" {
		points = append(points, "Moved the running executable")
	}
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			exe := testRelease(t)
			initialKey := os.Getenv("SCROLLS_TEST_PUBLIC")
			ctx := t.Context()
			command := func(code int, want string, args ...string) {
				t.Helper()
				checkCommand(t, exec.CommandContext(ctx, exe, args...), code, want)
			}
			command(0, "Installed", "install", "--listen", "127.0.0.1:0")
			original, err := managed.Load()
			if err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(original.Root, "bin", filepath.Base(exe))
			data := original.Profile.DataDir
			candidate := filepath.Join(original.Root, "versions", "v1.2.4")
			if point == "Selected the installation" {
				saved := []byte(`{"schema":1,"harness_token":"saved-h","agent_token":"saved-a"}`)
				if err := os.WriteFile(filepath.Join(original.Root, "config", "tokens.json"), saved, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("SCROLLS_TEST_PUBLIC", key)
			t.Setenv("SCROLLS_TEST_SOURCE", source)
			running := point != "stopped"
			var listen string
			if running {
				command(0, "running", "start", "--max-artifact-mb", "7")
				defer func() { _ = exec.Command(exe, "stop").Run() }()
				instance, err := original.Inspect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				listen = instance.Listen
				createUpdateProject(t, listen, "before")
			}
			update := func(bin, answer, crash string, code int, want string) {
				t.Helper()
				cmd := exec.CommandContext(ctx, bin, "update")
				cmd.Stdin = strings.NewReader(answer + "\n")
				cmd.Env = append(os.Environ(), "SCROLLS_TEST_CRASH="+crash)
				checkCommand(t, cmd, code, want)
			}
			target := "v1.2.4"
			switch point {
			case "foreign":
				// Simulate an unrelated, byte-identical directory with the
				// correct ACL but no claim in this installation.
				update(entry, "yes", "Published the candidate", 85, "Published the candidate")
				aside := candidate + "-aside"
				if err := os.Rename(candidate, aside); err != nil {
					t.Fatal(err)
				}
				update(exe, "", "", 0, "Recovered v1.2.3")
				if err := os.Rename(aside, candidate); err != nil {
					t.Fatal(err)
				}
				update(entry, "yes", "", 1, "refusing an unowned version")
				target = "v1.2.3"
			case "busy":
				update(entry, "yes", "busy", 1, "Recovering v1.2.3")
				target = "v1.2.3"
			case "running", "stopped":
				update(entry, "no", "", 1, "update canceled")
				if _, err := os.Stat(filepath.Join(original.Root, "backups")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("cancellation created backups")
				}
				update(entry, "yes", "", 0, "Updated to v1.2.4")
			default:
				want := point
				if point == "Moved the running executable" {
					previous := filepath.Join(original.Root, "versions", "v1.2.3", filepath.Base(exe))
					want = "& '" + strings.ReplaceAll(previous, "'", "''") + "' update"
				}
				update(entry, "yes", point, 85, want)
				journal := filepath.Join(original.Root, "state", "recovery.json")
				raw, err := os.ReadFile(journal)
				if err != nil || strings.Contains(string(raw), "synthetic-") {
					t.Fatal("missing or unsafe recovery record")
				}
				var state struct {
					Writes    bool     `json:"writes_allowed"`
					Snapshots []string `json:"snapshot_ids"`
				}
				if json.Unmarshal(raw, &state) != nil || len(state.Snapshots) != 1 {
					t.Fatal("bad journal")
				}
				if !state.Writes {
					target = "v1.2.3"
				}
				// A child that missed acknowledgment exits when its pipe closes.
				if point == "Checking the first startup" || point == "Allowing client writes" {
					deadline := time.Now().Add(10 * time.Second)
					for {
						busy, err := datalock.Busy(data)
						if err != nil {
							t.Fatal(err)
						}
						if !busy {
							break
						}
						if time.Now().After(deadline) {
							t.Fatal("unacknowledged child still active")
						}
						time.Sleep(20 * time.Millisecond)
					}
				}
				if point == "Finalizing maintenance" {
					createUpdateProject(t, listen, "after")
				}
				if point == "Selected the installation" {
					command(1, "pending maintenance", "start")
					update(exe, "", "Selected the stable", 85, "Selected the stable")
					// A different shell would otherwise fall back to the
					// older pair in tokens.json.
					wrong := exec.CommandContext(ctx, exe, "update")
					for _, s := range os.Environ() {
						name, _, _ := strings.Cut(s, "=")
						if !strings.EqualFold(name, config.EnvAgentToken) && !strings.EqualFold(name, config.EnvHarnessToken) {
							wrong.Env = append(wrong.Env, s)
						}
					}
					checkCommand(t, wrong, 1, "supply the original MCP tokens")
					if busy, err := datalock.Busy(data); err != nil || busy {
						t.Fatal("unexpected server with old credentials")
					}
					update(exe, "", "Resumed the previous version", 85, "Resumed the previous version")
					createUpdateProject(t, listen, "restored")
					command(0, "stopped", "stop")
				}
				if point == "Selected the stable" {
					invalid := bytes.Replace(raw, []byte(`"writes_allowed": false,`), nil, 1)
					if err := os.WriteFile(journal, invalid, 0600); err != nil {
						t.Fatal(err)
					}
					update(exe, "", "", 1, "inconsistent recovery record")
					if err := os.WriteFile(journal, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if point == "Verifying the selected" {
					path := filepath.Join(data, "projects", "before", "project.md")
					before, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("external change"), 0600); err != nil {
						t.Fatal(err)
					}
					update(exe, "", "", 1, "Validate a separate copy")
					if got, _ := os.ReadFile(path); string(got) != "external change" {
						t.Fatal("overwrote unverified data")
					}
					if err := os.WriteFile(path, before, 0600); err != nil {
						t.Fatal(err)
					}
				}
				retry := exe
				if point == "Moved the running executable" {
					retry = filepath.Join(original.Root, "versions", "v1.2.3", filepath.Base(exe))
				}
				update(retry, "", "", 0, "Recovered "+target)
				if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("recovery remained pending")
				}
				if point != "Preparing the version" && point != "Published the candidate" && point != "Saving and testing" {
					backup := filepath.Join(original.Root, "backups", state.Snapshots[0], "data", "projects", "before", "project.md")
					if _, err := os.Stat(backup); err != nil {
						t.Fatal(err)
					}
				}
			}
			current, err := managed.Load()
			if err != nil || current.Installation.Tag != target || original.Profile != current.Profile {
				t.Fatalf("wrong pair: %v", err)
			}
			checkCommand(t, exec.CommandContext(ctx, entry, "--version"), 0, target)
			checkCommand(t, exec.CommandContext(ctx, filepath.Join(original.Root, "versions", "v1.2.3", filepath.Base(exe)), "--version"), 0, "v1.2.3")
			if running {
				active, err := current.Inspect(ctx)
				if err != nil || active.State != "running" || active.Listen != listen || active.MaxArtifactMB != 7 {
					t.Fatalf("failed resume: %v", err)
				}
				if lock, err := datalock.Acquire(data); !errors.Is(err, datalock.ErrBusy) {
					if lock != nil {
						lock.Close()
					}
					t.Fatal("competing data writer")
				}
				if _, err := os.Stat(filepath.Join(data, "projects", "before", "project.md")); err != nil {
					t.Fatal(err)
				}
				if point == "Finalizing maintenance" {
					if _, err := os.Stat(filepath.Join(data, "projects", "after", "project.md")); err != nil {
						t.Fatal(err)
					}
				}
				if point == "Selected the installation" {
					if _, err := os.Stat(filepath.Join(data, "projects", "restored", "project.md")); err != nil {
						t.Fatal(err)
					}
				}
				command(0, "stopped", "stop")
			} else {
				command(3, "stopped", "status")
			}
			if point == "foreign" || point == "busy" || point == "Published the candidate" || point == "Preparing the version" {
				remove := exec.CommandContext(ctx, exe, "uninstall")
				remove.Stdin = strings.NewReader("yes\n")
				checkCommand(t, remove, 0, "Removed Scrolls")
				for _, name := range []string{filepath.Base(exe), "LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md"} {
					_, err := os.Stat(filepath.Join(candidate, name))
					if point == "foreign" && err != nil || point != "foreign" && !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("wrong retained file ownership: %s %v", name, err)
					}
				}
				if point == "foreign" {
					return
				}
				install := exec.CommandContext(ctx, exe, "install", "--data-dir", data)
				install.Stdin = strings.NewReader("yes\n")
				install.Env = append(os.Environ(), "SCROLLS_TEST_PUBLIC="+initialKey)
				checkCommand(t, install, 0, "Installed")
			}
			if point == "running" {
				id := current.Installation.PreviousSnapshot
				if id == "" {
					t.Fatal("missing previous snapshot ID")
				}
				for _, args := range [][]string{{"uninstall"}, {"install", "--data-dir", data}} {
					cmd := exec.CommandContext(ctx, exe, args...)
					cmd.Stdin = strings.NewReader("yes\n")
					cmd.Env = append(os.Environ(), "SCROLLS_TEST_PUBLIC="+initialKey)
					checkCommand(t, cmd, 0, "")
				}
				update(entry, "yes", "", 0, "Updated to v1.2.4")
				again, err := managed.Load()
				if err != nil || again.Profile != current.Profile || again.Installation.PreviousSnapshot == id ||
					again.Installation.InstallID == current.Installation.InstallID {
					t.Fatal("unexpected reinstallation state")
				}
				for _, backup := range []string{id, again.Installation.PreviousSnapshot} {
					if _, err := os.Stat(filepath.Join(current.Root, "backups", backup, "manifest.json")); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
