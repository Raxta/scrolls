package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/managed"
	"scrolls/internal/storage/datalock"
)

func TestPrepareSnapshot(t *testing.T) {
	exe := testRelease(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	command := func(code int, want string, args ...string) {
		t.Helper()
		checkCommand(t, exec.CommandContext(ctx, exe, args...), code, want)
	}
	command(0, "Installed", "install", "--listen", "127.0.0.1:0")
	command(0, "running", "start")
	defer func() { _ = exec.Command(exe, "stop").Run() }()
	c, installation, err := managed.LockInstallation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer installation.Close()
	active, err := c.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "backup-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdkmcp.StreamableClientTransport{
		Endpoint:   "http://" + active.Listen + "/mcp/harness",
		HTTPClient: &http.Client{Transport: stopTestTransport{}, Timeout: 15 * time.Second},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "create_project", Arguments: map[string]any{
		"id": "example", "prefix": "EXAMPLE", "title": "Example", "actor": "tester", "run_id": "snapshot-test",
	}})
	session.Close()
	if err != nil || result.IsError {
		t.Fatal("cannot seed project")
	}
	original := c.Profile.DataDir
	marker := filepath.Join(original, "_index", "discarded-cache")
	if err := os.WriteFile(marker, []byte("old cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.PrepareSnapshot(ctx, exe, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted changed candidate")
	}
	if state, err := c.Inspect(ctx); err != nil || state.InstanceID != active.InstanceID {
		t.Fatal("preflight stopped the server")
	}
	snapshot, lock, err := c.PrepareSnapshot(ctx, exe, c.Installation.BinarySHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if state, err := c.Inspect(ctx); err != nil || state.State != "stopped" {
		t.Fatal("server not stopped")
	}
	if !snapshot.Verified || snapshot.Schema != 1 || snapshot.SnapshotID == "" || snapshot.CreatedAt.IsZero() ||
		!reflect.DeepEqual(snapshot.Installation, c.Installation) || snapshot.Profile != c.Profile {
		t.Fatal("incomplete snapshot record")
	}
	command(1, "already in use", "reindex", "--data-dir", original)
	if _, _, err := c.PrepareSnapshot(ctx, exe, c.Installation.BinarySHA256); !errors.Is(err, datalock.ErrBusy) {
		t.Fatalf("competing snapshot: %v", err)
	}
	backup := filepath.Join(c.Root, "backups", snapshot.SnapshotID)
	raw, err := os.ReadFile(filepath.Join(backup, "manifest.json"))
	var recorded managed.Snapshot
	if err != nil || bytes.Contains(raw, []byte("synthetic-launch-")) || json.Unmarshal(raw, &recorded) != nil || !reflect.DeepEqual(snapshot, recorded) {
		t.Fatal("invalid saved manifest")
	}
	required := map[string]bool{"projects/example/project.md": true, "_audit/events.jsonl": true, "_index/discarded-cache": true}
	for _, f := range snapshot.Files {
		delete(required, f.Path)
		for _, base := range []string{original, filepath.Join(backup, "data")} {
			b, err := os.ReadFile(filepath.Join(base, f.Path))
			sum := sha256.Sum256(b)
			if err != nil || int64(len(b)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
				t.Fatalf("changed %s", f.Path)
			}
		}
	}
	if len(required) > 0 {
		t.Fatalf("missing files: %v", required)
	}
	checkCommand(t, exec.CommandContext(ctx, filepath.Join(backup, filepath.Base(exe)), "--version"), 0, c.Installation.Revision)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	bad := filepath.Join(t.TempDir(), filepath.Base(exe))
	payload := []byte("not an executable")
	if err := os.WriteFile(bad, payload, 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	if s, lock, err := c.PrepareSnapshot(ctx, bad, hex.EncodeToString(sum[:])); err == nil || !strings.Contains(err.Error(), "candidate restore failed") || lock != nil || s.Verified {
		t.Fatalf("failed candidate accepted: %v", err)
	}
	broken := filepath.Join(original, "projects", "example", "tickets", "EXAMPLE-999.md")
	if err := os.MkdirAll(filepath.Dir(broken), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("---\nid: [invalid\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, lock, err := c.PrepareSnapshot(ctx, exe, c.Installation.BinarySHA256); err == nil || !strings.Contains(err.Error(), "validate failed") || lock != nil || s.Verified {
		t.Fatalf("invalid data accepted: %v", err)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	manifests, err := filepath.Glob(filepath.Join(c.Root, "backups", "*", "manifest.json"))
	if err != nil || len(manifests) != 1 || manifests[0] != filepath.Join(backup, "manifest.json") {
		t.Fatal("failed snapshot published")
	}
	if state, err := managed.Load(); err != nil || !reflect.DeepEqual(c, state) {
		t.Fatal("changed installation")
	}
	if err := installation.Close(); err != nil {
		t.Fatal(err)
	}
	command(0, "running", "start")
	state, err := c.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkRoleAccess(t, ctx, state.Listen, "synthetic-launch-h", "synthetic-launch-a")
	command(0, "stopped", "stop")
}
