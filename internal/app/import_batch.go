package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/sqlite"
)

// ImportADRItem describes a single ADR to create or deduplicate within an ImportBatch operation.
type ImportADRItem struct {
	Ref                        string           `json:"ref,omitempty"`
	ExternalSource             *string          `json:"external_source,omitempty"`
	ExternalID                 *string          `json:"external_id,omitempty"`
	SourcePath                 *string          `json:"source_path,omitempty"`
	Aliases                    []string         `json:"aliases,omitempty"`
	Title                      string           `json:"title"`
	Status                     domain.ADRStatus `json:"status,omitempty"`
	ExpectedSupersedesRevision string           `json:"expected_supersedes_revision,omitempty"`
	Supersedes                 string           `json:"supersedes,omitempty"`
	Body                       string           `json:"body,omitempty"`
	CreatedAt                  *time.Time       `json:"created_at,omitempty"`
	UpdatedAt                  *time.Time       `json:"updated_at,omitempty"`
}

// ImportDocItem describes a single documentation page to create or deduplicate within an ImportBatch operation.
type ImportDocItem struct {
	Ref            string           `json:"ref,omitempty"`
	DocID          string           `json:"doc_id"`
	ExternalSource *string          `json:"external_source,omitempty"`
	ExternalID     *string          `json:"external_id,omitempty"`
	SourcePath     *string          `json:"source_path,omitempty"`
	Aliases        []string         `json:"aliases,omitempty"`
	Title          string           `json:"title"`
	Status         domain.DocStatus `json:"status,omitempty"`
	Tags           []string         `json:"tags,omitempty"`
	RelatedADRRefs []string         `json:"related_adr_refs,omitempty"`
	RelatedADRs    []string         `json:"related_adrs,omitempty"`
	Body           string           `json:"body,omitempty"`
	CreatedAt      *time.Time       `json:"created_at,omitempty"`
	UpdatedAt      *time.Time       `json:"updated_at,omitempty"`
}

// ImportTicketItem describes a single ticket to create or deduplicate within an ImportBatch operation.
type ImportTicketItem struct {
	Ref              string                `json:"ref,omitempty"`
	ExternalSource   *string               `json:"external_source,omitempty"`
	ExternalID       *string               `json:"external_id,omitempty"`
	SourcePath       *string               `json:"source_path,omitempty"`
	Aliases          []string              `json:"aliases,omitempty"`
	Title            string                `json:"title"`
	Status           domain.TicketStatus   `json:"status,omitempty"`
	Priority         domain.TicketPriority `json:"priority,omitempty"`
	Assignee         *string               `json:"assignee,omitempty"`
	RequiresEvidence bool                  `json:"requires_evidence,omitempty"`
	Labels           []string              `json:"labels,omitempty"`
	EpicRef          string                `json:"epic_ref,omitempty"`
	EpicID           *string               `json:"epic_id,omitempty"`
	DependsOn        []string              `json:"depends_on,omitempty"`
	RelatedADRRefs   []string              `json:"related_adr_refs,omitempty"`
	RelatedADRs      []string              `json:"related_adrs,omitempty"`
	Body             string                `json:"body,omitempty"`
	Worklog          []WorklogEntryInput   `json:"worklog,omitempty"`
	CreatedAt        *time.Time            `json:"created_at,omitempty"`
	UpdatedAt        *time.Time            `json:"updated_at,omitempty"`
}

type ImportEpicItem struct {
	Ref            string            `json:"ref,omitempty"`
	ExternalSource *string           `json:"external_source,omitempty"`
	ExternalID     *string           `json:"external_id,omitempty"`
	SourcePath     *string           `json:"source_path,omitempty"`
	Aliases        []string          `json:"aliases,omitempty"`
	Title          string            `json:"title"`
	Status         domain.EpicStatus `json:"status,omitempty"`
	DependsOn      []string          `json:"depends_on,omitempty"`
	RelatedDocRefs []string          `json:"related_doc_refs,omitempty"`
	RelatedADRRefs []string          `json:"related_adr_refs,omitempty"`
	Body           string            `json:"body,omitempty"`
	CreatedAt      *time.Time        `json:"created_at,omitempty"`
	UpdatedAt      *time.Time        `json:"updated_at,omitempty"`
}

// ImportBinding adds addresses to an existing UID without replacing its content.
type ImportBinding struct {
	UID              string   `json:"uid"`
	ExpectedRevision string   `json:"expected_revision"`
	Ref              string   `json:"ref,omitempty"`
	SourcePath       *string  `json:"source_path,omitempty"`
	Aliases          []string `json:"aliases,omitempty"`
}

// ImportBatchRequest defines a multi-entity migration batch for a single project (harness only).
// Cross-references in Supersedes, RelatedADRs, and DependsOn may refer to canonical IDs/UIDs
// or to another batch item's Ref or ExternalID.
type ImportBatchRequest struct {
	Caller                  Caller                 `json:"caller"`
	ProjectID               string                 `json:"project_id"`
	DryRun                  bool                   `json:"dry_run,omitempty"`
	Maintenance             bool                   `json:"maintenance,omitempty"`
	MaintenanceReason       string                 `json:"maintenance_reason,omitempty"`
	ExpectedProjectRevision string                 `json:"expected_project_revision,omitempty"`
	ExpectedAliasesRevision string                 `json:"expected_aliases_revision,omitempty"`
	PlanID                  string                 `json:"plan_id,omitempty"`
	LookupRun               bool                   `json:"lookup_run,omitempty"`
	KeepExisting            bool                   `json:"keep_existing,omitempty"`
	Bindings                []ImportBinding        `json:"bindings,omitempty"`
	Assignments             []TicketEpicAssignment `json:"assignments,omitempty"`
	Epics                   []ImportEpicItem       `json:"epics,omitempty"`
	ADRs                    []ImportADRItem        `json:"adrs,omitempty"`
	Docs                    []ImportDocItem        `json:"docs,omitempty"`
	Tickets                 []ImportTicketItem     `json:"tickets,omitempty"`
}

// ImportIDMapping records how a batch item resolved to its canonical Scrolls entity ID and UID.
type ImportIDMapping struct {
	Type            domain.EntityType `json:"type"`
	Ref             string            `json:"ref,omitempty"`
	ExternalSource  string            `json:"external_source,omitempty"`
	ExternalID      string            `json:"external_id,omitempty"`
	LocalID         string            `json:"local_id"`
	UID             string            `json:"uid"`
	Revision        string            `json:"revision"`
	StatusDefaulted bool              `json:"status_defaulted,omitempty"`
	AlreadyExisted  bool              `json:"already_existed"`
}

type ImportConflict struct {
	UID    string   `json:"uid"`
	Reason string   `json:"reason"`
	Fields []string `json:"fields"`
}

type ImportCandidate struct {
	UID  string `json:"uid"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// ImportBatchResult summarizes the created and deduplicated entities and returns a lookup table
// mapping batch refs and external IDs to canonical local IDs.
type ImportBatchResult struct {
	Project                 string                    `json:"project"`
	DryRun                  bool                      `json:"dry_run,omitempty"`
	RunID                   string                    `json:"run_id"`
	PlanID                  string                    `json:"plan_id,omitempty"`
	AliasesRevision         string                    `json:"aliases_revision"`
	PreviousAliasesRevision string                    `json:"previous_aliases_revision"`
	Conflicts               []ImportConflict          `json:"conflicts"`
	LinkSummary             sqlite.ImportLinkSummary  `json:"link_summary"`
	ExpectedFileTargets     []sqlite.ImportFileTarget `json:"expected_file_targets"`
	Candidates              []ImportCandidate         `json:"candidates,omitempty"`
	Epics                   []*domain.Epic            `json:"epics"`
	CreatedCount            int                       `json:"created_count"`
	ExistingCount           int                       `json:"existing_count"`
	ADRs                    []*domain.ADR             `json:"adrs"`
	Docs                    []*domain.Doc             `json:"docs"`
	Tickets                 []*domain.Ticket          `json:"tickets"`
	Mappings                []ImportIDMapping         `json:"mappings"`
	IDMap                   map[string]string         `json:"id_map"`
}

// ImportBatch rebuilds the plan from canonical files on every invocation.
// Only the final callback can change the repository.
func (s *AppService) ImportBatch(ctx context.Context, req ImportBatchRequest) (*ImportBatchResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionImportBatch); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	project, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if project.ID != req.ProjectID {
		return nil, domain.NewValidationError("project", "id_path_mismatch", "project does not match its path")
	}
	count := len(req.ADRs) + len(req.Docs) + len(req.Epics) + len(req.Tickets) + len(req.Bindings) + len(req.Assignments)
	if req.LookupRun {
		if count != 0 || req.DryRun {
			return nil, domain.NewValidationError("lookup_run", "invalid_request", "run lookup cannot include import items or dry_run")
		}
		return s.lookupImport(req)
	}
	if err := s.indexer.CheckDocIndex(); err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, domain.NewValidationError("batch", "empty", "provide import items, assignments or bindings")
	}
	opts := domain.ProjectMaintenanceOptions{Maintenance: req.Maintenance, Reason: req.MaintenanceReason, ExpectedProjectRevision: req.ExpectedProjectRevision}
	if err := domain.CheckProjectMaintenanceAllowed(*project, req.Caller.Role, domain.ActionImportBatch, opts); err != nil {
		return nil, err
	}
	if req.Maintenance && !req.DryRun && strings.TrimSpace(req.PlanID) == "" {
		return nil, domain.NewPreconditionFailedError("plan_required", nil, "run dry_run and supply the returned plan_id for maintenance")
	}
	reg, original, err := s.repo.ReadAliases(project.ID)
	if err != nil {
		return nil, err
	}
	res := &ImportBatchResult{
		Project: project.ID, RunID: req.Caller.RunID, DryRun: req.DryRun,
		AliasesRevision: reg.Revision, PreviousAliasesRevision: reg.Revision,
		Conflicts: []ImportConflict{}, IDMap: make(map[string]string),
		ADRs: []*domain.ADR{}, Docs: []*domain.Doc{}, Tickets: []*domain.Ticket{}, Epics: []*domain.Epic{},
	}
	p := newImportPlan(s, req, project, res, reg)
	if err := p.load(ctx); err != nil {
		return nil, err
	}
	if !req.DryRun {
		input, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		p.requestHash = markdown.ComputeRevision(input)
		if replay, err := p.replay(ctx); err != nil || replay {
			return res, err
		}
	}
	if err := p.prepare(original); err != nil {
		return nil, err
	}
	if len(res.Conflicts) > 0 && !req.KeepExisting && !req.DryRun {
		return res, domain.NewError(domain.ErrCodeConflict, "external keys match different data", map[string]any{"reason": "external_mismatch", "conflicts": res.Conflicts})
	}
	if req.DryRun {
		if err := p.candidates(ctx); err != nil {
			return nil, err
		}
	}
	// Updates to descriptions and Worklog can take only the entity lock.
	// Recheck the full read set after acquiring those locks.
	unlockEntities := s.locks.LockEntities(p.lockUIDs...)
	defer unlockEntities()
	saved := false
	err = s.indexer.ApplyImport(ctx, project.ID, p.records, reg, p.registryChanged, func(links sqlite.ImportLinkSummary, files []sqlite.ImportFileTarget) (bool, error) {
		res.LinkSummary, res.ExpectedFileTargets = links, files
		id, err := p.planID()
		if err != nil {
			return false, err
		}
		if req.DryRun {
			res.PlanID = id
			return false, nil
		}
		if req.PlanID != "" && !hmac.Equal([]byte(req.PlanID), []byte(id)) {
			return false, domain.NewError(domain.ErrCodeConflict, "import plan changed", map[string]any{"reason": "stale_plan"})
		}
		res.PlanID = id
		if len(p.changes) == 0 {
			return false, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		op := newDocOperation(req.Caller, p.now, domain.ActionImportBatch, "import_batch", project.UID().String())
		if err := s.repo.WriteImport(p.changes, p.revisions, op, func() error {
			err := p.recordReceipt(ctx, op)
			saved = err == nil
			return err
		}); err != nil {
			s.markPendingDocWrite(project.ID)
			return false, err
		}
		return true, nil
	})
	if !saved {
		return res, err
	}
	p.audit(context.WithoutCancel(ctx))
	if err != nil {
		for _, change := range p.changes {
			s.indexer.MarkDirty(change.Path)
		}
		de := domain.NewIndexDirtyError(p.changes[len(p.changes)-1].Revision, "import saved to disk but indexing failed")
		de.Details["run_id"], de.Details["mappings"] = req.Caller.RunID, res.Mappings
		s.logger.Warn("import indexing failed", "run_id", req.Caller.RunID, "error", err)
		return res, de
	}
	return res, nil
}

// Bind the preview to this service, caller, exact request, ID allocation and
// read revisions. Generated timestamps are intentionally absent from the key.
func (p *importPlan) planID() (string, error) {
	req := p.req
	req.DryRun, req.PlanID = false, ""
	mac := hmac.New(sha256.New, p.svc.importKey[:])
	enc := json.NewEncoder(mac)
	for _, value := range []any{req, p.revisions, p.result.LinkSummary} {
		if err := enc.Encode(value); err != nil {
			return "", err
		}
	}
	for _, target := range p.result.ExpectedFileTargets {
		if err := enc.Encode([2]string{target.EntityUID, target.Path}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}
