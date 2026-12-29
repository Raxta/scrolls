package fsrepo

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
)

func TestRetirementRecovery(t *testing.T) {
	for _, step := range []string{"failed_write", "applying", "committed", "rolling_back", "rolled_back", "edited"} {
		t.Run(step, func(t *testing.T) {
			repo, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			doc := []byte("original\r\n")
			op := &Retirement{ID: strings.Repeat("a", 32), Project: "demo", Action: domain.ActionRetireDocs, PlanChecksum: "plan",
				ReviewReasons: map[string]string{"demo:doc:docs/a": "Reviewed original text"},
				Docs:          map[string]string{"demo:doc:docs/a": markdown.ComputeRevision(doc)}, AliasesAfter: []byte("redirect"),
				Manifests: []artifacts.ManifestChange{{Owner: "demo:doc:docs/a", Before: []byte("owner")}, {Owner: "demo:project:demo", After: []byte("transferred")}}}
			if err = repo.WriteFileAtomic("projects/demo/docs/a.md", doc); err != nil {
				t.Fatal(err)
			}
			if err = repo.WriteFileAtomic("_artifacts/demo/docs/a.att/manifest.jsonl", op.Manifests[0].Before); err != nil {
				t.Fatal(err)
			}
			files, err := repo.replacements(op, true)
			if err != nil {
				t.Fatal(err)
			}
			if step == "failed_write" {
				original := renameFunc
				t.Cleanup(func() { renameFunc = original })
				fail := errors.New("interrupted transfer")
				renameFunc = func(src, dst string) error {
					if filepath.Base(filepath.Dir(dst)) == "_project" {
						return fail
					}
					return os.Rename(src, dst)
				}
				if err = repo.ApplyRetirement(op, false, func() error { t.Fatal("unexpected commit"); return nil }); !errors.Is(err, fail) {
					t.Fatal(err)
				}
			} else {
				state := Applying
				if step == "rolling_back" || step == "rolled_back" {
					state = RollingBack
				}
				if err = repo.saveRetirement(op, state); err != nil {
					t.Fatal(err)
				}
				if err = repo.install(files[:1], true); err != nil {
					t.Fatal(err)
				}
				if step == "edited" {
					if err = repo.WriteFileAtomic(files[0].rel, []byte("user update")); err != nil {
						t.Fatal(err)
					}
				}
				if step == "committed" || step == "rolled_back" {
					action := op.Action
					if step == "rolled_back" {
						action = domain.ActionRollbackRetiredDocs
					}
					data, err := json.Marshal(domain.AuditEvent{Action: string(action), Details: map[string]any{"operation_id": op.ID, "plan_checksum": op.PlanChecksum}})
					if err != nil {
						t.Fatal(err)
					}
					if err = repo.WriteFileAtomic("_audit/events.jsonl", data); err != nil {
						t.Fatal(err)
					}
				}
			}
			reopened, err := New(repo.DataDir())
			if err != nil {
				t.Fatal(err)
			}
			err = reopened.RecoverOperations()
			if step == "edited" {
				if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeConflict {
					t.Fatal(err)
				}
				data, err := repo.ReadFile(files[0].rel)
				if err != nil || !bytes.Equal(data, []byte("user update")) {
					t.Fatal("edit lost", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = reopened.RecoverOperations(); err != nil {
				t.Fatal(err)
			}
			applied := step == "committed" || step == "rolling_back"
			if err = reopened.checkFiles(files, applied); err != nil {
				t.Fatal(err)
			}
			saved, err := reopened.ReadRetirement(op.Project, op.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := Aborted
			if applied {
				want = Applied
			} else if step == "rolled_back" {
				want = RolledBack
			}
			if saved.ReviewReasons["demo:doc:docs/a"] != "Reviewed original text" {
				t.Fatal("lost review during recovery")
			}
			if saved.State != want {
				t.Fatalf("want %s, got %s", want, saved.State)
			}
		})
	}
}
