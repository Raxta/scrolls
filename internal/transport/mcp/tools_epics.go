package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

// Check raw arguments before the SDK looks up a hidden tool or the typed
// ticket decoder discards unknown fields.
func restrictAgentEpicWrites(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
	return func(ctx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
		call, ok := req.(*sdkmcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		name := call.Params.Name
		switch domain.Action(name) {
		case domain.ActionRegisterAliases, domain.ActionRebindArtifacts, domain.ActionRetireDocs, domain.ActionGetRetiredDoc, domain.ActionRollbackRetiredDocs,
			domain.ActionStageDocBatch, domain.ActionStageDocRestore, domain.ActionGetDocBatch, domain.ActionCancelDocBatch,
			domain.ActionPreviewDocBatch, domain.ActionDiffDocBatch, domain.ActionPublishDocBatch, domain.ActionGetDocPublication,
			domain.ActionImportBatch, domain.ActionCollectArtifactsBatch, domain.ActionCreateEpic, domain.ActionUpdateEpic, domain.ActionUpdateEpicStatus,
			domain.ActionAssignTicketsEpic, domain.ActionUpdateTicketFields, domain.ActionUpdateTicketBody:
			if err := domain.CheckRolePermission(domain.RoleAgent, domain.Action(name)); err != nil {
				return toolErrorResult(name, err), nil
			}
		case domain.ActionCreateTicket, domain.ActionUpdateTicketStatus, domain.ActionAppendTicketWorklog,
			domain.ActionCollectTicketArtifacts, domain.ActionCollectEntityArtifacts, "list_ticket_artifacts":
			if len(call.Params.Arguments) == 0 {
				break
			}
			decoder := json.NewDecoder(bytes.NewReader(call.Params.Arguments))
			decoder.UseNumber()
			var args any
			if err := decoder.Decode(&args); err != nil {
				return toolErrorResult(name, domain.NewValidationError("arguments", "invalid_json", err.Error())), nil
			}
			if containsEpicID(args) {
				return toolErrorResult(name, domain.NewForbiddenError(domain.RoleAgent, name, "only harness can set epic_id")), nil
			}
		}
		return next(ctx, method, req)
	}
}

func containsEpicID(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if strings.EqualFold(key, "epic_id") || containsEpicID(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsEpicID(item) {
				return true
			}
		}
	}
	return false
}

type epicWriteInput struct {
	Actor   string `json:"actor"`
	RunID   string `json:"run_id"`
	Project string `json:"project"`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"Preview the result without saving changes."`
}

type createEpicInput struct {
	epicWriteInput
	Title          string   `json:"title"`
	Body           string   `json:"body,omitempty" jsonschema:"Markdown with Goal and Completion criteria sections."`
	Status         string   `json:"status,omitempty" jsonschema:"New epics start in planned."`
	DependsOn      []string `json:"depends_on,omitempty" jsonschema:"Epic IDs or UIDs in this project."`
	RelatedDocs    []string `json:"related_docs,omitempty"`
	RelatedADRs    []string `json:"related_adrs,omitempty"`
	ExternalSource *string  `json:"external_source,omitempty"`
	ExternalID     *string  `json:"external_id,omitempty"`
	SourcePath     *string  `json:"source_path,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty" jsonschema:"Original RFC3339 creation time."`
	UpdatedAt      string   `json:"updated_at,omitempty" jsonschema:"Original RFC3339 update time."`
}

type epicEditInput struct {
	epicWriteInput
	EpicID           string `json:"epic_id" jsonschema:"Local epic ID (e.g. EPIC-001)."`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current revision of the epic."`
}

type updateEpicInput struct {
	epicEditInput
	Title       *string   `json:"title,omitempty"`
	Body        *string   `json:"body,omitempty"`
	DependsOn   *[]string `json:"depends_on,omitempty"`
	RelatedDocs *[]string `json:"related_docs,omitempty"`
	RelatedADRs *[]string `json:"related_adrs,omitempty"`
}

type updateEpicStatusInput struct {
	epicEditInput
	Status string `json:"status" jsonschema:"Target status (active, done or canceled)."`
	Reason string `json:"reason,omitempty" jsonschema:"Required to cancel or reopen an epic."`
}

type epicWriteResult struct {
	UID string `json:"uid"`
	*domain.Epic
}

func registerEpicTools(s *sdkmcp.Server, svc *app.AppService) {
	registerTool(s, "create_epic", "Create a planned epic with optional dependencies and related materials.", func(ctx context.Context, in createEpicInput) (any, error) {
		caller, err := makeCaller(domain.RoleHarness, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
		if err != nil {
			return nil, err
		}
		epic, err := svc.CreateEpic(ctx, app.CreateEpicRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project),
			Title: in.Title, Body: in.Body, Status: domain.EpicStatus(strings.TrimSpace(in.Status)),
			DependsOn: in.DependsOn, RelatedDocs: in.RelatedDocs, RelatedADRs: in.RelatedADRs,
			ExternalSource: in.ExternalSource, ExternalID: in.ExternalID, SourcePath: in.SourcePath,
			CreatedAt: createdAt, UpdatedAt: updatedAt, DryRun: in.DryRun,
		})
		if err != nil {
			return nil, err
		}
		return wrapDryRun(in.DryRun, epicWriteResult{UID: epic.UID().String(), Epic: epic}, nil)
	})

	registerTool(s, "update_epic", "Edit an epic's title, Markdown or links. Use an empty list to remove all links of a given type.", func(ctx context.Context, in updateEpicInput) (any, error) {
		caller, err := makeCaller(domain.RoleHarness, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		epic, err := svc.UpdateEpic(ctx, app.UpdateEpicRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project), EpicID: strings.TrimSpace(in.EpicID),
			ExpectedRevision: rev, Title: in.Title, Body: in.Body, DependsOn: in.DependsOn,
			RelatedDocs: in.RelatedDocs, RelatedADRs: in.RelatedADRs, DryRun: in.DryRun,
		})
		if err != nil {
			return nil, err
		}
		return wrapDryRun(in.DryRun, epicWriteResult{UID: epic.UID().String(), Epic: epic}, nil)
	})

	registerTool(s, "update_epic_status", "Change an epic's status and report open tickets and dependent epics.", func(ctx context.Context, in updateEpicStatusInput) (any, error) {
		caller, err := makeCaller(domain.RoleHarness, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.UpdateEpicStatus(ctx, app.UpdateEpicStatusRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project), EpicID: strings.TrimSpace(in.EpicID),
			ExpectedRevision: rev, Status: domain.EpicStatus(strings.TrimSpace(in.Status)),
			Reason: in.Reason, DryRun: in.DryRun,
		})
		if err != nil {
			return nil, err
		}
		return wrapDryRun(in.DryRun, struct {
			UID string `json:"uid"`
			*app.UpdateEpicStatusResult
		}{out.Epic.UID().String(), out}, nil)
	})
}
