package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

const (
	MaxStageDocs  = 100
	MaxStageBytes = 4 << 20
)

type DocBatchScope struct {
	ProjectID string `json:"project"`
	BatchID   string `json:"batch_id" jsonschema:"Caller-chosen key within the project. Reuse it for all chunks and retries."`
}

type StageDocInput struct {
	UID                      string  `json:"uid" jsonschema:"Canonical document UID in this project."`
	ExpectedRevision         string  `json:"expected_revision" jsonschema:"Current published revision from get_entity."`
	Body                     *string `json:"body" jsonschema:"Full proposed Markdown body. Use an empty string to propose clearing the page."`
	ExpectedProposalRevision string  `json:"expected_proposal_revision,omitempty" jsonschema:"Current proposal_revision from get_doc_batch. Required to change the body or base revision."`
}

type StageDocBatchRequest struct {
	DocBatchScope
	Caller Caller          `json:"-"`
	Docs   []StageDocInput `json:"docs" jsonschema:"One to 100 distinct documents per chunk. Maximum request size 4 MiB."`
	DryRun bool            `json:"dry_run,omitempty"`
}

type CancelDocBatchRequest struct {
	DocBatchScope
	Caller           Caller `json:"-"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Batch revision from get_doc_batch."`
	DryRun           bool   `json:"dry_run,omitempty"`
}

type DocBatchResult struct {
	DocBatchScope
	Status      string                   `json:"status"`
	OperationID string                   `json:"operation_id,omitempty"`
	Revision    string                   `json:"revision"`
	Docs        []fsrepo.DocProposalInfo `json:"docs"`
}

func docBatchResult(batch *fsrepo.DocBatch) *DocBatchResult {
	out := &DocBatchResult{
		DocBatchScope: DocBatchScope{ProjectID: batch.Project, BatchID: batch.BatchID},
		Status:        batch.Status, OperationID: batch.OperationID, Revision: batch.Revision, Docs: make([]fsrepo.DocProposalInfo, len(batch.Docs)),
	}
	for i, doc := range batch.Docs {
		out.Docs[i] = doc.DocProposalInfo
	}
	return out
}

func stageDocError(i int, uid, hint string, err error) error {
	de, ok := domain.AsDomainError(err)
	if !ok {
		return fmt.Errorf("docs[%d] %q: %s: %w", i, uid, hint, err)
	}
	if de.Details == nil {
		de.Details = map[string]any{}
	}
	de.Details["index"], de.Details["entity_uid"], de.Details["hint"] = i, uid, hint
	return de
}

func (req StageDocBatchRequest) validateChunk() ([]string, error) {
	if len(req.Docs) == 0 {
		return nil, domain.NewValidationError("docs", "empty", "supply at least one explicit document UID, expected_revision and body")
	}
	size := len(req.ProjectID) + len(req.BatchID) + len(req.Caller.Actor) + len(req.Caller.RunID)
	seen := make(map[string]bool)
	var uids []string
	for i, d := range req.Docs {
		size += len(d.UID) + len(d.ExpectedRevision) + len(d.ExpectedProposalRevision)
		if d.Body != nil {
			size += len(*d.Body)
		}
		var err *domain.DomainError
		switch {
		case i >= MaxStageDocs || size > MaxStageBytes:
			err = domain.NewValidationError("docs", "chunk_too_large", "split the batch into chunks of at most 100 documents and 4 MiB each")
		case seen[d.UID]:
			err = domain.NewValidationError("uid", "duplicate_uid", "include each UID only once per chunk")
		case d.Body == nil || !utf8.ValidString(*d.Body):
			err = domain.NewValidationError("body", "invalid_body", "supply a UTF-8 Markdown string, including an explicit empty string to clear the page")
		case strings.TrimSpace(d.ExpectedRevision) == "":
			err = domain.NewValidationError("expected_revision", "empty", "supply the published revision from get_entity")
		}
		if err != nil {
			return nil, stageDocError(i, d.UID, err.Message, err)
		}
		seen[d.UID] = true
		uids = append(uids, d.UID)
	}
	return uids, nil
}

// Callers hold the project lock through planning or applying the batch.
func (s *AppService) readStagedDocBatch(project, batchID string) (*fsrepo.DocBatch, error) {
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, err
	}
	batch, err := s.repo.ReadDocBatch(project, batchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == fsrepo.DocBatchPublished {
		return nil, publishedBatchError(batch)
	}
	if batch.Status != fsrepo.DocBatchStaged {
		return nil, domain.NewPreconditionFailedError("batch_canceled", map[string]any{"batch_id": batchID}, "use a new batch_id for new proposals")
	}
	return batch, nil
}

func publishedBatchError(batch *fsrepo.DocBatch) error {
	return domain.NewPreconditionFailedError("batch_published", map[string]any{"batch_id": batch.BatchID, "operation_id": batch.OperationID}, "use a new batch_id for new proposals")
}

func (s *AppService) StageDocBatch(ctx context.Context, req StageDocBatchRequest) (*DocBatchResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if _, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionStageDocBatch); err != nil {
		return nil, err
	}
	uids, err := req.validateChunk()
	if err != nil {
		return nil, err
	}
	batch, err := s.readStagedDocBatch(req.ProjectID, req.BatchID)
	if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
		batch = &fsrepo.DocBatch{Project: req.ProjectID, BatchID: req.BatchID, Status: fsrepo.DocBatchStaged}
	} else if err != nil {
		return nil, err
	} else if batch.Docs[0].SourceVersionID != "" {
		return nil, domain.NewPreconditionFailedError("restore_batch", map[string]any{"batch_id": req.BatchID}, "choose a new batch_id to change the proposals")
	}
	unlockDocs := s.locks.LockEntities(uids...)
	defer unlockDocs()
	positions := make(map[string]int, len(batch.Docs))
	for i, doc := range batch.Docs {
		positions[doc.UID] = i
	}
	for i, item := range req.Docs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		uid, err := domain.ParseEntityUID(item.UID)
		if err != nil || uid.Type != domain.EntityTypeDoc || uid.Project != req.ProjectID {
			invalid := domain.NewValidationError("uid", "invalid_doc_uid", "supply a canonical document UID in the specified project")
			return nil, stageDocError(i, item.UID, invalid.Message, invalid)
		}
		live, _, err := s.readDocForWrite(uid)
		if err != nil {
			return nil, stageDocError(i, item.UID, "choose an existing document in this project", err)
		}
		if err := domain.ValidateDocEdit(req.Caller.Role, live.Status, domain.ActionStageDocBatch, item.UID); err != nil {
			return nil, stageDocError(i, item.UID, "choose a draft or active document", err)
		}
		if err := checkRevision(item.UID, item.ExpectedRevision, live.Revision); err != nil {
			return nil, stageDocError(i, item.UID, "read get_entity and reconcile the proposed body with the current revision", err)
		}

		at, exists := positions[item.UID]
		var current fsrepo.DocProposal
		if exists {
			current = batch.Docs[at]
		}
		next := fsrepo.NewDocProposal(item.UID, item.ExpectedRevision, *item.Body, item.ExpectedProposalRevision)
		// An exact retry of a correction still carries its predecessor revision.
		if exists && next == current {
			continue
		}
		if item.ExpectedProposalRevision != current.ProposalRevision {
			err := domain.NewError(domain.ErrCodeConflict, "proposal revision changed", map[string]any{
				"reason": "proposal_revision_mismatch", "current_proposal_revision": current.ProposalRevision,
			})
			return nil, stageDocError(i, item.UID, "check get_doc_batch and supply the current expected_proposal_revision to make a correction", err)
		}
		if !exists {
			batch.Docs = append(batch.Docs, next)
		} else if next.Body != current.Body || next.ExpectedRevision != current.ExpectedRevision {
			batch.Docs[at] = next
		}
	}
	slices.SortFunc(batch.Docs, func(a, b fsrepo.DocProposal) int { return strings.Compare(a.UID, b.UID) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.repo.SaveDocBatch(batch, req.DryRun); err != nil {
		return nil, err
	}
	return docBatchResult(batch), nil
}

func (s *AppService) GetDocBatch(ctx context.Context, role domain.Role, req DocBatchScope) (*DocBatchResult, error) {
	if err := domain.CheckRolePermission(role, domain.ActionGetDocBatch); err != nil {
		return nil, err
	}
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	batch, err := s.repo.ReadDocBatch(req.ProjectID, req.BatchID)
	if err != nil {
		return nil, err
	}
	return docBatchResult(batch), nil
}

func (s *AppService) CancelDocBatch(ctx context.Context, req CancelDocBatchRequest) (*DocBatchResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if _, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionCancelDocBatch); err != nil {
		return nil, err
	}
	batch, err := s.repo.ReadDocBatch(req.ProjectID, req.BatchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == fsrepo.DocBatchCanceled && req.ExpectedRevision == batch.CanceledRevision {
		return docBatchResult(batch), nil
	}
	if batch.Status == fsrepo.DocBatchPublished {
		return nil, publishedBatchError(batch)
	}
	if err := checkRevision(req.BatchID, req.ExpectedRevision, batch.Revision); err != nil {
		return nil, err
	}
	if batch.Status == fsrepo.DocBatchCanceled {
		return docBatchResult(batch), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	batch.CanceledRevision, batch.Status, batch.Docs = batch.Revision, fsrepo.DocBatchCanceled, []fsrepo.DocProposal{}
	if err := s.repo.SaveDocBatch(batch, req.DryRun); err != nil {
		return nil, err
	}
	return docBatchResult(batch), nil
}
