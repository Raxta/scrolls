package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// CreateDocRequest defines the inputs for creating a new documentation page under docs/.
type CreateDocRequest struct {
	Caller         Caller           `json:"caller"`
	ProjectID      string           `json:"project_id"`
	DocID          string           `json:"doc_id"`
	Title          string           `json:"title"`
	Status         domain.DocStatus `json:"status,omitempty"`
	Tags           []string         `json:"tags,omitempty"`
	RelatedADRs    []string         `json:"related_adrs,omitempty"`
	ExternalSource *string          `json:"external_source,omitempty"`
	ExternalID     *string          `json:"external_id,omitempty"`
	Body           string           `json:"body,omitempty"`
	CreatedAt      *time.Time       `json:"created_at,omitempty"`
	UpdatedAt      *time.Time       `json:"updated_at,omitempty"`
	DryRun         bool             `json:"dry_run,omitempty"`
}

// UpdateDocSectionRequest defines the inputs for fence-aware replacement of an H2/H3 section.
type UpdateDocSectionRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	DocID            string `json:"doc_id"`
	Heading          string `json:"heading"`
	Content          string `json:"content"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// AppendDocRequest defines the inputs for appending new Markdown content to the end of a document.
type AppendDocRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	DocID            string `json:"doc_id"`
	Content          string `json:"content"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// ReplaceDocBodyRequest defines the inputs for replacing a document's entire Markdown body.
// Agents are restricted to "draft" documents; harness may replace "draft" or "active" documents.
type ReplaceDocBodyRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	DocID            string `json:"doc_id"`
	Body             string `json:"body"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// SetDocStatusRequest defines the inputs for transitioning a document between draft, active, and deprecated (harness only).
type SetDocStatusRequest struct {
	Caller           Caller           `json:"caller"`
	ProjectID        string           `json:"project_id"`
	DocID            string           `json:"doc_id"`
	Status           domain.DocStatus `json:"status"`
	ExpectedRevision string           `json:"expected_revision"`
	DryRun           bool             `json:"dry_run,omitempty"`
}

// CreateDoc creates a new documentation file under projects/<project>/docs/... atomically,
// updates SQLite (with dirty fallback), and emits audit + SSE events.
func (s *AppService) CreateDoc(ctx context.Context, req CreateDocRequest) (*domain.Doc, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCreateDoc); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "empty", "doc title must not be empty")
	}

	status := req.Status
	if status == "" {
		status = domain.DocStatusDraft
	}
	if err := domain.ValidateDocCreateStatus(req.Caller.Role, status); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(req.ExternalSource, req.ExternalID)
	if err != nil {
		return nil, err
	}
	auditNow := s.now()
	createdAt, updatedAt, err := resolveCreateTimestamps(req.Caller.Role, auditNow, req.CreatedAt, req.UpdatedAt)
	if err != nil {
		return nil, err
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeDoc, req.DocID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	relPath, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return nil, err
	}

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionCreateDoc)
	if err != nil {
		return nil, err
	}
	// Deduplication can return an existing page directly from disk.
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, err
	}
	retired, err := s.repo.RetiredUIDs(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if retired[uidStr] {
		return nil, domain.NewConflictError(uidStr, "", "document UID is reserved by a retirement")
	}

	// Idempotent deduplication by (project, type=doc, external_source, external_id).
	if extSrc != nil && extID != nil {
		_, existingLocalID, err := s.db.FindEntityByExternalRef(ctx, req.ProjectID, domain.EntityTypeDoc, *extSrc, *extID)
		if err != nil {
			return nil, err
		}
		if existingLocalID != "" {
			if existing, _, readErr := s.repo.ReadDoc(req.ProjectID, existingLocalID); readErr == nil {
				return existing, nil
			}
		}
	}

	exists, err := s.repo.Exists(relPath)
	if err != nil {
		return nil, err
	}
	if exists {
		var curRev string
		if existing, _, readErr := s.repo.ReadDoc(req.ProjectID, req.DocID); readErr == nil {
			curRev = existing.Revision
		}
		return nil, domain.NewConflictError(uidStr, curRev, fmt.Sprintf("document %q already exists", req.DocID))
	}

	relatedADRs, err := s.validateADRRefs(req.ProjectID, req.RelatedADRs)
	if err != nil {
		return nil, err
	}

	doc := &domain.Doc{
		ID:             req.DocID,
		Project:        req.ProjectID,
		Title:          title,
		Status:         status,
		Tags:           dedupStrings(req.Tags),
		RelatedADRs:    relatedADRs,
		ExternalSource: extSrc,
		ExternalID:     extID,
		Body:           req.Body,
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
	}

	auditDetails := map[string]any{
		"status": string(doc.Status),
	}
	if extSrc != nil && extID != nil {
		auditDetails["external_source"] = *extSrc
		auditDetails["external_id"] = *extID
	}

	return s.saveDoc(ctx, req.Caller, proj, doc, nil, req.DryRun, auditNow, domain.ActionCreateDoc, "doc.create", auditDetails)
}

// UpdateDocSection performs a fence-aware replacement of a single H2 or H3 section in a document.
// Deprecated documents cannot be edited and return IMMUTABLE_ENTITY.
func (s *AppService) UpdateDocSection(ctx context.Context, req UpdateDocSectionRequest) (*domain.Doc, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateDocSection); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	heading := strings.TrimSpace(req.Heading)
	if heading == "" {
		return nil, domain.NewValidationError("heading", "empty", "section heading must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeDoc, req.DocID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionUpdateDocSection)
	if err != nil {
		return nil, err
	}

	doc, before, err := s.readDocForWrite(uid)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateDocEdit(req.Caller.Role, doc.Status, domain.ActionUpdateDocSection, uidStr); err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, doc.Revision); err != nil {
		return nil, err
	}

	updatedBody, err := markdown.UpdateDocSection(doc.Body, heading, req.Content)
	if err != nil {
		return nil, err
	}

	if strings.Trim(markdown.NormalizeLF(updatedBody), "\n") == doc.Body {
		return doc, nil
	}
	doc.Body = updatedBody
	doc.UpdatedAt = s.now()
	return s.saveDoc(ctx, req.Caller, proj, doc, before, req.DryRun, doc.UpdatedAt, domain.ActionUpdateDocSection, "doc.update_section", map[string]any{"heading": heading})
}

// AppendDoc appends Markdown content to the end of a non-deprecated document.
func (s *AppService) AppendDoc(ctx context.Context, req AppendDocRequest) (*domain.Doc, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionAppendDoc); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if strings.TrimSpace(req.Content) == "" {
		return nil, domain.NewValidationError("content", "empty", "append content must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeDoc, req.DocID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionAppendDoc)
	if err != nil {
		return nil, err
	}

	doc, before, err := s.readDocForWrite(uid)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateDocEdit(req.Caller.Role, doc.Status, domain.ActionAppendDoc, uidStr); err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, doc.Revision); err != nil {
		return nil, err
	}

	existing := strings.TrimRight(markdown.NormalizeLF(doc.Body), "\n")
	addition := strings.Trim(markdown.NormalizeLF(req.Content), "\n")
	if existing == "" {
		doc.Body = addition
	} else {
		doc.Body = existing + "\n\n" + addition
	}

	doc.UpdatedAt = s.now()
	return s.saveDoc(ctx, req.Caller, proj, doc, before, req.DryRun, doc.UpdatedAt, domain.ActionAppendDoc, "doc.append", nil)
}

// ReplaceDocBody replaces the entire Markdown body of a document.
// Agents may only call ReplaceDocBody on "draft" documents; harness may call it on "draft" or "active" documents.
// Deprecated documents return IMMUTABLE_ENTITY.
func (s *AppService) ReplaceDocBody(ctx context.Context, req ReplaceDocBodyRequest) (*domain.Doc, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionReplaceDocBody); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeDoc, req.DocID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionReplaceDocBody)
	if err != nil {
		return nil, err
	}

	doc, before, err := s.readDocForWrite(uid)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateDocEdit(req.Caller.Role, doc.Status, domain.ActionReplaceDocBody, uidStr); err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, doc.Revision); err != nil {
		return nil, err
	}

	if strings.Trim(markdown.NormalizeLF(req.Body), "\n") == doc.Body {
		return doc, nil
	}
	doc.Body = req.Body
	doc.UpdatedAt = s.now()
	return s.saveDoc(ctx, req.Caller, proj, doc, before, req.DryRun, doc.UpdatedAt, domain.ActionReplaceDocBody, "doc.replace_body", nil)
}

// SetDocStatus transitions a document between draft, active, and deprecated (harness only).
func (s *AppService) SetDocStatus(ctx context.Context, req SetDocStatusRequest) (*domain.Doc, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionSetDocStatus); err != nil {
		return nil, err
	}
	if !req.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", req.Status))
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeDoc, req.DocID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionSetDocStatus)
	if err != nil {
		return nil, err
	}

	doc, before, err := s.readDocForWrite(uid)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, doc.Revision); err != nil {
		return nil, err
	}
	if err := domain.ValidateDocStatusTransition(req.Caller.Role, doc.Status, req.Status); err != nil {
		return nil, err
	}

	prevStatus := doc.Status
	doc.Status = req.Status
	doc.UpdatedAt = s.now()
	return s.saveDoc(ctx, req.Caller, proj, doc, before, req.DryRun, doc.UpdatedAt, domain.ActionSetDocStatus, "doc.set_status", map[string]any{
		"from": string(prevStatus), "to": string(req.Status),
	})
}

func (s *AppService) readDocForWrite(uid domain.EntityUID) (*domain.Doc, []byte, error) {
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, nil, err
	}
	doc, raw, err := s.repo.ReadDoc(uid.Project, uid.LocalID)
	if err != nil {
		return nil, nil, err
	}
	if doc.UID() != uid {
		return nil, nil, domain.NewValidationError("uid", "id_path_mismatch", "document does not match its path")
	}
	return doc, raw, nil
}

func newDocOperation(c Caller, now time.Time, action domain.Action, auditAction, auditUID string) *fsrepo.DocOperation {
	var id [16]byte
	rand.Read(id[:])
	return &fsrepo.DocOperation{
		Change:      fsrepo.DocVersionChange{Timestamp: now, Actor: c.Actor, RunID: c.RunID, Action: action, OperationID: hex.EncodeToString(id[:])},
		AuditAction: auditAction, AuditUID: auditUID,
	}
}

// The synced JSONL receipt commits both the live bytes and the manifest.
// SQLite can replay the receipt independently if the mirror is unavailable.
func (s *AppService) recordDocReceipt(ctx context.Context, op *fsrepo.DocOperation, ev domain.AuditEvent) error {
	if len(op.Plans) != 0 {
		if ev.Details == nil {
			ev.Details = map[string]any{}
		}
		ev.Details["operation_id"] = op.Change.OperationID
		ev.Details["plan_checksum"] = op.Checksum
	}
	ev.Timestamp, ev.Actor, ev.RunID = op.Change.Timestamp, op.Change.Actor, op.Change.RunID
	ev.Action, ev.EntityUID = op.AuditAction, op.AuditUID
	saved, err := s.auditLog.Log(context.WithoutCancel(ctx), ev)
	if err != nil && saved.ID != 0 {
		s.indexer.MarkDirty(path.Join(fsrepo.DirAudit, audit.FileEvents))
		s.logger.Warn("audit mirror failed", "run_id", ev.RunID, "error", err)
		return nil
	}
	return err
}

// The caller holds both the project and entity locks until indexing and SSE
// are complete. A preview only formats the document.
func (s *AppService) saveDoc(ctx context.Context, c Caller, project *domain.Project, doc *domain.Doc, before []byte,
	dryRun bool, now time.Time, action domain.Action, auditAction string, details map[string]any) (*domain.Doc, error) {
	raw, err := markdown.FormatDoc(doc)
	if err != nil {
		return nil, err
	}
	prev := doc.Revision
	doc.Revision = markdown.ComputeRevision(raw)
	if dryRun {
		return doc, nil
	}
	uid := doc.UID()
	rel, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return nil, err
	}
	op := newDocOperation(c, now, action, auditAction, uid.String())
	file := fsrepo.ImportFile{Path: rel, UID: uid, Original: before, Data: raw, Revision: doc.Revision}
	saved := false
	err = s.indexer.ApplyDocWrite(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := s.repo.ApplyDocChanges([]fsrepo.ImportFile{file}, op, func() error {
			err := s.recordDocReceipt(ctx, op, domain.AuditEvent{
				Role: c.Role, PrevRev: prev, NewRev: doc.Revision, Details: details,
			})
			saved = err == nil
			return err
		})
		if err != nil {
			s.markPendingDocWrite(project.ID)
			if saved {
				return domain.NewIndexDirtyError(doc.Revision, fmt.Sprintf("doc saved, recovery pending: %v", err))
			}
			return err
		}
		rec, err := s.buildEntityRecordFromDisk(rel, project.Prefix)
		if err != nil {
			s.indexer.MarkDirty(rel)
			return domain.NewIndexDirtyError(doc.Revision, fmt.Sprintf("doc saved to disk, but record build failed: %v", err))
		}
		return s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{rel}, doc.Revision)
	})
	if !saved {
		return nil, err
	}
	event := audit.EventEntityUpdated
	if before == nil {
		event = audit.EventEntityCreated
	}
	payload := map[string]any{"entity_type": string(domain.EntityTypeDoc), "revision": doc.Revision, "action": auditAction}
	switch action {
	case domain.ActionCreateDoc:
		payload["status"] = string(doc.Status)
	case domain.ActionUpdateDocSection:
		payload["heading"] = details["heading"]
	case domain.ActionSetDocStatus:
		payload["from"], payload["status"] = details["from"], string(doc.Status)
	}
	s.publishEvent(audit.Event{Type: event, Timestamp: now, Project: doc.Project, EntityUID: uid.String(),
		Actor: c.Actor, RunID: c.RunID, Payload: payload})
	return doc, err
}

func (s *AppService) markPendingDocWrite(project string) {
	pending := fsrepo.PendingDocPath(project)
	if exists, err := s.repo.Exists(pending); err != nil || exists {
		s.indexer.MarkDirty(pending)
	}
}
