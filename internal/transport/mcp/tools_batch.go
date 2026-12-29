package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
)

type importEpicItemInput struct {
	Ref            string   `json:"ref,omitempty"`
	ExternalSource *string  `json:"external_source,omitempty"`
	ExternalID     *string  `json:"external_id,omitempty"`
	SourcePath     *string  `json:"source_path,omitempty" jsonschema:"Repository-relative path of the source file"`
	Aliases        []string `json:"aliases,omitempty" jsonschema:"Additional legacy addresses scoped to external_source"`
	Title          string   `json:"title"`
	Body           string   `json:"body,omitempty"`
	Status         string   `json:"status,omitempty" jsonschema:"Historical planned (default), active, done or canceled status"`
	DependsOn      []string `json:"depends_on,omitempty" jsonschema:"Epic refs, local IDs or same-project UIDs"`
	RelatedDocRefs []string `json:"related_doc_refs,omitempty" jsonschema:"Document refs, IDs or UIDs"`
	RelatedADRRefs []string `json:"related_adr_refs,omitempty" jsonschema:"ADR refs, IDs or UIDs"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type importADRItemInput struct {
	Ref                        string   `json:"ref,omitempty" jsonschema:"Optional batch-local alias (defaults to external_id) referenced by supersedes or related_adrs"`
	ExternalSource             *string  `json:"external_source,omitempty" jsonschema:"Optional external source identifier for idempotent deduplication"`
	ExternalID                 *string  `json:"external_id,omitempty" jsonschema:"Optional external ADR identifier"`
	SourcePath                 *string  `json:"source_path,omitempty" jsonschema:"Repository-relative path of the source file"`
	Aliases                    []string `json:"aliases,omitempty" jsonschema:"Additional legacy addresses scoped to external_source"`
	Title                      string   `json:"title" jsonschema:"ADR title"`
	Status                     string   `json:"status,omitempty" jsonschema:"Confirmed ADR status. Defaults to proposed. A superseded ADR requires its successor"`
	ExpectedSupersedesRevision string   `json:"expected_supersedes_revision,omitempty" jsonschema:"Required to supersede an existing accepted ADR"`
	Supersedes                 string   `json:"supersedes,omitempty" jsonschema:"Optional existing ADR ID or batch ADR ref/external_id superseded by this ADR"`
	Body                       string   `json:"body,omitempty" jsonschema:"Markdown body of the ADR"`
	CreatedAt                  string   `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp"`
	UpdatedAt                  string   `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp"`
}

type importDocItemInput struct {
	Ref            string   `json:"ref,omitempty" jsonschema:"Optional batch-local alias"`
	DocID          string   `json:"doc_id" jsonschema:"Document local ID starting with docs/ (e.g. docs/architecture)"`
	ExternalSource *string  `json:"external_source,omitempty" jsonschema:"Optional external source identifier for idempotent deduplication"`
	ExternalID     *string  `json:"external_id,omitempty" jsonschema:"Optional external document identifier"`
	SourcePath     *string  `json:"source_path,omitempty" jsonschema:"Repository-relative path of the source file"`
	Aliases        []string `json:"aliases,omitempty" jsonschema:"Additional legacy addresses scoped to external_source"`
	Title          string   `json:"title" jsonschema:"Document title"`
	Status         string   `json:"status,omitempty" jsonschema:"Initial status: draft, active (default), or deprecated"`
	Tags           []string `json:"tags,omitempty" jsonschema:"Optional list of document tags"`
	RelatedADRRefs []string `json:"related_adr_refs,omitempty" jsonschema:"ADR refs, IDs or UIDs"`
	RelatedADRs    []string `json:"related_adrs,omitempty" jsonschema:"Optional list of related ADR IDs, UIDs, or batch ADR refs/external_ids"`
	Body           string   `json:"body,omitempty" jsonschema:"Markdown body of the document"`
	CreatedAt      string   `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp"`
	UpdatedAt      string   `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp"`
}

type importTicketItemInput struct {
	Ref              string              `json:"ref,omitempty" jsonschema:"Optional batch-local alias (defaults to external_id) referenced by depends_on"`
	ExternalSource   *string             `json:"external_source,omitempty" jsonschema:"Optional external source identifier for idempotent deduplication"`
	ExternalID       *string             `json:"external_id,omitempty" jsonschema:"Optional external ticket ID (e.g. EXT-001)"`
	SourcePath       *string             `json:"source_path,omitempty" jsonschema:"Repository-relative path of the source file"`
	Aliases          []string            `json:"aliases,omitempty" jsonschema:"Additional legacy addresses scoped to external_source"`
	Title            string              `json:"title" jsonschema:"Ticket title"`
	Status           string              `json:"status,omitempty" jsonschema:"Initial status: backlog, ready, in_progress, blocked, review, done, or canceled"`
	Priority         string              `json:"priority,omitempty" jsonschema:"Priority: low, medium, high, or critical"`
	Assignee         *string             `json:"assignee,omitempty" jsonschema:"Optional assignee identifier"`
	RequiresEvidence bool                `json:"requires_evidence,omitempty" jsonschema:"Whether at least one artifact is required before review"`
	Labels           []string            `json:"labels,omitempty" jsonschema:"Optional list of labels"`
	EpicRef          string              `json:"epic_ref,omitempty" jsonschema:"Batch ref of the parent epic"`
	EpicID           *string             `json:"epic_id,omitempty" jsonschema:"Local epic ID or UID"`
	DependsOn        []string            `json:"depends_on,omitempty" jsonschema:"Optional list of blocking ticket IDs, UIDs, or batch ticket refs/external_ids"`
	RelatedADRRefs   []string            `json:"related_adr_refs,omitempty" jsonschema:"ADR refs, IDs or UIDs"`
	RelatedADRs      []string            `json:"related_adrs,omitempty" jsonschema:"Optional list of related ADR IDs, UIDs, or batch ADR refs/external_ids"`
	Body             string              `json:"body,omitempty" jsonschema:"Markdown ticket description (must not contain ## Worklog)"`
	Worklog          []worklogEntryInput `json:"worklog,omitempty" jsonschema:"Optional historical worklog entries"`
	CreatedAt        string              `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp"`
	UpdatedAt        string              `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp"`
}

type importBatchInput struct {
	Actor                   string                     `json:"actor" jsonschema:"Identifier of the actor performing the batch import"`
	RunID                   string                     `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project                 string                     `json:"project" jsonschema:"Target project slug identifier"`
	DryRun                  bool                       `json:"dry_run,omitempty" jsonschema:"Validate all items, DAG cycles, and cross-references without allocating SEQ or writing files; returns {dry_run: true, persisted: false, result: ...}"`
	Maintenance             bool                       `json:"maintenance,omitempty" jsonschema:"Archived project migration only. Preview first and supply plan_id on apply."`
	MaintenanceReason       string                     `json:"maintenance_reason,omitempty"`
	ExpectedProjectRevision string                     `json:"expected_project_revision,omitempty"`
	ExpectedAliasesRevision string                     `json:"expected_aliases_revision,omitempty" jsonschema:"Current aliases.yaml revision. Empty for a new registry."`
	PlanID                  string                     `json:"plan_id,omitempty" jsonschema:"Pass the dry_run plan_id to reject changed inputs. Required for maintenance."`
	LookupRun               bool                       `json:"lookup_run,omitempty" jsonschema:"Return the saved mappings for this run_id without importing. Omit all items."`
	KeepExisting            bool                       `json:"keep_existing,omitempty" jsonschema:"Keep stored versions on external key mismatches and apply other items."`
	Bindings                []app.ImportBinding        `json:"bindings,omitempty" jsonschema:"Bind addresses to existing UIDs with expected_revision"`
	Assignments             []app.TicketEpicAssignment `json:"assignments,omitempty" jsonschema:"Assign existing tickets to an epic ID, UID or ref. Null clears membership."`
	Epics                   []importEpicItemInput      `json:"epics,omitempty"`
	ADRs                    []importADRItemInput       `json:"adrs,omitempty" jsonschema:"Optional batch of ADRs (topologically ordered by supersedes)"`
	Docs                    []importDocItemInput       `json:"docs,omitempty" jsonschema:"Optional batch of documentation pages"`
	Tickets                 []importTicketItemInput    `json:"tickets,omitempty" jsonschema:"Optional batch of tickets (cross-references resolved and checked for DAG cycles)"`
}

type collectArtifactsBatchInput struct {
	Actor                   string                   `json:"actor"`
	RunID                   string                   `json:"run_id" jsonschema:"Reuse this run ID to resume a partial collection"`
	Project                 string                   `json:"project"`
	Mode                    artifacts.CollectMode    `json:"mode,omitempty" jsonschema:"copy (default) or move (untracked files only)"`
	VersionPolicy           artifacts.VersionPolicy  `json:"version_policy,omitempty" jsonschema:"For changed sources choose keep_both, skip or fail. Omit to report a conflict."`
	DryRun                  bool                     `json:"dry_run,omitempty" jsonschema:"Check files, hashes, revisions and conflicts without writing"`
	Maintenance             bool                     `json:"maintenance,omitempty" jsonschema:"Allow this migration in an archived project only"`
	MaintenanceReason       string                   `json:"maintenance_reason,omitempty" jsonschema:"Required for maintenance"`
	ExpectedProjectRevision string                   `json:"expected_project_revision,omitempty" jsonschema:"Required for maintenance"`
	Groups                  []app.ArtifactBatchGroup `json:"groups" jsonschema:"One group per ticket, adr, doc or project owner. Retry unfinished items using the returned revision."`
}

type rebindArtifactsInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.RebindArtifactsRequest
}

type stageDocBatchInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.StageDocBatchRequest
}

type stageDocRestoreInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.StageDocRestoreRequest
}

type publishDocBatchInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.PublishDocBatchRequest
}

// Strict schema validation keeps a misspelled or null dry_run from becoming
// a write. The typed decoder alone accepts null and ignores unknown fields.
func docBatchWriteValidator(schema *jsonschema.Schema) func([]byte) error {
	resolve := func(s *jsonschema.Schema) *jsonschema.Resolved {
		resolved, err := s.Resolve(nil)
		if err != nil {
			panic(fmt.Sprintf("invalid document batch schema: %v", err))
		}
		return resolved
	}
	var item *jsonschema.Resolved
	if docs := schema.Properties["docs"]; docs != nil {
		docs.Type, docs.Types = "array", nil
		docs.MinItems, docs.MaxItems = jsonschema.Ptr(1), jsonschema.Ptr(app.MaxStageDocs)
		// The Go pointer distinguishes missing body from the empty string.
		body := docs.Items.Properties["body"]
		body.Type, body.Types = "string", nil
		item = resolve(docs.Items)
	}
	input := resolve(schema)
	return func(data []byte) error {
		if len(data) > app.MaxStageBytes {
			return domain.NewValidationError("arguments", "chunk_too_large", "split the batch into chunks of at most 4 MiB of JSON arguments each")
		}
		var args map[string]any
		if err := json.Unmarshal(data, &args); err != nil {
			return domain.NewValidationError("arguments", "invalid_json", err.Error())
		}
		if err := input.Validate(args); err != nil {
			if docs, ok := args["docs"].([]any); ok && item != nil {
				for i, value := range docs {
					if issue := item.Validate(value); issue != nil {
						doc, _ := value.(map[string]any)
						uid, _ := doc["uid"].(string)
						de := domain.NewValidationError("docs", "invalid_proposal", issue.Error())
						de.Details["index"], de.Details["entity_uid"] = i, uid
						de.Details["hint"] = "supply uid, expected_revision and body as strings, plus expected_proposal_revision for corrections"
						return de
					}
				}
			}
			return domain.NewValidationError("arguments", "invalid_arguments", err.Error())
		}
		return nil
	}
}

type cancelDocBatchInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.CancelDocBatchRequest
}

type retireDocsInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.RetireDocsRequest
}

type getRetiredDocInput struct {
	Project     string `json:"project,omitempty" jsonschema:"Project containing the operation"`
	OperationID string `json:"operation_id" jsonschema:"Committed retire_docs operation ID"`
	DocUID      string `json:"doc_uid,omitempty" jsonschema:"Original document UID. Required if more than one document was retired."`
}

type rollbackRetiredDocsInput struct {
	Actor string `json:"actor"`
	RunID string `json:"run_id"`
	app.RollbackRetiredDocsRequest
}

func registerBatchTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	if role != domain.RoleHarness {
		return
	}

	registerTool(s, "stage_doc_batch", "Stage one chunk of full Markdown bodies without publishing. Reuse batch_id for additional chunks. Retry the same request or supply expected_proposal_revision for corrections. Use dry_run to validate without saving.", func(ctx context.Context, in stageDocBatchInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.StageDocBatch(ctx, in.StageDocBatchRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "stage_doc_restore", "Preview and stage a new batch restoring one version or undoing a committed publication. Choose a new batch_id. Use dry_run to preview without saving. Review with diff_doc_batch and preview_doc_batch, then publish_doc_batch with a new operation_id.", func(ctx context.Context, in stageDocRestoreInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.StageDocRestore(ctx, in.StageDocRestoreRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "get_doc_batch", "Read the batch status, revision and proposal metadata for all staged UIDs. Use this to resume after an interruption.", func(ctx context.Context, in app.DocBatchScope) (any, error) {
		return svc.GetDocBatch(ctx, role, in)
	})

	registerTool(s, "preview_doc_batch", "Review staged changes, section removals and link issues without writing. Inspect each page with diff_doc_batch. Fix the proposal or repeat the preview with per-document removal decisions. Only a ready plan can be published.", func(ctx context.Context, in app.PreviewDocBatchRequest) (any, error) {
		return svc.PreviewDocBatch(ctx, role, in)
	})

	registerTool(s, "diff_doc_batch", "Read the line diff for one staged document against its expected published revision. Keep the same batch_revision and UID for all pages.", func(ctx context.Context, in app.DiffDocBatchRequest) (any, error) {
		return svc.DiffDocBatch(ctx, role, in)
	})

	registerTool(s, "publish_doc_batch", "Publish the entire reviewed batch. Supply plan_id and all decisions from a ready preview. Retry with identical arguments or use get_doc_publication to retrieve the committed version pairs.", func(ctx context.Context, in publishDocBatchInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.PublishDocBatch(ctx, in.PublishDocBatchRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "get_doc_publication", "Read a committed publication and its version pairs by project and operation_id, even while the index is unavailable.", func(ctx context.Context, in app.GetDocPublicationRequest) (any, error) {
		return svc.GetDocPublication(ctx, role, in)
	})

	registerTool(s, "cancel_doc_batch", "Discard proposals at the specified batch revision. The batch_id remains canceled. Use dry_run to check without discarding.", func(ctx context.Context, in cancelDocBatchInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.CancelDocBatch(ctx, in.CancelDocBatchRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "rebind_artifacts", "Transfer stored artifact IDs between owners in one project. Supply expected_revision for owner_uid and expected_owner_revision for new_owner_uid. Use dry_run to verify the files.", func(ctx context.Context, in rebindArtifactsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.RebindArtifacts(ctx, in.RebindArtifactsRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "retire_docs", "Use dry_run with name_mask, tag or prefix to discover candidates. Preview explicit docs with target_uid or view_uri and new_owner_uid for files. For unique_content, read get_entity and preview again with expected_revision and per-document content_review using the returned body_sha256. Apply the same docs with expected_revision, expected_aliases_revision (empty for a new registry) and expected_plan_checksum from the final preview. Blocked pages stay active.", func(ctx context.Context, in retireDocsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.RetireDocs(ctx, in.RetireDocsRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "get_retired_doc", "Read the saved document, including its Markdown body and original revision, without restoring it. Available after application and rollback.", func(ctx context.Context, in getRetiredDocInput) (any, error) {
		return svc.GetRetiredDoc(ctx, role, in.Project, in.OperationID, in.DocUID)
	})

	registerTool(s, "rollback_retired_docs", "Restore a retirement by operation_id. Use dry_run to preview documents, previous owners and registry revisions.", func(ctx context.Context, in rollbackRetiredDocsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		in.Caller = caller
		out, err := svc.RollbackRetiredDocs(ctx, in.RollbackRetiredDocsRequest)
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "collect_artifacts_batch", "Collect workspace files by owner. Check complete and each group for partial failures. Repeating the same owner, path and SHA-256 returns the saved ID.", func(ctx context.Context, in collectArtifactsBatchInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		out, err := svc.CollectArtifactsBatch(ctx, app.CollectArtifactsBatchRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project), Groups: in.Groups,
			Mode: in.Mode, VersionPolicy: in.VersionPolicy, DryRun: in.DryRun,
			Maintenance: in.Maintenance, MaintenanceReason: strings.TrimSpace(in.MaintenanceReason),
			ExpectedProjectRevision: strings.TrimSpace(in.ExpectedProjectRevision),
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "import_batch", "Import epics, ADRs, docs and tickets atomically. Resolve refs in any order, preview conflicts and file targets with dry_run, or retrieve a saved run with lookup_run.", func(ctx context.Context, in importBatchInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}

		epics := make([]app.ImportEpicItem, 0, len(in.Epics))
		for _, item := range in.Epics {
			createdAt, err := parseOptionalRFC3339("epics.created_at", item.CreatedAt)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseOptionalRFC3339("epics.updated_at", item.UpdatedAt)
			if err != nil {
				return nil, err
			}
			epics = append(epics, app.ImportEpicItem{
				Ref: item.Ref, ExternalSource: item.ExternalSource, ExternalID: item.ExternalID,
				SourcePath: item.SourcePath, Aliases: item.Aliases, Title: item.Title, Body: item.Body,
				Status: domain.EpicStatus(strings.TrimSpace(item.Status)), DependsOn: item.DependsOn,
				RelatedDocRefs: item.RelatedDocRefs, RelatedADRRefs: item.RelatedADRRefs, CreatedAt: createdAt, UpdatedAt: updatedAt,
			})
		}

		adrs := make([]app.ImportADRItem, 0, len(in.ADRs))
		for _, item := range in.ADRs {
			createdAt, err := parseOptionalRFC3339("adrs.created_at", item.CreatedAt)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseOptionalRFC3339("adrs.updated_at", item.UpdatedAt)
			if err != nil {
				return nil, err
			}
			adrs = append(adrs, app.ImportADRItem{
				Ref:            item.Ref,
				ExternalSource: item.ExternalSource,
				ExternalID:     item.ExternalID,
				SourcePath:     item.SourcePath, Aliases: item.Aliases,
				Title:      item.Title,
				Status:     domain.ADRStatus(strings.TrimSpace(item.Status)),
				Supersedes: strings.TrimSpace(item.Supersedes), ExpectedSupersedesRevision: item.ExpectedSupersedesRevision,
				Body:      item.Body,
				CreatedAt: createdAt,
				UpdatedAt: updatedAt,
			})
		}

		docs := make([]app.ImportDocItem, 0, len(in.Docs))
		for _, item := range in.Docs {
			createdAt, err := parseOptionalRFC3339("docs.created_at", item.CreatedAt)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseOptionalRFC3339("docs.updated_at", item.UpdatedAt)
			if err != nil {
				return nil, err
			}
			docs = append(docs, app.ImportDocItem{
				Ref:            item.Ref,
				DocID:          item.DocID,
				ExternalSource: item.ExternalSource,
				ExternalID:     item.ExternalID,
				SourcePath:     item.SourcePath, Aliases: item.Aliases,
				Title:       item.Title,
				Status:      domain.DocStatus(strings.TrimSpace(item.Status)),
				Tags:        item.Tags,
				RelatedADRs: item.RelatedADRs, RelatedADRRefs: item.RelatedADRRefs,
				Body:      item.Body,
				CreatedAt: createdAt,
				UpdatedAt: updatedAt,
			})
		}

		tickets := make([]app.ImportTicketItem, 0, len(in.Tickets))
		for _, item := range in.Tickets {
			createdAt, err := parseOptionalRFC3339("tickets.created_at", item.CreatedAt)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseOptionalRFC3339("tickets.updated_at", item.UpdatedAt)
			if err != nil {
				return nil, err
			}
			wl, err := convertWorklogInputs(item.Worklog)
			if err != nil {
				return nil, err
			}
			tickets = append(tickets, app.ImportTicketItem{
				Ref:            item.Ref,
				ExternalSource: item.ExternalSource,
				ExternalID:     item.ExternalID,
				SourcePath:     item.SourcePath, Aliases: item.Aliases,
				Title:            item.Title,
				Status:           domain.TicketStatus(strings.TrimSpace(item.Status)),
				Priority:         domain.TicketPriority(strings.TrimSpace(item.Priority)),
				Assignee:         item.Assignee,
				RequiresEvidence: item.RequiresEvidence,
				Labels:           item.Labels,
				DependsOn:        item.DependsOn, EpicRef: item.EpicRef, EpicID: item.EpicID,
				RelatedADRs: item.RelatedADRs, RelatedADRRefs: item.RelatedADRRefs,
				Body:      item.Body,
				Worklog:   wl,
				CreatedAt: createdAt,
				UpdatedAt: updatedAt,
			})
		}

		out, err := svc.ImportBatch(ctx, app.ImportBatchRequest{
			Caller:      caller,
			ProjectID:   strings.TrimSpace(in.Project),
			DryRun:      in.DryRun,
			Maintenance: in.Maintenance, MaintenanceReason: strings.TrimSpace(in.MaintenanceReason),
			ExpectedProjectRevision: in.ExpectedProjectRevision, ExpectedAliasesRevision: in.ExpectedAliasesRevision,
			PlanID: in.PlanID, LookupRun: in.LookupRun, KeepExisting: in.KeepExisting,
			Bindings: in.Bindings, Assignments: in.Assignments, Epics: epics,
			ADRs:    adrs,
			Docs:    docs,
			Tickets: tickets,
		})
		return wrapDryRun(in.DryRun, out, err)
	})
}
