package fsrepo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

func docWriteFixture(t *testing.T) (*Repository, *DocOperation, []ImportFile) {
	t.Helper()
	r, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, before, change := historyFixture(t, "demo")
	change.Action = domain.ActionImportBatch
	rel, err := EntityRelPath(uid)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFileAtomic(rel, before); err != nil {
		t.Fatal(err)
	}
	after := bytes.Replace(before, []byte("Исходный"), []byte("Новый"), 1)
	project := domain.EntityUID{Project: "demo", Type: domain.EntityTypeProject, LocalID: "demo"}
	op := &DocOperation{Change: change, AuditAction: "import_batch", AuditUID: project.String()}
	return r, op, []ImportFile{
		{UID: uid, Path: rel, Original: before, Data: after},
		{UID: project, Path: "projects/demo/aliases.yaml", Data: []byte("registry")},
	}
}

func checkDocWrite(t *testing.T, r *Repository, files []ImportFile, committed bool) {
	t.Helper()
	for _, f := range files {
		want := f.Original
		if committed {
			want = f.Data
		}
		if raw, err := r.optionalFile(f.Path); err != nil || !sameFile(raw, want) {
			t.Fatalf("unexpected bytes at %s: %q %v", f.Path, raw, err)
		}
	}
	versions, err := r.ListDocVersions(files[0].UID)
	wantCount := 1
	if committed {
		wantCount++
	}
	if err != nil || len(versions) != wantCount {
		t.Fatalf("unexpected versions: %+v %v", versions, err)
	}
	for i, v := range versions {
		want := files[0].Original
		if i > 0 {
			want = files[0].Data
		}
		if _, raw, err := r.ReadDocVersion(v.UID, v.VersionID); err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("unexpected version %d: %q %v", i, raw, err)
		}
	}
	if exists, err := r.Exists(PendingDocPath("demo")); err != nil || exists {
		t.Fatalf("journal still pending: %v", err)
	}
}

func TestDocWriteFailure(t *testing.T) {
	for _, step := range []string{".snapshot", "pending.json", "manifest.json", "report.md", "aliases.yaml", "audit"} {
		t.Run(step, func(t *testing.T) {
			r, op, files := docWriteFixture(t)
			fail := errors.New("injected failure")
			rename := renameFunc
			t.Cleanup(func() { renameFunc = rename })
			renameFunc = func(src, dst string) error {
				if strings.HasSuffix(filepath.Base(dst), step) {
					return fail
				}
				return os.Rename(src, dst)
			}
			err := r.ApplyDocChanges(files, op, func() error {
				if step != "audit" {
					t.Fatal("unexpected commit")
				}
				return fail
			})
			if !errors.Is(err, fail) {
				t.Fatal(err)
			}
			checkDocWrite(t, r, files, false)
		})
	}
}

func TestDocPublicationRecovery(t *testing.T) {
	for _, step := range []string{"snapshot", "mid-install", "committed", "external-edit"} {
		t.Run(step, func(t *testing.T) {
			r, op, fixture := docWriteFixture(t)
			op.Change.Action = domain.ActionPublishDocBatch
			op.AuditAction = string(op.Change.Action)
			files := []ImportFile{fixture[0]}
			count := 2
			if step == "mid-install" || step == "snapshot" {
				count = 100
			}
			for len(files) < count {
				f := fixture[0]
				f.UID.LocalID = fmt.Sprintf("docs/validation/ext-067/report-%03d", len(files)+1)
				f.Path, _ = EntityRelPath(f.UID)
				replaceID := func(raw []byte) []byte {
					return bytes.Replace(raw, []byte(fixture[0].UID.LocalID), []byte(f.UID.LocalID), 1)
				}
				f.Original, f.Data = replaceID(f.Original), replaceID(f.Data)
				if err := r.WriteFileAtomic(f.Path, f.Original); err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			middle := files[count/2]
			func() {
				rename := renameFunc
				defer func() {
					renameFunc = rename
					if step == "snapshot" {
						return
					}
					if recovered := recover(); recovered != "power loss" {
						t.Fatalf("missed interruption: %v", recovered)
					}
				}()
				renameFunc = func(src, dst string) error {
					if step == "snapshot" && strings.HasSuffix(dst, ".snapshot") && filepath.Base(filepath.Dir(dst)) == "report-051.history" {
						return os.ErrPermission
					}
					if step != "committed" && filepath.Base(dst) == filepath.Base(middle.Path) {
						panic("power loss")
					}
					return rename(src, dst)
				}
				err := r.ApplyDocChanges(files, op, func() error {
					ev := domain.AuditEvent{Action: op.AuditAction, EntityUID: op.AuditUID, Actor: op.Change.Actor, RunID: op.Change.RunID,
						Details: map[string]any{"operation_id": op.Change.OperationID, "plan_checksum": op.Checksum}}
					data, err := json.Marshal(ev)
					if err != nil {
						t.Fatal(err)
					}
					if err := r.WriteFileAtomic("_audit/events.jsonl", data); err != nil {
						t.Fatal(err)
					}
					panic("power loss")
				})
				if step != "snapshot" || !errors.Is(err, os.ErrPermission) || len(op.Plans) != count/2 {
					t.Fatalf("expected failure preparing snapshot %d: %v", count/2+1, err)
				}
			}()
			if step == "mid-install" || step == "snapshot" {
				for i, f := range files {
					want := f.Original
					if step == "mid-install" && i < count/2 {
						want = f.Data
					}
					if got, err := r.ReadFile(f.Path); err != nil || !bytes.Equal(got, want) {
						t.Fatalf("unexpected live file before recovery: %s %v", f.Path, err)
					}
				}
			}
			if step == "external-edit" {
				if err := r.WriteFileAtomic(middle.Path, []byte("external")); err != nil {
					t.Fatal(err)
				}
			}
			reopened, err := New(r.DataDir())
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				err := reopened.RecoverOperations()
				if step == "external-edit" {
					if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeConflict {
						t.Fatalf("expected recovery conflict: %v", err)
					}
					if raw, err := reopened.ReadFile(middle.Path); err != nil || string(raw) != "external" {
						t.Fatalf("external edit lost: %q %v", raw, err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range files {
					checkDocWrite(t, reopened, []ImportFile{f}, step == "committed")
				}
			}
		})
	}
}

func TestDocWriteRecovery(t *testing.T) {
	for _, step := range []string{"uncommitted", "committed", "wrong-project", "wrong-checksum", "edited", "partial-audit"} {
		t.Run(step, func(t *testing.T) {
			r, op, files := docWriteFixture(t)
			// Interrupt the process after the last replacement, before journal cleanup.
			func() {
				defer func() {
					if v := recover(); v != "interrupted" {
						t.Fatalf("did not reach commit: %v", v)
					}
				}()
				_ = r.ApplyDocChanges(files, op, func() error { panic("interrupted") })
			}()
			ev := domain.AuditEvent{Action: op.AuditAction, EntityUID: op.AuditUID, Actor: op.Change.Actor, RunID: op.Change.RunID,
				Details: map[string]any{"operation_id": op.Change.OperationID, "plan_checksum": op.Checksum}}
			switch step {
			case "wrong-project":
				ev.EntityUID = "other:project:other"
			case "wrong-checksum":
				ev.Details["plan_checksum"] = "wrong"
			case "edited":
				if err := r.WriteFileAtomic(files[0].Path, []byte("external edit")); err != nil {
					t.Fatal(err)
				}
			case "committed":
				// Also exercise forward recovery if only the previous bytes remain.
				if err := r.WriteFileAtomic(files[0].Path, files[0].Original); err != nil {
					t.Fatal(err)
				}
			}
			partial := []byte("{\"id\":123,\"action\":\"import_bat")
			if step == "partial-audit" {
				if err := r.WriteFileAtomic("_audit/events.jsonl", partial); err != nil {
					t.Fatal(err)
				}
			} else if step != "uncommitted" {
				data, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				if err = r.WriteFileAtomic("_audit/events.jsonl", data); err != nil {
					t.Fatal(err)
				}
			}
			reopened, err := New(r.DataDir())
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				err := reopened.RecoverOperations()
				if step == "edited" {
					if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeConflict {
						t.Fatal(err)
					}
					if raw, err := reopened.ReadFile(files[0].Path); err != nil || string(raw) != "external edit" {
						t.Fatal("lost external edit", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				checkDocWrite(t, reopened, files, step == "committed")
				if step == "partial-audit" {
					if raw, err := reopened.ReadFile("_audit/events.jsonl"); err != nil || !bytes.Equal(raw, partial) {
						t.Fatal("partial audit record lost", err)
					}
				}
			}
		})
	}
}

func TestDocWriteCleanupFailure(t *testing.T) {
	r, op, files := docWriteFixture(t)
	revisions := map[string]string{files[0].Path: markdown.ComputeRevision(files[0].Original), files[1].Path: ""}
	for _, uid := range []domain.EntityUID{
		{Project: "demo", Type: domain.EntityTypeTicket, LocalID: "DEMO-004"},
		{Project: "demo", Type: domain.EntityTypeEpic, LocalID: "EPIC-003"},
		{Project: "demo", Type: domain.EntityTypeADR, LocalID: "ADR-002"},
	} {
		rel, err := EntityRelPath(uid)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, ImportFile{Path: rel, UID: uid, Data: []byte(uid.String())})
		revisions[rel] = ""
	}
	name, err := r.ResolvePath(PendingDocPath("demo"))
	if err != nil {
		t.Fatal(err)
	}
	err = r.WriteImport(files, revisions, op, func() error {
		// Force cleanup to fail after the receipt is accepted.
		if err := os.Rename(name, name+".saved"); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if err == nil || r.CurrentTicketSeq("demo") != 4 || r.CurrentEpicSeq("demo") != 3 || r.CurrentADRSeq("demo") != 2 {
		t.Fatal("lost reserved IDs on cleanup failure", err)
	}
	if err := os.Rename(name+".saved", name); err != nil {
		t.Fatal(err)
	}
	retire := &Retirement{Project: "demo", ID: strings.Repeat("a", 32), Action: domain.ActionRetireDocs}
	commit := func() error { t.Fatal("overlapping operations"); return nil }
	for _, rollback := range []bool{false, true} {
		err := r.ApplyRetirement(retire, rollback, commit)
		if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeConflict {
			t.Fatal("expected pending document conflict", err)
		}
	}
}

func TestDocWriteBlockedByPendingRetirement(t *testing.T) {
	r, op, files := docWriteFixture(t)
	retire := &Retirement{Project: "demo", ID: strings.Repeat("a", 32), Action: domain.ActionRetireDocs}
	for _, state := range []string{Applying, RollingBack} {
		if err := r.saveRetirement(retire, state); err != nil {
			t.Fatal(err)
		}
		err := r.ApplyDocChanges(files, op, func() error { t.Fatal("overlapping operations"); return nil })
		if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeConflict {
			t.Fatal("expected pending retirement conflict", err)
		}
		checkDocWrite(t, r, files, false)
	}
}
