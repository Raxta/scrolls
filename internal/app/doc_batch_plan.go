package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type DocBatchDecision struct {
	UID              string `json:"uid"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Published revision reviewed for this UID."`
	BodySHA256       string `json:"body_sha256" jsonschema:"Proposed body hash from the preview."`
	Reason           string `json:"reason" jsonschema:"Explain why removing this content is acceptable."`
}

type PreviewDocBatchRequest struct {
	DocBatchScope
	Decisions []DocBatchDecision `json:"decisions,omitempty" jsonschema:"Explicit approvals for removing nonempty sections or clearing pages. Supply one decision per affected UID."`
}

type DiffDocBatchRequest struct {
	DocBatchScope
	UID           string `json:"uid"`
	BatchRevision string `json:"batch_revision" jsonschema:"Copy batch_revision from preview_doc_batch."`
	Limit         int    `json:"limit,omitempty" jsonschema:"Diff lines including context. Default 100, maximum 1000."`
	Offset        int    `json:"offset,omitempty" jsonschema:"Diff lines to skip. Use next_offset for the next page."`
}

type DocBatchDiff struct {
	DocBatchScope
	BatchRevision string `json:"batch_revision"`
	fsrepo.DocProposalInfo
	DocDiff
}

type DocBatchPlan struct {
	DocBatchScope
	BatchRevision   string         `json:"batch_revision"`
	ProjectRevision string         `json:"project_revision"`
	LinksChecksum   string         `json:"links_checksum"`
	Docs            []DocBatchPage `json:"docs"`
	Ready           bool           `json:"ready"`
	PlanID          string         `json:"plan_id"`
}

type DocBatchPage struct {
	fsrepo.DocProposalInfo
	State           string             `json:"state" jsonschema:"changed, unchanged or conflict."`
	CurrentRevision string             `json:"current_revision,omitempty"`
	Conflict        string             `json:"conflict,omitempty"`
	Added           int                `json:"added"`
	Removed         int                `json:"removed"`
	Empty           bool               `json:"empty"`
	Sections        []DocSectionChange `json:"sections,omitempty"`
	Links           []DocLinkChange    `json:"links,omitempty"`
	NeedsDecision   bool               `json:"needs_decision"`
	Decision        *DocBatchDecision  `json:"decision,omitempty"`
}

type DocSectionChange struct {
	Heading   string `json:"heading"`
	Line      int    `json:"line"`
	Change    string `json:"change" jsonschema:"removed, emptied or renamed."`
	RenamedTo string `json:"renamed_to,omitempty"`
}

type DocLinkChange struct {
	sqlite.DocBatchLink
	Change string `json:"change" jsonschema:"removed, new_issue, existing_issue or resolved_issue."`
}

func (s *AppService) DiffDocBatch(ctx context.Context, role domain.Role, req DiffDocBatchRequest) (*DocBatchDiff, error) {
	if err := domain.CheckRolePermission(role, domain.ActionDiffDocBatch); err != nil {
		return nil, err
	}
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	batch, err := s.readStagedDocBatch(req.ProjectID, req.BatchID)
	if err != nil {
		return nil, err
	}
	if req.BatchRevision != batch.Revision {
		return nil, domain.NewConflictError(req.BatchID, batch.Revision, "batch revision changed. Preview the batch again")
	}
	i := slices.IndexFunc(batch.Docs, func(p fsrepo.DocProposal) bool { return p.UID == req.UID })
	if i < 0 {
		return nil, domain.NewNotFoundError(req.UID, "document is not in the batch")
	}
	proposal := batch.Docs[i]
	uid, err := domain.ParseEntityUID(req.UID)
	if err != nil {
		return nil, err
	}
	live, _, err := s.readDocForWrite(uid)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(req.UID, proposal.ExpectedRevision, live.Revision); err != nil {
		return nil, err
	}
	next := *live
	next.Body = proposal.Body
	diff, err := CompareDocs(ctx, live, &next, req.Limit, req.Offset)
	if err != nil {
		return nil, err
	}
	return &DocBatchDiff{DocBatchScope: req.DocBatchScope, BatchRevision: batch.Revision, DocProposalInfo: proposal.DocProposalInfo, DocDiff: diff}, nil
}

func (s *AppService) PreviewDocBatch(ctx context.Context, role domain.Role, req PreviewDocBatchRequest) (*DocBatchPlan, error) {
	if err := domain.CheckRolePermission(role, domain.ActionPreviewDocBatch); err != nil {
		return nil, err
	}
	// An edit in another project can introduce an incoming fragment.
	unlock := s.locks.LockAll()
	defer unlock()
	batch, err := s.readStagedDocBatch(req.ProjectID, req.BatchID)
	if err != nil {
		return nil, err
	}
	return s.buildDocBatchPlan(ctx, role, batch, req.Decisions)
}

// Callers hold LockAll from reading or preparing proposals through publication.
// The plan only depends on the supplied batch, decisions and published files.
func (s *AppService) buildDocBatchPlan(ctx context.Context, role domain.Role, batch *fsrepo.DocBatch, decisions []DocBatchDecision) (*DocBatchPlan, error) {
	if err := domain.CheckRolePermission(role, domain.ActionPreviewDocBatch); err != nil {
		return nil, err
	}
	project, _, err := s.repo.ReadProject(batch.Project)
	if err != nil {
		return nil, err
	}
	if project.ID != batch.Project {
		return nil, domain.NewValidationError("project", "id_path_mismatch", "project does not match its path")
	}
	if err := domain.CheckProjectMutationAllowed(project.Status, role, domain.ActionPreviewDocBatch); err != nil {
		return nil, err
	}
	retired, err := s.repo.RetiredUIDs(batch.Project)
	if err != nil {
		return nil, err
	}
	plan := &DocBatchPlan{
		DocBatchScope:   DocBatchScope{ProjectID: batch.Project, BatchID: batch.BatchID},
		ProjectRevision: project.Revision, BatchRevision: batch.Revision, Ready: true,
		Docs: make([]DocBatchPage, len(batch.Docs)),
	}
	var records []sqlite.EntityRecord
	pages := make(map[string]*DocBatchPage, len(batch.Docs))
	for i, proposal := range batch.Docs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := &plan.Docs[i]
		page.DocProposalInfo = proposal.DocProposalInfo
		page.Empty = strings.TrimSpace(proposal.Body) == ""
		pages[page.UID] = page
		uid, err := domain.ParseEntityUID(page.UID)
		if err != nil || uid.Type != domain.EntityTypeDoc || uid.Project != batch.Project {
			return nil, domain.NewValidationError("uid", "invalid_doc_uid", "expected a document UID in this project")
		}
		live, _, err := s.readDocForWrite(uid)
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
			page.State, page.Conflict, plan.Ready = "conflict", "missing_document", false
			continue
		} else if err != nil {
			return nil, err
		}
		page.CurrentRevision = live.Revision
		// A file copied back from a backup does not revoke the redirect.
		if retired[page.UID] {
			page.State, page.Conflict, plan.Ready = "conflict", "retired_document", false
			continue
		}
		if err := domain.ValidateDocEdit(role, live.Status, domain.ActionPreviewDocBatch, page.UID); err != nil {
			page.State, page.Conflict, plan.Ready = "conflict", "immutable_document", false
			continue
		}
		if page.ExpectedRevision != live.Revision {
			page.State, page.Conflict, plan.Ready = "conflict", "revision_mismatch", false
			continue
		}
		if proposal.SourceVersionID != "" {
			versions, err := s.repo.ListDocVersions(uid)
			if err != nil {
				return nil, err
			}
			head := versions[len(versions)-1]
			if head.VersionID != proposal.ExpectedVersionID || head.Revision != live.Revision {
				page.State, page.Conflict, plan.Ready = "conflict", "version_mismatch", false
				continue
			}
			body, err := s.restoreBody(uid, proposal.SourceVersionID)
			if err != nil {
				return nil, err
			}
			if body != proposal.Body {
				return nil, domain.NewValidationError("source_version_id", "invalid_doc_batch", "the proposed body differs from the source version")
			}
		}
		if live.Body == proposal.Body {
			page.State = "unchanged"
			continue
		}
		page.State = "changed"
		next := *live
		next.Body = proposal.Body
		diff, err := CompareDocs(ctx, live, &next, 1, 0)
		if err != nil {
			return nil, err
		}
		page.Added, page.Removed = diff.Added, diff.Removed
		page.reviewSections(live.Body, next.Body)
		raw, err := markdown.FormatDoc(&next)
		if err != nil {
			return nil, err
		}
		path, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return nil, err
		}
		record, _, err := sqlite.BuildEntityRecord(path, raw, 0, project.Prefix)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	for _, decision := range decisions {
		page := pages[decision.UID]
		if page == nil || page.Decision != nil || strings.TrimSpace(decision.Reason) == "" {
			return nil, domain.NewValidationError("decisions", "invalid_decision", "supply one reason per reviewed UID in the batch")
		}
		if decision.ExpectedRevision != page.ExpectedRevision || decision.BodySHA256 != page.BodySHA256 {
			de := domain.NewConflictError(page.UID, page.CurrentRevision, "decision does not match the proposal. Review the new revision and body hash")
			de.Details["reason"] = "decision_mismatch"
			return nil, de
		}
		page.Decision, page.NeedsDecision = &decision, false
	}
	for _, page := range plan.Docs {
		if page.NeedsDecision {
			plan.Ready = false
		}
	}
	if err := s.reviewDocBatchLinks(ctx, plan, pages, records); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	plan.PlanID = markdown.ComputeRevision(raw)
	return plan, nil
}
