package app

import (
	"context"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

type StageDocRestoreRequest struct {
	DocBatchScope
	Caller            Caller `json:"-"`
	UID               string `json:"uid,omitempty" jsonschema:"Canonical document UID for a single-page restore."`
	VersionID         string `json:"version_id,omitempty" jsonschema:"Version of this UID whose Markdown body to restore."`
	ExpectedRevision  string `json:"expected_revision,omitempty" jsonschema:"Current published revision explicitly reviewed for this UID."`
	SourceOperationID string `json:"source_operation_id,omitempty" jsonschema:"Undo all pages changed by this publication. Omit uid, version_id and expected_revision."`
	DryRun            bool   `json:"dry_run,omitempty" jsonschema:"Preview without saving proposals."`
}

func (s *AppService) restoreTargets(req StageDocRestoreRequest) ([]DocVersionPair, error) {
	if req.SourceOperationID == "" {
		if req.UID == "" || strings.TrimSpace(req.VersionID) == "" || strings.TrimSpace(req.ExpectedRevision) == "" {
			return nil, domain.NewValidationError("version_id", "missing_source", "supply uid, version_id and expected_revision or source_operation_id")
		}
		return []DocVersionPair{{UID: req.UID, PreviousVersionID: req.VersionID, Revision: req.ExpectedRevision}}, nil
	}
	if req.UID != "" || req.VersionID != "" || req.ExpectedRevision != "" {
		return nil, domain.NewValidationError("source_operation_id", "mixed_sources", "a publication supplies all UIDs, versions and base revisions")
	}
	saved, err := s.lookupDocPublication(req.ProjectID, req.SourceOperationID)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		return nil, domain.NewNotFoundError(req.SourceOperationID, "no committed document publication for this operation")
	}
	if len(saved.Docs) == 0 {
		return nil, domain.NewPreconditionFailedError("no_changes", map[string]any{"operation_id": req.SourceOperationID}, "the publication changed no documents")
	}
	return saved.Docs, nil
}

// Read the snapshot through the manifest. A staged copy cannot replace
// a missing or damaged source when the batch is reviewed or published.
func (s *AppService) restoreBody(uid domain.EntityUID, versionID string) (string, error) {
	_, raw, err := s.repo.ReadDocVersion(uid, versionID)
	if err != nil {
		return "", err
	}
	_, body, err := markdown.SplitFrontmatter(raw)
	return body, err
}

func (s *AppService) StageDocRestore(ctx context.Context, req StageDocRestoreRequest) (*DocBatchPlan, error) {
	unlock := s.locks.LockAll()
	defer unlock()
	if _, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionStageDocRestore); err != nil {
		return nil, err
	}
	saved, err := s.readStagedDocBatch(req.ProjectID, req.BatchID)
	if code, _ := domain.ErrorCodeOf(err); err != nil && code != domain.ErrCodeNotFound {
		return nil, err
	}
	targets, err := s.restoreTargets(req)
	if err != nil {
		return nil, err
	}
	batch := fsrepo.DocBatch{Project: req.ProjectID, BatchID: req.BatchID, Status: fsrepo.DocBatchStaged}
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		uid, err := domain.ParseEntityUID(target.UID)
		if err != nil || uid.Project != req.ProjectID || uid.Type != domain.EntityTypeDoc {
			return nil, domain.NewValidationError("uid", "invalid_doc_uid", "supply a canonical document UID in this project")
		}
		body, err := s.restoreBody(uid, target.PreviousVersionID)
		if err != nil {
			return nil, err
		}
		// An undo must keep the exact base from the receipt, even if a
		// subsequent edit brought the page back to the same revision.
		if req.SourceOperationID == "" {
			versions, err := s.repo.ListDocVersions(uid)
			if err != nil {
				return nil, err
			}
			target.VersionID = versions[len(versions)-1].VersionID
		}
		source := fsrepo.DocRestoreSource{SourceVersionID: target.PreviousVersionID, SourceOperationID: req.SourceOperationID}
		batch.Docs = append(batch.Docs, fsrepo.NewDocRestoreProposal(target.UID, target.Revision, body, target.VersionID, source))
	}
	if saved != nil && !slices.Equal(saved.Docs, batch.Docs) {
		return nil, domain.NewConflictError(req.BatchID, saved.Revision, "use a new batch_id for a different restore or base revision")
	}
	preview := batch
	if err := s.repo.SaveDocBatch(&preview, true); err != nil {
		return nil, err
	}
	plan, err := s.buildDocBatchPlan(ctx, req.Caller.Role, &preview, nil)
	if err != nil {
		return nil, err
	}
	for _, page := range plan.Docs {
		if page.Conflict != "" {
			de := domain.NewConflictError(page.UID, page.CurrentRevision, "cannot restore against the requested version")
			de.Details["reason"] = page.Conflict
			return nil, de
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if saved == nil && !req.DryRun {
		if err := s.repo.SaveDocBatch(&batch, false); err != nil {
			return nil, err
		}
	}
	return plan, nil
}
