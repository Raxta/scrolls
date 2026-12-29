package managed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSnapshotInventory(t *testing.T) {
	ctx := t.Context()
	source := t.TempDir()
	saved := t.TempDir()
	restore := t.TempDir()
	files := map[string]string{
		"projects/test/docs/Путь с пробелами.md":         "text\r\n\r\n",
		"projects/test/_versions/docs/page.history/1.md": "previous\r\n",
		"projects/test/_retired/batch/operation.json":    "{}",
		"projects/test/aliases.yaml":                     "aliases: []\n",
		"projects/test/SEQ":                              "",
		"_audit/events.jsonl":                            "{}\n",
		"_artifacts/test/blobs/data":                     "\x00\x01\xff",
		"_proposals/test/batch":                          "proposal",
		"_index/index.db":                                "disposable",
		".gitignore":                                     "_index/\n",
	}
	for path, content := range files {
		name := filepath.Join(source, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(source, "empty"), 0700); err != nil {
		t.Fatal(err)
	}
	original, err := inventory(ctx, source, saved, false)
	if err != nil || len(original.Files) != len(files) {
		t.Fatalf("inventory: %v", err)
	}
	if err := verifyTree(ctx, saved, original, false); err != nil {
		t.Fatal(err)
	}
	withoutIndex, err := inventory(ctx, saved, restore, true)
	if err != nil || !withoutIndex.equal(original.canonical()) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(restore, "_index")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restored index cache")
	}
	if _, err := os.Stat(filepath.Join(restore, "empty")); err != nil {
		t.Fatal(err)
	}
	for path, content := range files {
		data, err := os.ReadFile(filepath.Join(saved, path))
		if err != nil || string(data) != content {
			t.Fatalf("data changed in %s", path)
		}
	}
	damaged := filepath.Join(restore, "_artifacts/test/blobs/data")
	if err := os.WriteFile(damaged, []byte("xyz"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyTree(ctx, restore, withoutIndex, true); err == nil {
		t.Fatal("same-size corruption accepted")
	}
	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	if err := verifyTree(ctx, restore, withoutIndex, true); err == nil {
		t.Fatal("missing file accepted")
	}
	for _, base := range []string{source, saved} {
		if err := verifyTree(ctx, base, original, false); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(source, "outside")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		if _, err := inventory(ctx, source, "", false); err == nil {
			t.Fatal("accepted link")
		}
	}
}

func TestSnapshotPreflight(t *testing.T) {
	ctx := t.Context()
	root, opts := fixture(t)
	if _, err := Install(ctx, opts); err != nil {
		t.Fatal(err)
	}
	current, lock, err := LockInstallation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	source := current.Profile.DataDir
	exe := current.binary()
	if err := os.WriteFile(filepath.Join(source, "notes"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	budget := uint64(info.Size()) + (8 << 20) + 9
	if err := checkSpace(ctx, source, exe, budget-1); err == nil {
		t.Fatal("accepted insufficient space")
	}
	if err := checkSpace(ctx, source, exe, budget); err != nil {
		t.Fatal(err)
	}
	saved := Inventory{Files: []SnapshotFile{{Size: 12}}}
	if err := current.checkRollbackSpace(ctx, saved, budget+23); err == nil {
		t.Fatal("accepted insufficient space for simultaneous backup and rollback")
	}
	if err := current.checkRollbackSpace(ctx, saved, budget+24); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if snap, data, err := current.PrepareSnapshot(canceled, exe, current.Installation.BinarySHA256); !errors.Is(err, context.Canceled) || data != nil || snap.Verified {
		t.Fatal("accepted canceled snapshot")
	}
	unsafe := filepath.Join(root, "backups")
	if err := os.WriteFile(unsafe, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if snap, data, err := current.PrepareSnapshot(ctx, exe, current.Installation.BinarySHA256); err == nil || data != nil || snap.Verified {
		t.Fatal("accepted foreign backup path")
	}
	if b, err := os.ReadFile(unsafe); err != nil || string(b) != "foreign" {
		t.Fatal("changed foreign file")
	}

	// Simulate cancellation during the stream, before the target is visible.
	partial := filepath.Join(root, "partial")
	if err := publish(partial, snapshotReader{canceled, strings.NewReader("canceled")}, 0600, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial file visible")
	}
}

func TestSnapshotReindexDiagnostics(t *testing.T) {
	line := "Reindex completed in 1ms: 1 entities, 2 artifacts, 3 audit events, 1 validation error(s)\n"
	if reindexResult.MatchString(line) {
		t.Fatal("accepted validation errors despite a successful exit")
	}
}
