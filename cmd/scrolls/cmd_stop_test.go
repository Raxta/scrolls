package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/audit"
	"scrolls/internal/managed"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/datalock"
	"scrolls/internal/storage/sqlite"
)

type stopTestTransport struct{}

func (stopTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer synthetic-launch-h")
	return http.DefaultTransport.RoundTrip(r)
}

func TestStopDuringMCPWrite(t *testing.T) {
	exe := testRelease(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	command := func(code int, want string, args ...string) {
		t.Helper()
		checkCommand(t, exec.CommandContext(ctx, exe, args...), code, want)
	}
	command(0, "Installed", "install", "--listen", "127.0.0.1:0")
	current, err := managed.Load()
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(current.Root, "bin", filepath.Base(exe))
	command(0, "running", "start")
	defer func() { _ = exec.Command(exe, "stop").Run() }()
	i, err := current.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "stop-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:   "http://" + i.Listen + "/mcp/harness",
		HTTPClient: &http.Client{Transport: stopTestTransport{}, Timeout: 20 * time.Second},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// Pause the real MCP call between the Markdown write and the SQLite
	// update. The CLI may time out, but the child must finish this call.
	dbPath := filepath.Join(i.DataDir, "_index", "index.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SQL().ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "create_project", Arguments: map[string]any{
			"actor": "tester", "run_id": "stop-test", "id": "example", "prefix": "EXAMPLE", "title": "Example",
		}})
		if err == nil && result.IsError {
			err = errors.New("MCP rejected the accepted write")
		}
		done <- err
	}()
	path := filepath.Join(i.DataDir, "projects", "example", "project.md")
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("write finished before reaching the index: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	short, cancelStop := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancelStop()
	var log bytes.Buffer
	if code := runStop(short, nil, testLogger(&log), managed.Distribution{}); code != 1 || !strings.Contains(log.String(), "stop timed out") {
		t.Fatalf("expected timeout, got %d %s", code, log.String())
	}
	if state, err := current.Inspect(ctx); err != nil || state.State != "stopping" {
		t.Fatalf("expected stopping: %v %s", err, state.State)
	}
	if busy, err := datalock.Busy(i.DataDir); err != nil || !busy {
		t.Fatal("released storage before finishing the write")
	}
	if busy, err := datalock.Busy(filepath.Join(current.Root, "run")); err != nil || !busy {
		t.Fatal("released the running instance before exit")
	}
	if _, err := db.SQL().ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	command(0, "stopped", "stop")
	if busy, err := datalock.Busy(i.DataDir); err != nil || busy {
		t.Fatal("reported success while storage was still locked")
	}
	ln, err := net.Listen("tcp", i.Listen)
	if err != nil {
		t.Fatal("reported success while port was in use")
	}
	ln.Close()
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	saved := read(path)
	events := read(audit.EventsFilePath(i.DataDir))
	revision := markdown.ComputeRevision(saved)
	if !bytes.Contains(events, []byte(revision)) {
		t.Fatal("missing audit entry for saved revision")
	}
	var count int
	if err := db.SQL().QueryRowContext(ctx, `SELECT count(*) FROM entities e JOIN audit_events a
		ON e.uid=a.entity_uid AND e.revision=a.new_rev WHERE e.revision=? AND a.run_id='stop-test'`, revision).Scan(&count); err != nil || count != 1 {
		t.Fatalf("index and audit mismatch: %v count %d", err, count)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	command(0, "running", "start")
	next, err := current.Inspect(ctx)
	if err != nil || next.InstanceID == i.InstanceID {
		t.Fatal("expected a new instance")
	}
	checkRoleAccess(t, ctx, next.Listen, "synthetic-launch-h", "synthetic-launch-a")
	manualDir := t.TempDir()
	manual := writer(t, "serve", manualDir, "--listen", "127.0.0.1:0")
	manual.start(t)
	if !manual.waitFor("starting scrolls server") {
		t.Fatal("could not start a separate portable server")
	}
	first := exec.CommandContext(ctx, exe, "stop")
	var output bytes.Buffer
	first.Stdout = &output
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	command(0, "stopped", "stop")
	if busy, err := datalock.Busy(manualDir); err != nil || !busy {
		t.Fatal("stop affected the portable server")
	}
	manual.in.Close()
	manual.expectExit(t, 0, "server stopped cleanly")
	if err := first.Wait(); err != nil || !strings.Contains(output.String(), "stopped") {
		t.Fatalf("concurrent stop failed: %v", err)
	}
	command(0, "stopped", "stop")
	if !bytes.Equal(read(path), saved) || !bytes.Equal(read(audit.EventsFilePath(i.DataDir)), events) {
		t.Fatal("restart changed confirmed data or audit")
	}
}
