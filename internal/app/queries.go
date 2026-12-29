package app

import (
	"context"
	"fmt"
	"strings"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// Search performs a full-text FTS5 search with optional project, type, status, and tag filters.
func (s *AppService) Search(ctx context.Context, opts sqlite.SearchOptions) ([]sqlite.SearchResult, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	if opts.Project != "" {
		if err := domain.ValidateProjectSlug(opts.Project); err != nil {
			return nil, err
		}
	}
	if opts.Type != "" && !opts.Type.IsValid() {
		return nil, domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unknown entity type %q", opts.Type))
	}
	return s.db.SearchFTS(ctx, opts)
}

// ListEntities returns filtered entity metadata summaries (without body_md).
func (s *AppService) ListEntities(ctx context.Context, opts sqlite.ListEntitiesOptions) ([]sqlite.EntitySummary, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	if opts.Project != "" {
		if err := domain.ValidateProjectSlug(opts.Project); err != nil {
			return nil, err
		}
	}
	if opts.Type != "" && !opts.Type.IsValid() {
		return nil, domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unknown entity type %q", opts.Type))
	}
	return s.db.ListEntities(ctx, opts)
}

// GetEntity loads the full entity record by canonical UID, including tags, links, and attached artifacts.
func (s *AppService) GetEntity(ctx context.Context, uid string) (*sqlite.EntityDetail, error) {
	return s.GetEntityAt(ctx, "", "", uid)
}

// GetEntityAt accepts a historical path with a project or a canonical address.
// An optional source supplies the external namespace for scoped aliases.
func (s *AppService) GetEntityAt(ctx context.Context, project, source, raw string) (*sqlite.EntityDetail, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	uid, parseErr := domain.ParseEntityUID(raw)
	if strings.HasPrefix(raw, "scrolls://") {
		addr, err := markdown.ParseScrollsURI(raw)
		if err != nil {
			return nil, err
		}
		if addr.ViewID != "" {
			return s.viewEntity(ctx, addr.Project, addr.ViewID)
		}
		uid, parseErr = domain.NewEntityUID(addr.Project, addr.Type, addr.LocalID)
	}
	if parseErr == nil {
		detail, err := s.canonicalEntity(ctx, uid)
		if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeNotFound {
			return detail, err
		}
		if project == "" {
			project = uid.Project
		}
	} else if project == "" {
		return nil, parseErr
	}
	result, err := s.resolveLinks(ctx, ResolveLinksRequest{ProjectID: project, SourceUID: source, Links: []sqlite.LinkAddress{{Raw: raw, Kind: markdown.LinkPath}}})
	if err != nil {
		return nil, err
	}
	link := result.Results[0]
	if link.Reason == "ambiguous_target" || link.Reason == "alias_conflict" {
		return nil, domain.NewError(domain.ErrCodeConflict, "ambiguous address", map[string]any{"reason": link.Reason, "candidates": link.Candidates})
	}
	if link.Reason != "" {
		return nil, domain.NewNotFoundError(raw, link.Reason)
	}
	if link.TargetType == "workspace" {
		return nil, domain.NewNotFoundError(raw, "workspace paths are not Scrolls entities")
	}
	if link.TargetType == "view" {
		addr, err := markdown.ParseScrollsURI(link.CanonicalURI)
		if err != nil {
			return nil, err
		}
		return s.viewEntity(ctx, addr.Project, addr.ViewID)
	}
	target, err := domain.ParseEntityUID(link.TargetUID)
	if err != nil {
		return nil, err
	}
	return s.canonicalEntity(ctx, target)
}

func (s *AppService) canonicalEntity(ctx context.Context, uid domain.EntityUID) (*sqlite.EntityDetail, error) {
	if uid.Type == domain.EntityTypeArtifact {
		return s.db.ArtifactEntity(ctx, uid)
	}
	return s.db.GetEntity(ctx, uid.String())
}

func (s *AppService) viewEntity(ctx context.Context, project, id string) (*sqlite.EntityDetail, error) {
	view, err := s.db.GetView(ctx, project, id)
	if err != nil {
		return nil, err
	}
	return &sqlite.EntityDetail{Type: "view", ProjectID: project, LocalID: id, CanonicalURI: view.URI, Revision: view.Revision, View: view}, nil
}

// ListEpics includes every status and computes progress in one query.
func (s *AppService) ListEpics(ctx context.Context, projectID string) ([]sqlite.EpicSummary, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return nil, err
	}
	return s.db.ListEpics(ctx, projectID)
}

type GetEpicContextRequest = sqlite.EpicContextOptions

// GetEpicContext returns a snapshot of progress and independently paged lists.
func (s *AppService) GetEpicContext(ctx context.Context, req GetEpicContextRequest) (*sqlite.EpicContext, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	if req.Limit < 0 {
		return nil, domain.NewValidationError("limit", "negative", "limit must be non-negative")
	}
	return s.db.GetEpicContext(ctx, req)
}

// GetProjectContext returns the aggregated overview of a project: project details, active ADRs,
// open tickets, non-deprecated docs, and ticket status counters.
func (s *AppService) GetProjectContext(ctx context.Context, projectID string) (*sqlite.ProjectContext, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return nil, err
	}
	return s.db.GetProjectContext(ctx, projectID)
}

// ListProjectsWithStats returns all indexed projects along with ticket, ADR, doc, and artifact counters.
func (s *AppService) ListProjectsWithStats(ctx context.Context) ([]sqlite.ProjectStats, error) {
	return s.db.ListProjectsWithStats(ctx)
}

// ListAuditEvents returns audit log events matching the supplied filters.
func (s *AppService) ListAuditEvents(ctx context.Context, opts sqlite.ListAuditOptions) ([]domain.AuditEvent, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	return s.db.ListAuditEvents(ctx, opts)
}

// GetHealthStats returns index entity/artifact/audit counters and current validation errors.
func (s *AppService) GetHealthStats(ctx context.Context) (*sqlite.HealthStats, error) {
	return s.db.GetHealthStats(ctx)
}

// ValidateProjectRequest configures an on-demand MCP integrity check for a project or the entire workspace.
type ValidateProjectRequest struct {
	ProjectID              string `json:"project_id,omitempty"`
	Rescan                 bool   `json:"rescan,omitempty"`
	CheckLinks             *bool  `json:"check_links,omitempty"`
	CheckArtifactLinks     *bool  `json:"check_artifact_links,omitempty"`
	CheckCrossProjectLinks *bool  `json:"check_cross_project_links,omitempty"`
	Limit                  int    `json:"limit,omitempty"`
	Cursor                 string `json:"cursor,omitempty"`
}

// ProjectValidationReport summarizes entity/artifact/audit counts and integrity issues.
type ProjectValidationReport struct {
	DiagnosticPage
	SkippedChecks    []string `json:"skipped_checks"`
	Valid            bool     `json:"valid"`
	Project          string   `json:"project,omitempty"`
	RescannedDisk    bool     `json:"rescanned_disk"`
	DirtyQueueCount  int      `json:"dirty_queue_count"`
	TotalEntities    int      `json:"total_entities"`
	TotalArtifacts   int      `json:"total_artifacts"`
	TotalAuditEvents int      `json:"total_audit_events"`
}

// ValidateProject verifies integrity across entities, YAML frontmatter, depends_on DAG cycles,
// entity_links targets, ADR supersedes symmetry, duplicate external IDs, artifact blobs, and audit JSONL.
// When req.Rescan is true, validation runs against a fresh read-only in-memory disk scan without mutating _index/index.db.
func (s *AppService) ValidateProject(ctx context.Context, req ValidateProjectRequest) (*ProjectValidationReport, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	page, err := newDiagnostics(req.Limit, req.Cursor)
	if err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID != "" {
		if err := domain.ValidateProjectSlug(projectID); err != nil {
			return nil, err
		}
		projUID, err := domain.NewEntityUID(projectID, domain.EntityTypeProject, projectID)
		if err != nil {
			return nil, err
		}
		rel, err := fsrepo.EntityRelPath(projUID)
		if err != nil {
			return nil, err
		}
		exists, err := s.repo.Exists(rel)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, domain.NewNotFoundError(projUID.String(), fmt.Sprintf("project %q not found", projectID))
		}
	}

	var rawReport *sqlite.ValidationReport
	if req.Rescan {
		memDB, openErr := sqlite.Open(ctx, ":memory:")
		if openErr != nil {
			return nil, fmt.Errorf("open in-memory validation sqlite db: %w", openErr)
		}
		defer func() { _ = memDB.Close() }()

		memIdx, idxErr := sqlite.NewIndexer(memDB, s.repo.DataDir(), sqlite.WithLogger(s.logger))
		if idxErr != nil {
			return nil, fmt.Errorf("init in-memory validation indexer: %w", idxErr)
		}
		if _, syncErr := memIdx.FullReindex(ctx); syncErr != nil {
			return nil, fmt.Errorf("rescan data directory for validation: %w", syncErr)
		}
		rawReport, err = memIdx.ValidateProject(ctx, projectID)
	} else {
		rawReport, err = s.indexer.ValidateProject(ctx, projectID)
	}
	if err != nil {
		return nil, err
	}

	skipped := []string{}
	for _, flag := range []struct {
		name    string
		enabled *bool
	}{
		{"check_links", req.CheckLinks},
		{"check_artifact_links", req.CheckArtifactLinks},
		{"check_cross_project_links", req.CheckCrossProjectLinks},
	} {
		if disabled(flag.enabled) {
			skipped = append(skipped, flag.name)
		}
	}
	for _, issue := range rawReport.Issues {
		if req.include(issue) {
			page.add(issue)
		}
	}
	result, err := page.result()
	if err != nil {
		return nil, err
	}
	return &ProjectValidationReport{
		DiagnosticPage:   *result,
		SkippedChecks:    skipped,
		Valid:            page.Errors == 0,
		Project:          projectID,
		RescannedDisk:    req.Rescan,
		DirtyQueueCount:  s.indexer.DirtyCount(),
		TotalEntities:    rawReport.TotalEntities,
		TotalArtifacts:   rawReport.TotalArtifacts,
		TotalAuditEvents: rawReport.TotalAuditEvents,
	}, nil
}

// GetArtifactByID fetches a single artifact's metadata by its artifact_id.
func (s *AppService) GetArtifactByID(ctx context.Context, artifactID string) (*domain.ArtifactMeta, error) {
	if err := domain.ValidateArtifactID(artifactID); err != nil {
		return nil, err
	}
	return s.db.GetArtifactByID(ctx, artifactID)
}

// ResolveArtifactBlobPath resolves a stored relative blob_path to a safe absolute path inside _artifacts/.
func (s *AppService) ResolveArtifactBlobPath(blobPath string) (string, error) {
	return s.vault.ResolveBlobPath(blobPath)
}

// FullReindex triggers a full rebuild of the SQLite index from disk, refreshes SEQ counters,
// records an audit event, and broadcasts a reindex.completed SSE event.
func (s *AppService) FullReindex(ctx context.Context, caller Caller) (sqlite.SyncResult, error) {
	if caller.Role != domain.RoleHarness && caller.Role != domain.RoleSystem {
		return sqlite.SyncResult{}, domain.NewForbiddenError(caller.Role, "reindex", "only harness or system may trigger full reindex")
	}

	res, err := s.indexer.FullReindex(ctx)
	if err != nil {
		return sqlite.SyncResult{}, err
	}
	if err := s.repo.InitCounters(); err != nil {
		return res, err
	}

	actor := caller.Actor
	if actor == "" {
		actor = "system"
	}
	runID := caller.RunID
	if runID == "" {
		runID = "reindex"
	}

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: s.now(),
		Actor:     actor,
		Role:      caller.Role,
		RunID:     runID,
		Action:    "index.reindex",
		EntityUID: "system:index:all",
		Details: map[string]any{
			"indexed":               res.Indexed,
			"artifacts_indexed":     res.ArtifactsIndexed,
			"audit_events_replayed": res.AuditEventsReplayed,
			"validation_errors":     res.ValidationErrors,
		},
	})
	s.publishEvent(audit.Event{
		Type:  audit.EventReindexCompleted,
		Actor: actor,
		RunID: runID,
		Payload: map[string]any{
			"indexed":               res.Indexed,
			"artifacts_indexed":     res.ArtifactsIndexed,
			"audit_events_replayed": res.AuditEventsReplayed,
			"validation_errors":     res.ValidationErrors,
		},
	})

	return res, nil
}
