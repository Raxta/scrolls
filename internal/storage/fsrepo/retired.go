package fsrepo

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
)

const (
	Applying    = "applying"
	Applied     = "applied"
	Aborted     = "aborted"
	RollingBack = "rolling_back"
	RolledBack  = "rolled_back"
)

// Retirement stores exact manifest and registry images. Document bytes live
// under docs/ so a snapshot can also be read outside Scrolls.
type Retirement struct {
	ID            string                     `json:"operation_id"`
	Project       string                     `json:"project"`
	Action        domain.Action              `json:"action"`
	State         string                     `json:"state"`
	PlanChecksum  string                     `json:"plan_checksum"`
	Docs          map[string]string          `json:"doc_revisions"`
	ReviewReasons map[string]string          `json:"review_reasons,omitempty"`
	Guards        map[string]string          `json:"guard_revisions"`
	GraphChecksum string                     `json:"graph_checksum,omitempty"`
	AliasesBefore []byte                     `json:"aliases_before"`
	AliasesAfter  []byte                     `json:"aliases_after"`
	Bindings      []artifacts.Binding        `json:"bindings"`
	Manifests     []artifacts.ManifestChange `json:"manifests"`
}

func (op *Retirement) Dir() string {
	return path.Join(DirProjects, op.Project, "_retired", op.ID)
}
func (op *Retirement) Path() string { return path.Join(op.Dir(), "operation.json") }

func validOperationID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil && id == strings.ToLower(id)
}

func (r *Repository) ReadRetirement(project, id string) (*Retirement, error) {
	if !validOperationID(id) {
		return nil, domain.NewValidationError("operation_id", "invalid_id", "invalid operation ID")
	}
	if project == "" {
		entries, err := os.ReadDir(r.ProjectsDir())
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || domain.ValidateProjectSlug(entry.Name()) != nil {
				continue
			}
			candidate := Retirement{Project: entry.Name(), ID: id}
			exists, err := r.Exists(candidate.Path())
			if err != nil {
				return nil, err
			}
			if !exists {
				continue
			}
			if project != "" {
				return nil, domain.NewConflictError(id, "", "operation ID is ambiguous")
			}
			project = entry.Name()
		}
		if project == "" {
			return nil, domain.NewNotFoundError(id, "retirement not found")
		}
	}
	if err := domain.ValidateProjectSlug(project); err != nil {
		return nil, err
	}
	location := Retirement{Project: project, ID: id}
	data, err := r.ReadFile(location.Path())
	if err != nil {
		return nil, err
	}
	op := new(Retirement)
	if err = json.Unmarshal(data, op); err != nil {
		return nil, err
	}
	if op.ID != id || op.Project != project || (op.Action != domain.ActionRetireDocs && op.Action != domain.ActionRebindArtifacts) {
		return nil, domain.NewValidationError("operation_id", "invalid_journal", "journal does not match operation")
	}
	switch op.State {
	case Applying, Applied, Aborted, RollingBack, RolledBack:
	default:
		return nil, domain.NewValidationError("state", "invalid_journal", "unknown operation state")
	}
	return op, nil
}

func (r *Repository) saveRetirement(op *Retirement, state string) error {
	op.State = state
	raw, err := json.MarshalIndent(op, "", "  ")
	if err != nil {
		return err
	}
	return r.WriteFileAtomic(op.Path(), append(raw, '\n'))
}

type replacement struct {
	rel           string
	before, after []byte
}

func sameFile(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

func (r *Repository) optionalFile(rel string) ([]byte, error) {
	data, err := r.ReadFile(rel)
	if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
		return nil, nil
	}
	return data, err
}

func (r *Repository) replacements(op *Retirement, create bool) ([]replacement, error) {
	var files []replacement
	for _, m := range op.Manifests {
		uid, err := domain.ParseEntityUID(m.Owner)
		if err != nil || uid.Project != op.Project {
			return nil, domain.NewValidationError("owner", "invalid_journal", "unexpected manifest owner")
		}
		rel, err := artifacts.EntityManifestRelPath(uid)
		if err != nil {
			return nil, err
		}
		files = append(files, replacement{rel, m.Before, m.After})
	}
	for key, rev := range op.Docs {
		uid, err := domain.ParseEntityUID(key)
		if err != nil || uid.Project != op.Project || uid.Type != domain.EntityTypeDoc {
			return nil, domain.NewValidationError("doc_uid", "invalid_journal", "unexpected document UID")
		}
		rel, err := EntityRelPath(uid)
		if err != nil {
			return nil, err
		}
		snapshot := path.Join(op.Dir(), uid.LocalID+".md")
		source := snapshot
		if create {
			source = rel
		}
		raw, err := r.optionalFile(source)
		if err != nil {
			return nil, err
		}
		if raw == nil || markdown.ComputeRevision(raw) != rev {
			return nil, domain.NewConflictError(key, "", "document or snapshot changed")
		}
		if create {
			if err := r.WriteFileAtomic(snapshot, raw); err != nil {
				return nil, err
			}
		}
		files = append(files, replacement{rel, raw, nil})
	}
	if op.Action == domain.ActionRetireDocs {
		rel, err := aliasPath(op.Project)
		if err != nil {
			return nil, err
		}
		files = append(files, replacement{rel, op.AliasesBefore, op.AliasesAfter})
	}
	return files, nil
}

// A third version is never safe to overwrite, even during crash recovery.
func (r *Repository) install(files []replacement, forward bool) error {
	for i := range files {
		f := files[i]
		if !forward {
			f = files[len(files)-1-i]
			f.before, f.after = f.after, f.before
		}
		raw, err := r.optionalFile(f.rel)
		if err != nil {
			return err
		}
		if sameFile(raw, f.after) {
			continue
		}
		if !sameFile(raw, f.before) {
			return domain.NewConflictError(f.rel, "", "file changed during operation")
		}
		if f.after != nil {
			if err := r.WriteFileAtomic(f.rel, f.after); err != nil {
				return err
			}
		} else {
			abs, err := r.ResolvePath(f.rel)
			if err != nil {
				return err
			}
			if err = os.Remove(abs); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Repository) checkFiles(files []replacement, rollback bool) error {
	for _, f := range files {
		expected := f.before
		if rollback {
			expected = f.after
		}
		data, err := r.optionalFile(f.rel)
		if err != nil {
			return err
		}
		if !sameFile(expected, data) {
			return domain.NewConflictError(f.rel, "", "operation input has changed")
		}
	}
	return nil
}

func (r *Repository) CheckRollback(op *Retirement) error {
	files, err := r.replacements(op, false)
	if err != nil {
		return err
	}
	return r.checkFiles(files, true)
}

// The synced audit record is the commit point. Persist intent before replacing
// any canonical file, then restore the previous state if the append fails.
func (r *Repository) ApplyRetirement(op *Retirement, rollback bool, commit func() error) error {
	if err := r.checkPendingOperations(op.Project); err != nil {
		return err
	}
	files, err := r.replacements(op, !rollback)
	if err != nil {
		return err
	}
	if err = r.checkFiles(files, rollback); err != nil {
		return err
	}
	pending, previous, next := Applying, Aborted, Applied
	if rollback {
		pending, previous, next = RollingBack, Applied, RolledBack
	}
	if err = r.saveRetirement(op, pending); err != nil {
		return err
	}
	if err = r.install(files, !rollback); err == nil {
		err = commit()
	}
	if err != nil {
		if restore := r.install(files, rollback); restore != nil {
			return errors.Join(err, restore)
		}
		return errors.Join(err, r.saveRetirement(op, previous))
	}
	return r.saveRetirement(op, next)
}

func (r *Repository) committed(op *Retirement) (bool, error) {
	action := op.Action
	if op.State == RollingBack {
		action = domain.ActionRollbackRetiredDocs
	}
	return r.hasAuditEvent(func(ev domain.AuditEvent) bool {
		return ev.Action == string(action) && ev.Details["operation_id"] == op.ID && ev.Details["plan_checksum"] == op.PlanChecksum
	})
}

func (r *Repository) hasAuditEvent(matches func(domain.AuditEvent) bool) (bool, error) {
	name, err := r.ResolvePath(path.Join(DirAudit, "events.jsonl"))
	if err != nil {
		return false, err
	}
	f, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for {
		var ev domain.AuditEvent
		if err := dec.Decode(&ev); err == io.EOF {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if matches(ev) {
			return true, nil
		}
	}
}

func (r *Repository) visitRetirements(project string, visit func(*Retirement) error) error {
	dir, err := r.ResolvePath(path.Join(DirProjects, project, "_retired"))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || !validOperationID(e.Name()) {
			continue
		}
		op, err := r.ReadRetirement(project, e.Name())
		// Interruption during snapshot creation precedes all canonical writes.
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
			continue
		}
		if err != nil {
			return err
		}
		if err = visit(op); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) RecoverOperations() error {
	entries, err := os.ReadDir(r.ProjectsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || domain.ValidateProjectSlug(entry.Name()) != nil {
			continue
		}
		if err := r.RecoverDocChanges(entry.Name()); err != nil {
			return err
		}
		err = r.visitRetirements(entry.Name(), func(op *Retirement) error {
			if op.State != Applying && op.State != RollingBack {
				return nil
			}
			committed, err := r.committed(op)
			if err != nil {
				return err
			}
			files, err := r.replacements(op, false)
			if err != nil {
				return err
			}
			forward := committed == (op.State == Applying)
			if err = r.install(files, forward); err != nil {
				return fmt.Errorf("recover operation %s: %w", op.ID, err)
			}
			state := Applied
			if !forward {
				state = Aborted
				if committed {
					state = RolledBack
				}
			}
			return r.saveRetirement(op, state)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// A registry edit cannot release a retired UID for reuse.
func (r *Repository) RetiredUIDs(project string) (map[string]bool, error) {
	result := make(map[string]bool)
	err := r.visitRetirements(project, func(op *Retirement) error {
		if op.State == Applied || op.State == Applying || op.State == RollingBack {
			for key := range op.Docs {
				result[key] = true
			}
		}
		return nil
	})
	return result, err
}
