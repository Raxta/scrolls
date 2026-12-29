package fsrepo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

const (
	DirDocVersions                 = "_versions"
	initialDocAction domain.Action = "initial"
)

// A restore copies the body from a version of the same UID. A batch undo
// also records the publication that replaced that version.
type DocRestoreSource struct {
	SourceVersionID   string `json:"source_version_id,omitempty"`
	SourceOperationID string `json:"source_operation_id,omitempty"`
}

// DocVersionChange identifies the operation that published this revision.
// A legacy page has no known actor, run or operation.
type DocVersionChange struct {
	Timestamp   time.Time     `json:"timestamp"`
	Actor       string        `json:"actor,omitempty"`
	Action      domain.Action `json:"action"`
	RunID       string        `json:"run_id,omitempty"`
	OperationID string        `json:"operation_id,omitempty"`
	DocRestoreSource
}

func (c DocVersionChange) WithSource(source DocRestoreSource) DocVersionChange {
	c.DocRestoreSource = source
	return c
}

type DocVersion struct {
	UID               domain.EntityUID `json:"uid"`
	VersionID         string           `json:"version_id,omitempty"`
	PreviousVersionID string           `json:"previous_version_id,omitempty"`
	Revision          string           `json:"revision"`
	DocVersionChange
}

// DocVersionPlan is the journal entry for one page. Only the manifest makes
// prepared snapshots visible. A rollback must preserve an existing first entry.
type DocVersionPlan struct {
	UID         domain.EntityUID `json:"uid"`
	Previous    *DocVersion      `json:"previous,omitempty"`
	Version     DocVersion       `json:"version"`
	HadManifest bool             `json:"had_manifest"`
}

func docHistoryDir(uid domain.EntityUID) (string, error) {
	if uid.Type != domain.EntityTypeDoc {
		return "", domain.NewValidationError("uid", "invalid_entity_type", "history requires a document UID")
	}
	if _, err := domain.NewEntityUID(uid.Project, uid.Type, uid.LocalID); err != nil {
		return "", err
	}
	return path.Join(DirProjects, uid.Project, DirDocVersions, uid.LocalID+".history"), nil
}

func (v DocVersion) computeID() (string, error) {
	// Including the predecessor distinguishes A -> B -> A even at one timestamp.
	v.VersionID = ""
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(data), nil
}

func (v DocVersion) validate(uid domain.EntityUID, previousID string) error {
	id, err := v.computeID()
	if err != nil || v.UID != uid || v.VersionID != id || v.PreviousVersionID != previousID ||
		v.Timestamp.IsZero() || strings.TrimSpace(string(v.Action)) == "" {
		return domain.NewValidationError("version_id", "invalid_doc_version", fmt.Sprintf("invalid version %q of %s", v.VersionID, uid))
	}
	if v.Action == initialDocAction {
		if previousID != "" || v.Actor != "" || v.RunID != "" || v.OperationID != "" {
			return domain.NewValidationError("version_id", "invalid_doc_version", "invalid initial version")
		}
	} else if strings.TrimSpace(v.Actor) == "" || strings.TrimSpace(v.RunID) == "" || strings.TrimSpace(v.OperationID) == "" {
		return domain.NewValidationError("version_id", "invalid_doc_version", "actor, run_id and operation_id are required")
	}
	if v.DocRestoreSource != (DocRestoreSource{}) && (v.Action != domain.ActionPublishDocBatch || v.SourceVersionID == "" || previousID == "") {
		return domain.NewValidationError("version_id", "invalid_doc_version", "invalid restoration source")
	}
	return nil
}

func newDocVersion(uid domain.EntityUID, raw []byte, previousID string, change DocVersionChange) (DocVersion, error) {
	doc, err := markdown.ParseDoc(raw)
	if err != nil {
		return DocVersion{}, err
	}
	if doc.UID() != uid {
		return DocVersion{}, domain.NewValidationError("uid", "id_path_mismatch", fmt.Sprintf("expected %s, got %s", uid, doc.UID()))
	}
	if change.Action == initialDocAction {
		change.Timestamp = doc.UpdatedAt
	}
	change.Timestamp = change.Timestamp.UTC()
	v := DocVersion{UID: uid, Revision: doc.Revision, PreviousVersionID: previousID, DocVersionChange: change}
	v.VersionID, err = v.computeID()
	if err != nil {
		return DocVersion{}, err
	}
	return v, v.validate(uid, previousID)
}

func (r *Repository) readDocManifest(uid domain.EntityUID) ([]DocVersion, error) {
	dir, err := docHistoryDir(uid)
	if err != nil {
		return nil, err
	}
	data, err := r.optionalFile(path.Join(dir, "manifest.json"))
	if err != nil || data == nil {
		return nil, err
	}
	var versions []DocVersion
	if err := json.Unmarshal(data, &versions); err != nil || len(versions) == 0 {
		return nil, domain.NewValidationError("manifest", "invalid_doc_manifest", fmt.Sprintf("invalid version manifest for %s", uid))
	}
	previousID := ""
	seen := make(map[string]bool, len(versions))
	for _, v := range versions {
		if err := v.validate(uid, previousID); err != nil {
			if issue, ok := domain.AsDomainError(err); ok {
				issue.Details["version_id"] = v.VersionID
			}
			return nil, err
		}
		if v.SourceVersionID != "" && !seen[v.SourceVersionID] {
			return nil, domain.NewValidationError("source_version_id", "invalid_doc_version", "restoration source must precede the restored version")
		}
		seen[v.VersionID] = true
		previousID = v.VersionID
	}
	return versions, nil
}

func (r *Repository) docVersions(uid domain.EntityUID) ([]DocVersion, []byte, error) {
	versions, err := r.readDocManifest(uid)
	if err != nil || versions != nil {
		return versions, nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, nil, err
	}
	raw, err := r.ReadFile(rel)
	if err != nil {
		return nil, nil, err
	}
	v, err := newDocVersion(uid, raw, "", DocVersionChange{Action: initialDocAction})
	if err != nil {
		return nil, nil, err
	}
	return []DocVersion{v}, raw, nil
}

// ListDocVersions returns published metadata in predecessor order, oldest first.
// Reading a page without history never creates files.
func (r *Repository) ListDocVersions(uid domain.EntityUID) ([]DocVersion, error) {
	versions, _, err := r.docVersions(uid)
	return versions, err
}

func (r *Repository) ReadDocVersion(uid domain.EntityUID, versionID string) (DocVersion, []byte, error) {
	versions, legacy, err := r.docVersions(uid)
	if err != nil {
		return DocVersion{}, nil, err
	}
	for _, v := range versions {
		if v.VersionID == versionID {
			if legacy != nil {
				return v, legacy, nil
			}
			raw, err := r.ReadDocSnapshot(v)
			if err != nil {
				return DocVersion{}, nil, err
			}
			return v, raw, nil
		}
	}
	return DocVersion{}, nil, domain.NewNotFoundError(versionID, fmt.Sprintf("version %q of %s not found", versionID, uid))
}

func (v DocVersion) snapshotPath() (string, error) {
	dir, err := docHistoryDir(v.UID)
	if err != nil {
		return "", err
	}
	if err := v.validate(v.UID, v.PreviousVersionID); err != nil {
		return "", err
	}
	return path.Join(dir, v.VersionID+".snapshot"), nil
}

// ReadDocSnapshot also serves recovery before the manifest is installed.
// Public reads must use ReadDocVersion to check membership in the manifest.
func (r *Repository) ReadDocSnapshot(v DocVersion) ([]byte, error) {
	rel, err := v.snapshotPath()
	if err != nil {
		return nil, err
	}
	raw, err := r.optionalFile(rel)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, domain.NewValidationError("version_id", "missing_doc_snapshot", fmt.Sprintf("missing snapshot for %s version %s", v.UID, v.VersionID))
	}
	doc, err := markdown.ParseDoc(raw)
	if err != nil || doc.UID() != v.UID || doc.Revision != v.Revision {
		return nil, domain.NewValidationError("version_id", "invalid_doc_snapshot", fmt.Sprintf("invalid snapshot for %s version %s", v.UID, v.VersionID))
	}
	return raw, nil
}

func (r *Repository) saveDocSnapshot(v DocVersion, raw []byte) error {
	rel, err := v.snapshotPath()
	if err != nil {
		return err
	}
	// Under the caller's entity lock, install accepts only a missing file
	// or an exact retry. It refuses to replace different bytes.
	return r.install([]replacement{{rel: rel, after: raw}}, true)
}

// PlanDocVersion validates history and computes the version IDs without writing.
// A nil before denotes creation.
func (r *Repository) PlanDocVersion(uid domain.EntityUID, before, after []byte, change DocVersionChange) (*DocVersionPlan, error) {
	versions, err := r.readDocManifest(uid)
	if err != nil {
		return nil, err
	}
	rel, err := EntityRelPath(uid)
	if err != nil {
		return nil, err
	}
	current, err := r.optionalFile(rel)
	if err != nil {
		return nil, err
	}
	if !sameFile(current, before) {
		return nil, domain.NewConflictError(uid.String(), markdown.ComputeRevision(current), "document changed before snapshot")
	}

	plan := &DocVersionPlan{UID: uid, HadManifest: versions != nil}
	previousID := ""
	if plan.HadManifest {
		previous := versions[len(versions)-1]
		plan.Previous = &previous
		prior, err := r.ReadDocSnapshot(previous)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(before, prior) {
			return nil, domain.NewConflictError(uid.String(), markdown.ComputeRevision(before), "document does not match the last recorded version")
		}
	} else if before != nil {
		initial, err := newDocVersion(uid, before, "", DocVersionChange{Action: initialDocAction})
		if err != nil {
			return nil, err
		}
		plan.Previous = &initial
	}
	if plan.Previous != nil {
		previousID = plan.Previous.VersionID
	}
	if change.Action == initialDocAction || bytes.Equal(before, after) {
		return nil, domain.NewValidationError("version", "invalid_change", "a new version requires a change and a publishing action")
	}
	plan.Version, err = newDocVersion(uid, after, previousID, change)
	return plan, err
}

// PrepareDocVersion requires the project and entity locks. All snapshots are
// durable before the caller changes the live file.
func (r *Repository) PrepareDocVersion(uid domain.EntityUID, before, after []byte, change DocVersionChange) (*DocVersionPlan, error) {
	plan, err := r.PlanDocVersion(uid, before, after, change)
	if err != nil {
		return nil, err
	}
	if !plan.HadManifest && plan.Previous != nil {
		if err := r.saveDocSnapshot(*plan.Previous, before); err != nil {
			return nil, err
		}
	}
	if err := r.saveDocSnapshot(plan.Version, after); err != nil {
		return nil, err
	}
	return plan, nil
}

// InstallDocVersion switches only the manifest under the same locks as
// PrepareDocVersion. Reverse installation is for uncommitted journal recovery.
func (r *Repository) InstallDocVersion(plan *DocVersionPlan, forward bool) error {
	if plan == nil || plan.Version.Action == initialDocAction || (plan.Previous == nil && plan.HadManifest) {
		return domain.NewValidationError("version", "invalid_plan", "invalid document version plan")
	}
	versions, err := r.readDocManifest(plan.UID)
	if err != nil {
		return err
	}
	previousID := ""
	if plan.Previous != nil {
		p := *plan.Previous
		if err := p.validate(plan.UID, p.PreviousVersionID); err != nil {
			return err
		}
		if plan.HadManifest == (p.Action == initialDocAction) {
			return domain.NewValidationError("version", "invalid_plan", "inconsistent predecessor")
		}
		previousID = p.VersionID
	}
	if err := plan.Version.validate(plan.UID, previousID); err != nil {
		return err
	}

	applied := len(versions) > 0 && versions[len(versions)-1].VersionID == plan.Version.VersionID
	if applied {
		versions = versions[:len(versions)-1]
		if !plan.HadManifest {
			versions = nil
		}
	}
	hasManifest := len(versions) > 0
	if hasManifest != plan.HadManifest || (hasManifest && versions[len(versions)-1].VersionID != previousID) {
		return domain.NewConflictError(plan.UID.String(), "", "document history changed during operation")
	}
	if forward {
		if plan.Previous != nil {
			if _, err = r.ReadDocSnapshot(*plan.Previous); err != nil {
				return err
			}
			if !plan.HadManifest {
				versions = append(versions, *plan.Previous)
			}
		}
		if _, err = r.ReadDocSnapshot(plan.Version); err != nil {
			return err
		}
		versions = append(versions, plan.Version)
	}
	if forward == applied {
		return nil
	}
	dir, err := docHistoryDir(plan.UID)
	if err != nil {
		return err
	}
	rel := path.Join(dir, "manifest.json")
	if len(versions) == 0 {
		abs, err := r.ResolvePath(rel)
		if err != nil {
			return err
		}
		return os.Remove(abs)
	}
	data, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	return r.WriteFileAtomic(rel, append(data, '\n'))
}
