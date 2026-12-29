package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/managed"
	"scrolls/internal/storage/datalock"
)

func testRollbackCommand() {
	point := os.Getenv("SCROLLS_TEST_CRASH")
	if point == "lost-ack" {
		os.Exit(runRollback(context.Background(), nil, slog.Default(), lostACKWriter{}))
	}
	os.Exit(runRollback(context.Background(), nil, slog.Default(), &crashWriter{point: point}))
}

// The restored child exits itself after the launcher saves writes_allowed.
// Keep the launcher alive so it must choose between both held data locks.
const dropACK = "GO_TEST_ROLLBACK_DROP_ACK"

func exitBeforeACK(marker string) {
	for {
		if _, err := os.Stat(marker); err == nil {
			os.Exit(86)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type lostACKWriter struct{}

func (lostACKWriter) Write(b []byte) (int, error) {
	marker := os.Getenv(dropACK)
	if marker != "" && strings.Contains(string(b), "Allowing client writes") {
		root, err := managed.RootDir()
		if err != nil || os.Unsetenv(dropACK) != nil || os.WriteFile(marker, nil, 0600) != nil {
			os.Exit(87)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			busy, err := datalock.Busy(filepath.Join(root, "run"))
			if err != nil || time.Now().After(deadline) {
				os.Exit(87)
			}
			if !busy {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return os.Stdout.Write(b)
}

func seedRollback(t *testing.T, addr string) {
	t.Helper()
	session, err := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "rollback-test", Version: "1"}, nil).Connect(t.Context(), &sdkmcp.StreamableClientTransport{
		Endpoint: "http://" + addr + "/mcp/harness", HTTPClient: &http.Client{Transport: stopTestTransport{}, Timeout: 10 * time.Second},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, args map[string]any) string {
		t.Helper()
		args["actor"], args["run_id"] = "tester", "rollback-fixture"
		if name != "create_project" {
			args["project"] = "before"
		}
		r, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || r.IsError {
			t.Fatalf("%s failed: %v", name, err)
		}
		if name == "create_ticket" || name == "create_doc" {
			var obj struct{ Revision string }
			if json.Unmarshal([]byte(r.Content[0].(*sdkmcp.TextContent).Text), &obj) != nil || obj.Revision == "" {
				t.Fatalf("missing %s revision", name)
			}
			return obj.Revision
		}
		return ""
	}
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "proof.bin"), []byte{1, 2, 0, 255}, 0600); err != nil {
		t.Fatal(err)
	}
	call("create_project", map[string]any{"id": "before", "prefix": "EX", "title": "Before", "workspace_root": ws})
	ticket := call("create_ticket", map[string]any{"title": "Check restore", "assignee": "sam", "status": "in_progress"})
	call("collect_ticket_artifacts", map[string]any{"ticket_id": "EX-001", "expected_revision": ticket, "mode": "copy", "items": []map[string]any{{"path": "proof.bin"}}})
	doc := call("create_doc", map[string]any{"doc_id": "docs/guide", "title": "Guide", "body": "Initial version"})
	call("append_doc", map[string]any{"doc_id": "docs/guide", "content": "Second version", "expected_revision": doc})
}

func compareRollback(t *testing.T, backup, actual string) {
	t.Helper()
	var s managed.Snapshot
	raw, err := os.ReadFile(filepath.Join(backup, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &s) != nil || !s.Verified || len(s.Files) == 0 {
		t.Fatal("incomplete snapshot")
	}
	for _, f := range s.Files {
		for _, dir := range []string{filepath.Join(backup, "data"), actual} {
			if dir == actual && strings.HasPrefix(f.Path, "_index/") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, f.Path))
			if err != nil || int64(len(b)) != f.Size || fmt.Sprintf("%x", sha256.Sum256(b)) != f.SHA256 {
				t.Fatalf("changed %s: %v", f.Path, err)
			}
		}
	}
}

func TestRollbackProcess(t *testing.T) {
	browser, err := filepath.Abs("../../web/browser/rollback.mjs")
	if err != nil {
		t.Fatal(err)
	}
	source := buildCandidate(t)
	key := os.Getenv("SCROLLS_TEST_PUBLIC")
	for _, point := range []string{"running", "fresh", "stopped", "rollback-busy", "lost-ack", "Saved later writes", "Selected the data profile", "Selected the installation record", "Checking the first startup", "Allowing client writes", "Finalizing maintenance"} {
		t.Run(point, func(t *testing.T) {
			exe := testRelease(t)
			ctx := t.Context()
			command := func(bin, answer, crash string, code int, want string, args ...string) {
				t.Helper()
				cmd := exec.CommandContext(ctx, bin, args...)
				cmd.Stdin = strings.NewReader(answer + "\n")
				cmd.Env = append(os.Environ(), "SCROLLS_TEST_CRASH="+crash)
				checkCommand(t, cmd, code, want)
			}
			command(exe, "", "", 0, "Installed", "install", "--listen", "127.0.0.1:0")
			original, err := managed.Load()
			if err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(original.Root, "bin", filepath.Base(exe))
			if point == "running" {
				command(entry, "", "", 0, "--snapshot", "rollback", "--help")
				command(entry, "", "", 2, "invalid rollback", "rollback", "--snapshot")
				command(entry, "", "", 1, "missing or invalid snapshot", "rollback")
				command(entry, "", "", 1, "missing or invalid snapshot", "rollback", "--snapshot", "../bad")
			}
			defer func() { _ = exec.Command(exe, "stop").Run() }()
			start := func(c managed.Current) managed.Instance {
				command(entry, "", "", 0, "running", "start", "--max-artifact-mb", "7")
				active, err := c.Inspect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return active
			}
			var active managed.Instance
			if point != "fresh" {
				active = start(original)
				if point == "running" {
					seedRollback(t, active.Listen)
				} else {
					createUpdateProject(t, active.Listen, "before")
				}
			}
			t.Setenv("SCROLLS_TEST_SOURCE", source)
			t.Setenv("SCROLLS_TEST_PUBLIC", key)
			command(entry, "yes", "", 0, "Updated to v1.2.4", "update")
			newer, err := managed.Load()
			if err != nil {
				t.Fatal(err)
			}
			if point == "fresh" {
				active = start(newer)
			}
			createUpdateProject(t, active.Listen, "after")
			id := newer.Installation.PreviousSnapshot
			base := filepath.Join(newer.Root, "backups")
			snap := filepath.Join(base, id)
			oldDir := original.Profile.DataDir
			after := filepath.Join("projects", "after", "project.md")
			want := "v1.2.3"
			switch point {
			case "fresh":
				command(entry, "yes", "", 0, "Rollback complete", "rollback")
			case "running":
				check := func(code int, msg string) {
					command(entry, "yes", "", code, msg, "rollback")
				}
				state, err := newer.Inspect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{snap, filepath.Join(snap, "manifest.json"), filepath.Join(snap, filepath.Base(exe)), filepath.Join(newer.Root, "versions", "v1.2.3", filepath.Base(exe))} {
					if err := os.Rename(name, name+".away"); err != nil {
						t.Fatal(err)
					}
					check(1, "rollback failed")
					if err := os.Rename(name+".away", name); err != nil {
						t.Fatal(err)
					}
				}
				for _, name := range []string{filepath.Join(snap, "manifest.json"), filepath.Join(snap, "data", "projects", "before", "project.md")} {
					before, err := os.ReadFile(name)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte("bad"), 0600); err != nil {
						t.Fatal(err)
					}
					check(1, "rollback failed")
					if err := os.WriteFile(name, before, 0600); err != nil {
						t.Fatal(err)
					}
				}
				manifest := filepath.Join(snap, "manifest.json")
				raw, err := os.ReadFile(manifest)
				if err != nil {
					t.Fatal(err)
				}
				for _, change := range []func(*managed.Snapshot){
					func(s *managed.Snapshot) { s.Verified = false },
					func(s *managed.Snapshot) { s.Installation.InstallID = "foreign" },
					func(s *managed.Snapshot) { s.Installation.DataFormat++ },
					func(s *managed.Snapshot) { s.Profile.ProfileID = "foreign" },
				} {
					var s managed.Snapshot
					if err := json.Unmarshal(raw, &s); err != nil {
						t.Fatal(err)
					}
					change(&s)
					data, err := json.MarshalIndent(s, "", "  ")
					if err != nil || os.WriteFile(manifest, append(data, '\n'), 0600) != nil {
						t.Fatal("failed to modify test manifest")
					}
					check(1, "expected a verified, compatible snapshot")
				}
				if err := os.WriteFile(manifest, raw, 0600); err != nil {
					t.Fatal(err)
				}
				command(entry, "no", "", 1, "rollback canceled", "rollback", "--snapshot", id)
				if still, err := newer.Inspect(ctx); err != nil || still.InstanceID != state.InstanceID {
					t.Fatal("stopped before confirmation")
				}
				if entries, err := os.ReadDir(base); err != nil || len(entries) != 1 {
					t.Fatal("unexpected backup")
				}
				check(0, "Rollback complete")
			case "stopped":
				command(entry, "", "", 0, "stopped", "stop")
				command(entry, "yes", "", 0, "Rollback complete", "rollback", "--snapshot", id)
			case "rollback-busy":
				command(exe, "yes", point, 1, "Recovering v1.2.4", "rollback")
				want = "v1.2.4"
			case "lost-ack":
				t.Setenv(dropACK, filepath.Join(t.TempDir(), "drop"))
				command(exe, "yes", point, 1, "Recovering v1.2.3", "rollback")
				t.Setenv(dropACK, "")
			default:
				command(exe, "yes", point, 85, point, "rollback")
				var op struct {
					Writes bool `json:"writes_allowed"`
					Target struct{ Profile managed.Profile }
				}
				b, err := os.ReadFile(filepath.Join(newer.Root, "state", "recovery.json"))
				if err != nil || json.Unmarshal(b, &op) != nil || op.Target.Profile.DataDir == "" || op.Target.Profile.DataDir == oldDir {
					t.Fatal("invalid recovery record")
				}
				if !op.Writes {
					want = "v1.2.4"
				}
				if point == "Finalizing maintenance" {
					createUpdateProject(t, active.Listen, "accepted")
				}
				if point == "Checking the first startup" || point == "Allowing client writes" {
					deadline := time.Now().Add(10 * time.Second)
					for {
						busy, err := datalock.Busy(op.Target.Profile.DataDir)
						if err != nil || time.Now().After(deadline) {
							t.Fatal("child did not exit")
						}
						if !busy {
							break
						}
						time.Sleep(25 * time.Millisecond)
					}
				}
				if point == "Selected the data profile" {
					command(exe, "", "Selected the data profile", 85, "Selected the data profile", "rollback")
				}
				command(exe, "", "", 0, "Recovered "+want, "rollback")
			}
			current, err := managed.Load()
			if err != nil || current.Installation.Tag != want {
				t.Fatalf("wrong selection %s: %v", current.Installation.Tag, err)
			}
			if _, err := os.Stat(filepath.Join(oldDir, after)); err != nil {
				t.Fatal(err)
			}
			state, err := current.Inspect(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if point == "stopped" {
				if state.State != "stopped" {
					t.Fatal("restarted stopped server")
				}
			} else if state.State != "running" || state.Listen != active.Listen || state.MaxArtifactMB != 7 {
				t.Fatal("wrong run state")
			}
			if want == "v1.2.4" {
				if current.Profile != newer.Profile {
					t.Fatal("wrong profile after failure")
				}
				return
			}
			dir := current.Profile.DataDir
			if dir == oldDir || current.Installation.RestoredSnapshot != id || current.Installation.PreservedSnapshot == "" {
				t.Fatal("missing restoration details")
			}
			if _, err := os.Stat(filepath.Join(dir, after)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("later write in restored directory")
			}
			if _, err := os.Stat(filepath.Join(dir, "_index", "index.db")); err != nil {
				t.Fatal(err)
			}
			saved := filepath.Join(base, current.Installation.PreservedSnapshot)
			if _, err := os.Stat(filepath.Join(saved, "data", after)); err != nil {
				t.Fatal(err)
			}
			compareRollback(t, saved, oldDir)
			if point == "fresh" {
				if entries, err := os.ReadDir(filepath.Join(snap, "data")); err != nil || len(entries) != 0 {
					t.Fatal("the pre-start snapshot changed")
				}
				if entries, err := os.ReadDir(filepath.Join(dir, "projects")); err != nil || len(entries) != 0 {
					t.Fatal("expected a newly initialized empty store")
				}
				checkRoleAccess(t, ctx, active.Listen, "synthetic-launch-h", "synthetic-launch-a")
				createUpdateProject(t, active.Listen, "newwork")
			} else if point == "Finalizing maintenance" {
				if _, err := os.Stat(filepath.Join(dir, "projects", "accepted", "project.md")); err != nil {
					t.Fatal(err)
				}
			} else {
				compareRollback(t, snap, dir)
			}
			if point == "running" {
				checkRoleAccess(t, ctx, active.Listen, "synthetic-launch-h", "synthetic-launch-a")
				t.Run("browser", func(t *testing.T) {
					if os.Getenv("SCROLLS_BROWSER") == "" {
						t.Skip("set SCROLLS_BROWSER to verify rollback with Chromium")
					}
					if out, err := exec.CommandContext(ctx, "node", browser, "http://"+active.Listen).CombinedOutput(); err != nil {
						t.Fatalf("browser: %v %s", err, out)
					}
				})
				createUpdateProject(t, active.Listen, "newwork")
				command(entry, "", "", 0, "Already restored", "rollback")
				command(entry, "", "", 0, "Already restored", "rollback", "--snapshot", id)
				command(entry, "yes", "", 0, "Updated to v1.2.4", "update")
				again, err := managed.Load()
				if err != nil || again.Profile != current.Profile || again.Installation.RestoredSnapshot != "" || again.Installation.PreviousSnapshot == id {
					t.Fatal("bad update after rollback")
				}
				if _, err := os.Stat(filepath.Join(dir, "projects", "newwork", "project.md")); err != nil {
					t.Fatal(err)
				}
				command(entry, "", "", 0, "stopped", "stop")
				command(exe, "yes", "", 0, "Removed Scrolls", "uninstall")
				for _, path := range []string{dir, oldDir, saved, snap} {
					if _, err := os.Stat(path); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
