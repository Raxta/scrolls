package mcp

import (
	"context"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

type registerAliasesInput struct {
	domain.ProjectMaintenanceOptions
	Actor            string            `json:"actor"`
	RunID            string            `json:"run_id"`
	Project          string            `json:"project"`
	ExpectedRevision *string           `json:"expected_revision" jsonschema:"Use the revision from list_aliases, including the empty string for a new registry."`
	Aliases          []app.AliasChange `json:"aliases,omitempty"`
	Views            []fsrepo.View     `json:"views,omitempty"`
	DryRun           bool              `json:"dry_run,omitempty"`
}

type reindexLinksInput struct {
	Actor   string `json:"actor"`
	RunID   string `json:"run_id"`
	Project string `json:"project,omitempty" jsonschema:"Optional project for the before and after counts."`
}

func registerLinkTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	registerTool(s, "list_aliases", "List a project's historical addresses, saved views and registry revision.", func(ctx context.Context, in app.ListAliasesRequest) (any, error) {
		return svc.ListAliases(ctx, in)
	})
	registerTool(s, "resolve_links", "Resolve destinations in source order. Use a source UID for relative Markdown paths and scoped aliases.", func(ctx context.Context, in app.ResolveLinksRequest) (any, error) {
		return svc.ResolveLinks(ctx, in)
	})
	registerTool(s, "list_broken_links", "Page through link diagnostics (error, warning, info). Counts cover all matching occurrences.", func(ctx context.Context, in app.ListBrokenLinksRequest) (any, error) {
		return svc.ListBrokenLinks(ctx, in)
	})
	if role != domain.RoleHarness {
		return
	}
	registerTool(s, "register_aliases", "Preview or apply one atomic batch of aliases and saved views. Supply the previous target when replacing an alias.", func(ctx context.Context, in registerAliasesInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		if in.ExpectedRevision == nil {
			return nil, domain.NewValidationError("expected_revision", "required", "provide the revision from list_aliases")
		}
		out, err := svc.RegisterAliases(ctx, app.RegisterAliasesRequest{
			ProjectMaintenanceOptions: in.ProjectMaintenanceOptions,
			Caller:                    caller, ProjectID: in.Project, ExpectedRevision: *in.ExpectedRevision,
			Aliases: in.Aliases, Views: in.Views, DryRun: in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})
	registerTool(s, "reindex_links", "Rebuild links and backlinks from canonical workspace data and compare counts.", func(ctx context.Context, in reindexLinksInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		return svc.ReindexLinks(ctx, caller, in.Project)
	})
}
