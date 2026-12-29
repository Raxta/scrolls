package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/config"
	"scrolls/internal/domain"
	"scrolls/internal/storage/datalock"
	"scrolls/internal/storage/fsrepo"
)

// Each child waits for a byte so two fully initialized processes can
// race. EOF requests graceful shutdown on all platforms.
func TestWriterProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[1] != "-test.run=^TestWriterProcess$" || os.Args[2] != "--" {
		return
	}
	fmt.Println("waiting for start")
	if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	env := mapEnv(map[string]string{config.EnvHarnessToken: "test-h", config.EnvAgentToken: "test-a"})
	os.Exit(run(ctx, os.Args[3:], env, slog.New(slog.NewJSONHandler(os.Stderr, nil))))
}

type writerProcess struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	log  syncBuffer
	done chan struct{}
}

func writer(t *testing.T, command, dir string, extra ...string) *writerProcess {
	t.Helper()
	args := []string{"-test.run=^TestWriterProcess$", "--", command, "--data-dir", dir}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	p := &writerProcess{cmd: exec.CommandContext(ctx, os.Args[0], append(args, extra...)...), done: make(chan struct{})}
	p.cmd.Stdout, p.cmd.Stderr = &p.log, &p.log
	var err error
	p.in, err = p.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-p.done
	})
	if !p.waitFor("waiting for start") {
		t.Fatalf("child failed to start: %s", p.log.String())
	}
	return p
}

func (p *writerProcess) start(t *testing.T) {
	t.Helper()
	if _, err := p.in.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
}

func (p *writerProcess) waitFor(msg string) bool {
	for !strings.Contains(p.log.String(), msg) {
		select {
		case <-p.done:
			return strings.Contains(p.log.String(), msg)
		case <-time.After(10 * time.Millisecond):
		}
	}
	return true
}

func (p *writerProcess) expectExit(t *testing.T, code int, msg string) {
	t.Helper()
	<-p.done
	if p.cmd.ProcessState.ExitCode() != code || !strings.Contains(p.log.String(), msg) {
		t.Fatalf("want exit %d and %q, got %v: %s", code, msg, p.cmd.ProcessState, p.log.String())
	}
}

func seedStore(t *testing.T, dir string) func() {
	t.Helper()
	repo, err := fsrepo.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, _, err = repo.WriteProject(&domain.Project{ID: "demo", Prefix: "DEMO", Title: "Demo",
		Status: domain.ProjectStatusActive, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.NewLogger(t.Context(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Log(t.Context(), domain.AuditEvent{Action: "create_project"}); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, name := range []string{filepath.Join(dir, "projects", "demo", "project.md"), log.EventsPath()} {
		before[name], err = os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		for name, want := range before {
			if got, err := os.ReadFile(name); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("changed file %s, read error: %v", name, err)
			}
		}
	}
}

func TestMaintenanceLockPrecedesInitialization(t *testing.T) {
	dir := t.TempDir()
	lock, err := datalock.Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// Preserve the missing components so the command must normalize
	// the path before creating any directories.
	for _, path := range []string{dir, dir + filepath.FromSlash("/projects/new/../..")} {
		for _, cmd := range []string{"serve", "reindex"} {
			p := writer(t, cmd, path)
			p.start(t)
			p.expectExit(t, 1, datalock.ErrBusy.Error())
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("%s %q: expected empty directory: %v, %v", cmd, path, entries, err)
			}
		}
	}
}

func TestConcurrentDataWriters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	unchanged := seedStore(t, dir)
	alias := filepath.Join(filepath.Dir(dir), "alias")
	if runtime.GOOS == "windows" {
		alias = filepath.Join(filepath.Dir(dir), "STORE")
		if _, err := os.Stat(alias); err != nil {
			alias = dir + string(os.PathSeparator) + "."
		}
	} else if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}

	const ready = "starting scrolls server"
	first := writer(t, "serve", dir, "--listen", "127.0.0.1:0")
	second := writer(t, "serve", alias, "--listen", "127.0.0.1:0")
	first.start(t)
	second.start(t)
	if !first.waitFor(ready) {
		first, second = second, first
	}
	if !first.waitFor(ready) {
		t.Fatalf("no winner: %s, %s", first.log.String(), second.log.String())
	}
	second.expectExit(t, 1, datalock.ErrBusy.Error())
	unchanged()

	otherDir := t.TempDir()
	other := writer(t, "serve", otherDir, "--listen", "127.0.0.1:0")
	other.start(t)
	if !other.waitFor(ready) {
		t.Fatal(other.log.String())
	}
	for _, dir := range []string{alias, otherDir} {
		blocked := writer(t, "reindex", dir)
		blocked.start(t)
		blocked.expectExit(t, 1, datalock.ErrBusy.Error())
	}
	unchanged()
	_ = other.in.Close()
	other.expectExit(t, 0, "server stopped cleanly")
	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-first.done
	for _, d := range []string{dir, otherDir, alias} {
		ok := writer(t, "reindex", d)
		ok.start(t)
		ok.expectExit(t, 0, "reindex completed")
	}
	unchanged()
}

func TestStartupFailureReleasesDirectory(t *testing.T) {
	dir := t.TempDir()
	unchanged := seedStore(t, dir)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := writer(t, "serve", dir, "--listen", ln.Addr().String())
	busy.start(t)
	busy.expectExit(t, 1, "failed to bind listen address")
	unchanged()

	db := filepath.Join(dir, fsrepo.DirIndex, "index.db")
	if err := os.Mkdir(db, 0o700); err != nil {
		t.Fatal(err)
	}
	// Exercise cleanup without relying on process exit to release the lock.
	env := mapEnv(map[string]string{config.EnvHarnessToken: "test-h", config.EnvAgentToken: "test-a"})
	for _, cmd := range [][]string{{"serve", "--listen", "127.0.0.1:0"}, {"reindex"}} {
		var logs bytes.Buffer
		code := run(t.Context(), append(cmd, "--data-dir", dir), env, testLogger(&logs))
		if code != 1 || !strings.Contains(logs.String(), "failed to open sqlite index") {
			t.Fatalf("unexpected failure: %d %s", code, logs.String())
		}
		unchanged()
	}
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	retry := writer(t, "reindex", dir)
	retry.start(t)
	retry.expectExit(t, 0, "reindex completed")
	unchanged()
}
