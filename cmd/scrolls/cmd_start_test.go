package main

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/managed"
	"scrolls/internal/storage/datalock"
)

// The installed copy runs the production CLI, including its normal signal
// handling. Only copies named like a release run outside the test harness.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if name == "scrolls" || name == "scrolls.exe" {
		version = "v1.2.3"
		revision = strings.Repeat("a", 40)
		installKey = func(string) (*mldsa.PublicKey, error) {
			key, err := base64.StdEncoding.DecodeString(os.Getenv("SCROLLS_TEST_PUBLIC"))
			if err != nil {
				return nil, err
			}
			return mldsa.NewPublicKey(mldsa.MLDSA65(), key)
		}
		if len(os.Args) >= 2 && os.Args[1] == "update" && os.Getenv("SCROLLS_TEST_SOURCE") != "" {
			testUpdateCommand()
		}
		if len(os.Args) == 2 && os.Args[1] == "rollback" && os.Getenv("SCROLLS_TEST_CRASH") != "" {
			testRollbackCommand()
		}
		if len(os.Args) == 2 && os.Args[1] == "_managed" && os.Getenv(dropACK) != "" {
			go exitBeforeACK(os.Getenv(dropACK))
		}
		main()
	}
	os.Exit(m.Run())
}

func testRelease(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	t.Setenv(config.EnvHarnessToken, "synthetic-launch-h")
	t.Setenv(config.EnvAgentToken, "synthetic-launch-a")
	t.Setenv(config.EnvDataDir, "")
	t.Setenv(config.EnvListen, "")
	t.Setenv(config.EnvMaxArtifactMB, "")
	t.Chdir(t.TempDir())
	root, err := managed.RootDir()
	if err != nil || !strings.HasPrefix(root, base+string(filepath.Separator)) {
		t.Fatal("expected isolated root")
	}
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "Пример CLI")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "scrolls")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("test data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	signTestRelease(t, dir)
	return exe
}

func checkCommand(t *testing.T, cmd *exec.Cmd, code int, expected string) {
	t.Helper()
	output, err := cmd.CombinedOutput()
	if strings.Contains(string(output), "synthetic-") {
		t.Fatal("CLI disclosed credentials")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || !strings.Contains(string(output), expected) {
		t.Fatalf("%s: want %d and %q, got %v, output %s", cmd.Args[1], code, expected, err, output)
	}
}

func TestManagedCommands(t *testing.T) {
	exe := testRelease(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := func(code int, want string, args ...string) {
		t.Helper()
		checkCommand(t, exec.CommandContext(ctx, exe, args...), code, want)
	}
	command(5, "absent", "status")
	command(0, "absent", "stop")
	command(0, "Usage:", "stop", "-h")
	command(2, "invalid stop", "stop", "--force")
	command(0, "Usage:", "status", "--help")
	command(0, "Usage:", "start", "-h")
	command(2, "invalid status", "status", "unexpected")
	command(2, "invalid start", "start", "--listen", "bad")
	command(0, "Installed", "install", "--listen", "127.0.0.1:0")
	current, err := managed.Load()
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(current.Root, "bin", filepath.Base(exe))
	command(3, "stopped", "status")
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	checkFree := func() {
		lock, err := datalock.Acquire(current.Profile.DataDir)
		if err != nil {
			t.Fatal(err)
		}
		lock.Close()
	}
	checkFree()

	inspect := func() managed.Instance {
		i, err := current.Inspect(ctx)
		if err != nil || i.State != "running" {
			t.Fatalf("not running: %v", err)
		}
		return i
	}
	crash := func(i managed.Instance) {
		now, err := current.Inspect(context.Background())
		if err != nil || now.InstanceID != i.InstanceID || now.PID != i.PID {
			return
		}
		p, err := os.FindProcess(i.PID)
		if err != nil {
			t.Error(err)
			return
		}
		defer p.Release()
		if err := p.Kill(); err != nil {
			t.Error(err)
			return
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			lock, err := datalock.Acquire(filepath.Join(current.Root, "run"))
			if err == nil {
				lock.Close()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error("child still holds the run lock")
	}
	defer func() {
		if i, err := current.Inspect(context.Background()); err == nil && i.State == "running" {
			crash(i)
		}
	}()
	// The two launcher processes both exit, taking their original stdin,
	// stdout and stderr with them. The detached server must remain usable.
	observers, cancelObservers := context.WithCancel(ctx)
	defer cancelObservers()
	const readers = 4
	results := make(chan error, readers)
	for range readers {
		go func() {
			for observers.Err() == nil {
				i, err := current.Inspect(ctx)
				if err != nil {
					results <- err
					return
				}
				if i.State != "stopped" && i.State != "starting" && i.State != "running" {
					results <- errors.New("unexpected status during startup")
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			results <- nil
		}()
	}
	first := exec.CommandContext(ctx, exe, "start")
	second := exec.CommandContext(ctx, exe, "start")
	var firstOut bytes.Buffer
	first.Stdout = &firstOut
	first.Stderr = &firstOut
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	checkCommand(t, second, 0, "running")
	if err := first.Wait(); err != nil || !strings.Contains(firstOut.String(), "running") || strings.Contains(firstOut.String(), "synthetic-") {
		t.Fatalf("first start failed: %v", err)
	}
	cancelObservers()
	for range readers {
		if err := <-results; err != nil {
			t.Errorf("concurrent status during startup: %v", err)
		}
	}
	i := inspect()
	command(0, i.Listen, "status")
	command(0, i.Listen, "start")
	command(1, "start failed", "start", "--set-tokens")
	command(1, "start failed", "start", "--max-artifact-mb", "25")
	command(1, "start failed", "start", "--listen", busy.Addr().String())
	t.Setenv(config.EnvHarnessToken, "synthetic-other-h")
	command(1, "start failed", "start")
	t.Setenv(config.EnvHarnessToken, "synthetic-launch-h")
	if inspect().InstanceID != i.InstanceID {
		t.Fatal("start replaced a live instance")
	}
	if l, err := datalock.Acquire(i.DataDir); !errors.Is(err, datalock.ErrBusy) {
		if l != nil {
			l.Close()
		}
		t.Fatal("data lock not held")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+i.Listen+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || !bytes.Contains(body, []byte("/assets/")) {
		t.Fatal("embedded dashboard unavailable")
	}
	checkRoleAccess(t, ctx, i.Listen, "synthetic-launch-h", "synthetic-launch-a")
	// A live owner can become unhealthy after a reindex. It must remain
	// identifiable for shutdown without being reported as ready.
	broken := filepath.Join(i.DataDir, "projects", "fixture", "tickets", "FIXTURE-001.md")
	if err := os.MkdirAll(filepath.Dir(broken), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("---\ntype: ticket\nid: [broken\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reindex := func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+i.Listen+"/admin/reindex", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer synthetic-launch-h")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("reindex returned %d", resp.StatusCode)
		}
	}
	reindex()
	command(1, "degraded", "status")
	command(1, "start failed", "start")
	if inspect().InstanceID != i.InstanceID {
		t.Fatal("lost degraded instance")
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	reindex()
	command(0, i.Listen, "status")
	command(0, i.Listen, "start")
	path := filepath.Join(current.Root, "run", "instance.json")
	for _, file := range []string{path, current.LogPath()} {
		raw, err := os.ReadFile(file)
		if err != nil || bytes.Contains(raw, []byte("synthetic-")) {
			t.Fatal("missing or unsafe process output")
		}
	}
	// A changed PID cannot authorize another live process, even though the
	// actual Scrolls HTTP endpoint is still reachable.
	func() {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Error(err)
			}
		}()
		forged := i
		forged.PID = os.Getpid()
		data, err := json.Marshal(forged)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		command(1, "failed", "status")
		command(1, "start failed", "start")
		command(1, "stop failed", "stop")
		forged = i
		forged.Control = busy.Addr().String()
		data, err = json.Marshal(forged)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		// A different local service cannot complete the control handshake.
		go func() {
			if conn, err := busy.Accept(); err == nil {
				conn.Close()
			}
		}()
		command(1, "stop failed", "stop")
	}()
	if inspect().InstanceID != i.InstanceID {
		t.Fatal("invalid stop affected the live server")
	}
	crash(i)
	checkFree()
	command(1, "failed", "status")
	command(0, "stopped", "stop")
	command(1, "start failed", "start", "--listen", busy.Addr().String())
	command(1, "failed", "status")
	checkFree()
	command(0, "running", "start")
	next := inspect()
	if next.InstanceID == i.InstanceID {
		t.Fatal("reused stale identity")
	}
	checkRoleAccess(t, ctx, next.Listen, "synthetic-launch-h", "synthetic-launch-a")
	command(0, "stopped", "stop")
	checkFree()
	command(3, "stopped", "status")
}
