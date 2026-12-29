package fsrepo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"scrolls/internal/domain"
)

func TestDocBatchAtomicReplacement(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	batch := DocBatch{Project: "demo", BatchID: "test", Status: DocBatchStaged, Docs: []DocProposal{
		NewDocProposal("demo:doc:docs/a", "base", "initial", ""),
	}}
	if err := repo.SaveDocBatch(&batch, false); err != nil {
		t.Fatal(err)
	}
	revision := batch.Revision
	batch.Docs = append(batch.Docs, NewDocProposal("demo:doc:docs/b", "base", "second", ""))
	origRename := renameFunc
	t.Cleanup(func() { renameFunc = origRename })
	renameFunc = func(_, _ string) error { return errors.New("write interrupted") }
	if err := repo.SaveDocBatch(&batch, false); err == nil || batch.Revision != revision {
		t.Fatal("failed write changed the batch revision")
	}
	renameFunc = origRename
	previous, err := repo.ReadDocBatch(batch.Project, batch.BatchID)
	if err != nil || previous.Revision != revision || len(previous.Docs) != 1 {
		t.Fatalf("partial write: %+v %v", previous, err)
	}
	if err := repo.SaveDocBatch(&batch, false); err != nil || batch.Revision == revision {
		t.Fatalf("retry failed: %+v %v", batch, err)
	}
	rel, err := docBatchPath(batch.Project, batch.BatchID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := repo.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(rel, bytes.Replace(raw, []byte("initial"), []byte("altered"), 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReadDocBatch(batch.Project, batch.BatchID); err == nil {
		t.Fatal("accepted corrupted proposal")
	}
}

func TestDocBatchRejectsInternalSymlinks(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(repo.DataDir(), DirProposals)
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, defaultDirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, "demo")); err != nil {
		t.Skipf("os.Symlink not permitted in this environment: %v", err)
	}
	batch := DocBatch{Project: "demo", BatchID: "test", Status: DocBatchStaged, Docs: []DocProposal{
		NewDocProposal("demo:doc:docs/a", "base", "initial", ""),
	}}
	writeErr := repo.SaveDocBatch(&batch, false)
	_, readErr := repo.ReadDocBatch(batch.Project, batch.BatchID)
	for _, err := range []error{writeErr, readErr} {
		if de, ok := domain.AsDomainError(err); !ok || de.Details["reason"] != "invalid_proposal_path" {
			t.Fatalf("expected rejection of cross-project proposal symlink: %v", err)
		}
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatal("changed another project", entries, err)
	}
}
