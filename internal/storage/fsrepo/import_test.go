package fsrepo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

func TestWriteImportRollsBack(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid := domain.EntityUID{Project: "demo", Type: domain.EntityTypeProject, LocalID: "demo"}
	original := []byte("existing registry")
	const registry = "projects/demo/aliases.yaml"
	if err := repo.WriteFileAtomic(registry, original); err != nil {
		t.Fatal(err)
	}
	files := []ImportFile{
		{UID: uid, Path: registry, Original: original, Data: []byte("changed")},
		{UID: domain.EntityUID{Project: "demo", Type: domain.EntityTypeEpic, LocalID: "EPIC-001"}, Path: "projects/demo/epics/EPIC-001.md", Data: []byte("epic")},
		{UID: domain.EntityUID{Project: "demo", Type: domain.EntityTypeTicket, LocalID: "D-001"}, Path: "projects/demo/tickets/D-001.md", Data: []byte("ticket")},
	}
	revisions := map[string]string{registry: markdown.ComputeRevision(original), files[1].Path: "", files[2].Path: ""}
	rename := renameFunc
	t.Cleanup(func() { renameFunc = rename })
	fail := errors.New("failed final rename")
	renameFunc = func(src, dst string) error {
		if filepath.Base(dst) == "D-001.md" {
			return fail
		}
		return os.Rename(src, dst)
	}
	if err := repo.WriteImport(files, revisions, &DocOperation{}, func() error { return nil }); !errors.Is(err, fail) {
		t.Fatalf("expected final write failure, got %v", err)
	}
	raw, err := repo.ReadFile(registry)
	if err != nil || string(raw) != string(original) {
		t.Fatalf("registry: %q %v", raw, err)
	}
	for _, f := range files[1:] {
		if exists, err := repo.Exists(f.Path); err != nil || exists {
			t.Fatalf("unexpected file %s: %v", f.Path, err)
		}
	}
	if repo.CurrentEpicSeq("demo") != 0 || repo.CurrentTicketSeq("demo") != 0 {
		t.Fatal("advanced IDs on failure")
	}
}
