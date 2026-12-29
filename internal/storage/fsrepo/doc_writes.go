package fsrepo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

// DocOperation is the pending write for one project. The project lock and
// indexer's synchronization lock exclude other writers and journal replay.
// Document bytes are already in snapshots. A mixed import must also restore
// its other files if the process exits before the audit receipt is synced.
type DocOperation struct {
	Change      DocVersionChange `json:"change"`
	AuditAction string           `json:"audit_action"`
	AuditUID    string           `json:"audit_uid"`
	Plans       []DocVersionPlan `json:"plans"`
	OtherFiles  []ImportFile     `json:"other_files,omitempty"`
	Checksum    string           `json:"checksum,omitempty"`
}

func PendingDocPath(project string) string {
	return path.Join(DirProjects, project, DirDocVersions, "pending.json")
}

// Both journals can change the same page. Never start a new operation that
// could be undone by replay of the other journal.
func (r *Repository) checkPendingOperations(project string) error {
	if err := domain.ValidateProjectSlug(project); err != nil {
		return err
	}
	if exists, err := r.Exists(PendingDocPath(project)); err != nil {
		return err
	} else if exists {
		return domain.NewConflictError(project, "", "document write requires recovery")
	}
	return r.visitRetirements(project, func(op *Retirement) error {
		if op.State == Applying || op.State == RollingBack {
			return domain.NewConflictError(project, "", "retirement requires recovery")
		}
		return nil
	})
}

func (op DocOperation) checksum() (string, error) {
	op.Checksum = ""
	raw, err := json.Marshal(op)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(raw), nil
}

func (op *DocOperation) matches(ev domain.AuditEvent) bool {
	return ev.Action == op.AuditAction && ev.EntityUID == op.AuditUID &&
		ev.Actor == op.Change.Actor && ev.RunID == op.Change.RunID &&
		ev.Details["operation_id"] == op.Change.OperationID && ev.Details["plan_checksum"] == op.Checksum
}

// ApplyDocChanges also handles imports. The caller must sync an audit event
// with the operation ID and checksum in commit. Plans are available there so
// a batch receipt can include the exact version pairs.
func (r *Repository) ApplyDocChanges(files []ImportFile, op *DocOperation, commit func() error) error {
	if len(files) == 0 {
		return nil
	}
	project := files[0].UID.Project
	var changes []replacement
	for _, f := range files {
		if err := f.validatePath(project); err != nil {
			return err
		}
		changes = append(changes, replacement{f.Path, f.Original, f.Data})
	}
	if err := r.checkFiles(changes, false); err != nil {
		return err
	}
	if err := r.checkPendingOperations(project); err != nil {
		return err
	}
	for _, f := range files {
		if f.UID.Type != domain.EntityTypeDoc {
			op.OtherFiles = append(op.OtherFiles, f)
			continue
		}
		plan, err := r.PrepareDocVersion(f.UID, f.Original, f.Data, op.Change.WithSource(f.Restore))
		if err != nil {
			return err
		}
		op.Plans = append(op.Plans, *plan)
	}
	if len(op.Plans) != 0 {
		if err := op.validate(project); err != nil {
			return err
		}
		checksum, err := op.checksum()
		if err != nil {
			return err
		}
		op.Checksum = checksum
		data, err := json.Marshal(op)
		if err != nil {
			return err
		}
		if err := r.WriteFileAtomic(PendingDocPath(project), data); err != nil {
			return err
		}
	}
	err := r.installDocs(op, changes, true)
	if err == nil {
		err = commit()
	}
	if err != nil {
		if restore := r.installDocs(op, changes, false); restore != nil {
			return errors.Join(err, restore)
		}
	}
	if len(op.Plans) == 0 {
		return err
	}
	return errors.Join(err, r.clearDocOperation(project))
}

func (f ImportFile) validatePath(project string) error {
	rel, err := EntityRelPath(f.UID)
	if err != nil {
		return err
	}
	// The only project-level file a batch can change is the alias registry.
	if f.UID.Type == domain.EntityTypeProject {
		rel, err = aliasPath(project)
		if err != nil {
			return err
		}
	}
	if f.UID.Project != project || rel != f.Path || f.Data == nil {
		return domain.NewValidationError("path", "invalid_journal", "unexpected file in document operation")
	}
	return nil
}

func (op *DocOperation) validate(project string) error {
	uid, err := domain.ParseEntityUID(op.AuditUID)
	if err != nil || uid.Project != project || op.AuditAction == "" || len(op.Plans) == 0 {
		return domain.NewValidationError("operation_id", "invalid_journal", "invalid document operation")
	}
	seen := make(map[domain.EntityUID]bool)
	for _, plan := range op.Plans {
		if plan.UID.Project != project || plan.UID.Type != domain.EntityTypeDoc || seen[plan.UID] ||
			plan.Version.UID != plan.UID || plan.Version.DocVersionChange != op.Change.WithSource(plan.Version.DocRestoreSource) ||
			(plan.Previous != nil && plan.Previous.UID != plan.UID) {
			return domain.NewValidationError("uid", "invalid_journal", "unexpected document in operation")
		}
		seen[plan.UID] = true
	}
	for _, f := range op.OtherFiles {
		if f.UID.Type == domain.EntityTypeDoc || op.Change.Action != domain.ActionImportBatch {
			return domain.NewValidationError("uid", "invalid_journal", "unexpected import file in operation")
		}
		if err := f.validatePath(project); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) installDocs(op *DocOperation, files []replacement, forward bool) error {
	// Publish history before changing live pages. On failure, restore the
	// live bytes first so a published page always has a matching snapshot.
	if !forward {
		if err := r.install(files, false); err != nil {
			return err
		}
	}
	for i := range op.Plans {
		if err := r.InstallDocVersion(&op.Plans[i], forward); err != nil {
			return err
		}
	}
	if forward {
		return r.install(files, true)
	}
	return nil
}

func (r *Repository) clearDocOperation(project string) error {
	abs, err := r.ResolvePath(PendingDocPath(project))
	if err != nil {
		return err
	}
	return os.Remove(abs)
}

func (r *Repository) RecoverDocChanges(project string) error {
	if err := domain.ValidateProjectSlug(project); err != nil {
		return err
	}
	raw, err := r.optionalFile(PendingDocPath(project))
	if err != nil || raw == nil {
		return err
	}
	var op DocOperation
	if err := json.Unmarshal(raw, &op); err != nil {
		return err
	}
	if expected, err := op.checksum(); err != nil || expected != op.Checksum {
		return domain.NewValidationError("checksum", "invalid_journal", "document operation checksum mismatch")
	}
	if err := op.validate(project); err != nil {
		return err
	}
	var files []replacement
	for _, plan := range op.Plans {
		rel, err := EntityRelPath(plan.UID)
		if err != nil {
			return err
		}
		var before []byte
		if plan.Previous != nil {
			before, err = r.ReadDocSnapshot(*plan.Previous)
			if err != nil {
				return err
			}
		}
		after, err := r.ReadDocSnapshot(plan.Version)
		if err != nil {
			return err
		}
		files = append(files, replacement{rel, before, after})
	}
	for _, f := range op.OtherFiles {
		files = append(files, replacement{f.Path, f.Original, f.Data})
	}
	committed, err := r.hasAuditEvent(op.matches)
	// An incomplete final JSON value cannot be a receipt. Restore the
	// pages, but leave the unknown tail for the audit operator to inspect.
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	if err := r.installDocs(&op, files, committed); err != nil {
		return fmt.Errorf("recover document operation %s: %w", op.Change.OperationID, err)
	}
	return r.clearDocOperation(project)
}
