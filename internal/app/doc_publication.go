package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type PublishDocBatchRequest struct {
	PreviewDocBatchRequest
	Caller      Caller `json:"-"`
	OperationID string `json:"operation_id" jsonschema:"Choose a unique key within this project. Reuse it only for retries of this publication."`
	PlanID      string `json:"plan_id" jsonschema:"Use plan_id and the same decisions from a ready preview_doc_batch response."`
	DryRun      bool   `json:"dry_run,omitempty" jsonschema:"Recheck without writing. Version IDs and revisions are provisional until published."`
}

type GetDocPublicationRequest struct {
	ProjectID   string `json:"project"`
	OperationID string `json:"operation_id"`
}

type DocVersionPair struct {
	UID               string `json:"uid"`
	PreviousVersionID string `json:"previous_version_id"`
	VersionID         string `json:"version_id"`
	PreviousRevision  string `json:"previous_revision"`
	Revision          string `json:"revision"`
	fsrepo.DocRestoreSource
}

type DocPublication struct {
	DocBatchScope
	OperationID   string             `json:"operation_id"`
	PlanID        string             `json:"plan_id"`
	BatchRevision string             `json:"batch_revision"`
	Status        string             `json:"status"`
	Actor         string             `json:"actor"`
	RunID         string             `json:"run_id"`
	Decisions     []DocBatchDecision `json:"decisions,omitempty"`
	Docs          []DocVersionPair   `json:"docs" jsonschema:"Changed documents only, ordered by UID."`
}

func (out *DocPublication) addPair(plan fsrepo.DocVersionPlan) {
	out.Docs = append(out.Docs, DocVersionPair{
		UID: plan.UID.String(), PreviousVersionID: plan.Previous.VersionID, VersionID: plan.Version.VersionID,
		PreviousRevision: plan.Previous.Revision, Revision: plan.Version.Revision,
		DocRestoreSource: plan.Version.DocRestoreSource,
	})
}

func (out *DocPublication) checksum() (string, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return markdown.ComputeRevision(raw), nil
}

func (s *AppService) GetDocPublication(ctx context.Context, role domain.Role, req GetDocPublicationRequest) (*DocPublication, error) {
	if err := domain.CheckRolePermission(role, domain.ActionGetDocPublication); err != nil {
		return nil, err
	}
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := s.lookupDocPublication(req.ProjectID, req.OperationID)
	if err == nil && out == nil {
		return nil, domain.NewNotFoundError(req.OperationID, "no committed document publication for this operation")
	}
	return out, err
}

// Callers hold the project lock or LockAll. A later edit, retirement or
// index rebuild must not change the original publication's version pairs.
func (s *AppService) lookupDocPublication(project, operationID string) (*DocPublication, error) {
	if operationID == "" || strings.TrimSpace(operationID) != operationID || len(operationID) > 128 || !utf8.ValidString(operationID) {
		return nil, domain.NewValidationError("operation_id", "invalid_operation_id", "use 1 to 128 UTF-8 bytes without surrounding whitespace")
	}
	ev, err := s.repo.DocPublicationReceipt(project, "", operationID)
	if err != nil || ev == nil {
		return nil, err
	}
	raw, err := json.Marshal(ev.Details)
	if err != nil {
		return nil, err
	}
	var out DocPublication
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out.ProjectID, out.Actor, out.RunID, out.Status = project, ev.Actor, ev.RunID, fsrepo.DocBatchPublished
	sum, err := out.checksum()
	if err != nil || sum != ev.Details["publication_checksum"] {
		return nil, domain.NewValidationError("operation_id", "invalid_publication", "publication receipt checksum mismatch")
	}
	return &out, nil
}

func (plan *DocBatchPlan) checkPublication(planID string) error {
	for _, page := range plan.Docs {
		reason := page.Conflict
		if page.NeedsDecision {
			reason = "decision_required"
		}
		for _, link := range page.Links {
			if reason == "" && link.Change == "new_issue" && link.Broken {
				reason = link.Reason
			}
		}
		if reason != "" {
			de := domain.NewConflictError(page.UID, page.CurrentRevision, "resolve the document conflict and preview the batch again")
			de.Details["reason"] = reason
			return de
		}
	}
	if !plan.Ready || planID != plan.PlanID {
		return domain.NewError(domain.ErrCodeConflict, "preview the changed batch, decisions, project or links again", map[string]any{
			"batch_id": plan.BatchID, "reason": "stale_plan",
		})
	}
	return nil
}

func (s *AppService) PublishDocBatch(ctx context.Context, req PublishDocBatchRequest) (*DocPublication, error) {
	unlock := s.locks.LockAll()
	defer unlock()
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionPublishDocBatch); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.PlanID) == "" {
		return nil, domain.NewValidationError("plan_id", "empty", "supply plan_id from a ready preview")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	decisions := slices.Clone(req.Decisions)
	slices.SortFunc(decisions, func(a, b DocBatchDecision) int { return strings.Compare(a.UID, b.UID) })
	saved, err := s.lookupDocPublication(req.ProjectID, req.OperationID)
	if err != nil {
		return nil, err
	}
	if saved != nil {
		if saved.BatchID != req.BatchID || saved.PlanID != req.PlanID || saved.Actor != req.Caller.Actor ||
			saved.RunID != req.Caller.RunID || !slices.Equal(saved.Decisions, decisions) {
			return nil, domain.NewError(domain.ErrCodeConflict, "operation_id was used for a different publication",
				map[string]any{"operation_id": req.OperationID, "reason": "operation_id_reused"})
		}
		return saved, nil
	}
	project, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionPublishDocBatch)
	if err != nil {
		return nil, err
	}
	if err := s.indexer.CheckPublicationGraph(); err != nil {
		return nil, err
	}
	batch, err := s.readStagedDocBatch(req.ProjectID, req.BatchID)
	if err != nil {
		return nil, err
	}
	plan, err := s.buildDocBatchPlan(ctx, req.Caller.Role, batch, decisions)
	if err != nil {
		return nil, err
	}
	if err := plan.checkPublication(req.PlanID); err != nil {
		return nil, err
	}
	op := newDocOperation(req.Caller, s.now(), domain.ActionPublishDocBatch, string(domain.ActionPublishDocBatch), project.UID().String())
	op.Change.OperationID = req.OperationID
	out := &DocPublication{
		DocBatchScope: req.DocBatchScope, OperationID: req.OperationID, PlanID: plan.PlanID, BatchRevision: batch.Revision,
		Actor: req.Caller.Actor, RunID: req.Caller.RunID, Status: fsrepo.DocBatchPublished,
		Decisions: decisions, Docs: []DocVersionPair{},
	}
	files, err := s.publicationFiles(ctx, batch, op.Change)
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		out.Status = "preview"
		for _, file := range files {
			version, err := s.repo.PlanDocVersion(file.UID, file.Original, file.Data, op.Change.WithSource(file.Restore))
			if err != nil {
				return nil, err
			}
			out.addPair(*version)
		}
		return out, nil
	}
	return s.commitDocPublication(ctx, project, op, files, out)
}

func (s *AppService) publicationFiles(ctx context.Context, batch *fsrepo.DocBatch, change fsrepo.DocVersionChange) ([]fsrepo.ImportFile, error) {
	var files []fsrepo.ImportFile
	for _, proposal := range batch.Docs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		uid, err := domain.ParseEntityUID(proposal.UID)
		if err != nil {
			return nil, err
		}
		live, before, err := s.readDocForWrite(uid)
		if err != nil {
			return nil, err
		}
		if err := checkRevision(proposal.UID, proposal.ExpectedRevision, live.Revision); err != nil {
			return nil, err
		}
		if proposal.Body == live.Body {
			continue
		}
		live.Body, live.UpdatedAt = proposal.Body, change.Timestamp
		raw, err := markdown.FormatDoc(live)
		if err != nil {
			return nil, err
		}
		rel, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return nil, err
		}
		files = append(files, fsrepo.ImportFile{UID: uid, Path: rel, Original: before, Data: raw, Revision: markdown.ComputeRevision(raw), Restore: proposal.DocRestoreSource})
	}
	return files, nil
}

// Keep the indexer lock from the first snapshot through the single SQLite
// transaction. If indexing fails, recover the batch as a unit, never by UID.
func (s *AppService) commitDocPublication(ctx context.Context, project *domain.Project, op *fsrepo.DocOperation, files []fsrepo.ImportFile, out *DocPublication) (*DocPublication, error) {
	committed := false
	receipt := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, plan := range op.Plans {
			out.addPair(plan)
		}
		sum, err := out.checksum()
		if err != nil {
			return err
		}
		err = s.recordDocReceipt(ctx, op, domain.AuditEvent{Role: domain.RoleHarness, Details: map[string]any{
			"operation_id": out.OperationID, "batch_id": out.BatchID, "plan_id": out.PlanID, "batch_revision": out.BatchRevision,
			"docs": out.Docs, "decisions": out.Decisions, "publication_checksum": sum,
		}})
		committed = err == nil
		return err
	}
	err := s.indexer.ApplyDocWrite(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(files) == 0 {
			// An unchanged batch still consumes its IDs without creating versions.
			return receipt()
		}
		err := s.repo.ApplyDocChanges(files, op, receipt)
		if !committed {
			s.markPendingDocWrite(project.ID)
			return err
		}
		if err == nil {
			err = s.indexDocPublication(context.WithoutCancel(ctx), project, files)
		}
		if err != nil {
			s.indexer.MarkDirty(fsrepo.PendingDocPath(project.ID))
			de := domain.NewIndexDirtyError(out.BatchRevision, fmt.Sprintf("publication committed, recovery pending: %v", err))
			de.Details["operation_id"], de.Details["batch_id"] = out.OperationID, out.BatchID
			return de
		}
		return nil
	})
	if !committed {
		if de, ok := domain.AsDomainError(err); ok {
			return nil, de
		}
		return nil, domain.NewPreconditionFailedError("publication_failed", map[string]any{
			"operation_id": out.OperationID, "disk_saved": false,
		}, err.Error())
	}
	for _, page := range out.Docs {
		s.publishEvent(audit.Event{Type: audit.EventEntityUpdated, Project: project.ID, EntityUID: page.UID,
			Timestamp: op.Change.Timestamp, Actor: out.Actor, RunID: out.RunID, Payload: map[string]any{
				"entity_type": domain.EntityTypeDoc, "action": op.AuditAction, "revision": page.Revision,
				"operation_id": out.OperationID, "batch_id": out.BatchID, "index_pending": err != nil,
			}})
	}
	return out, err
}

func (s *AppService) indexDocPublication(ctx context.Context, project *domain.Project, files []fsrepo.ImportFile) error {
	records := make([]sqlite.EntityRecord, 0, len(files))
	for _, file := range files {
		rec, err := s.buildEntityRecordFromDisk(file.Path, project.Prefix)
		if err != nil {
			return err
		}
		if rec.Revision != file.Revision {
			return domain.NewConflictError(file.UID.String(), rec.Revision, "published document changed before indexing")
		}
		records = append(records, rec)
	}
	return s.db.UpsertEntitiesTx(ctx, records)
}
