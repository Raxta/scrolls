package mcp

import (
	"context"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

type searchInput struct {
	epicFilters
	Query   string `json:"query" jsonschema:"Full-text FTS5 search query"`
	Project string `json:"project,omitempty" jsonschema:"Optional project slug filter"`
	Type    string `json:"type,omitempty" jsonschema:"Optional entity type filter: project, ticket, epic, adr, doc or artifact"`
	Status  string `json:"status,omitempty" jsonschema:"Optional entity status filter"`
	Tag     string `json:"tag,omitempty" jsonschema:"Optional tag or label filter"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum number of results to return"`
	Offset  int    `json:"offset,omitempty" jsonschema:"Pagination offset"`
}

type listEntitiesInput struct {
	epicFilters
	NeedsVerification bool `json:"needs_verification,omitempty" jsonschema:"Only tickets with linked commits that lack a current clean pass for all active links."`

	Query          string `json:"query,omitempty" jsonschema:"Exact historical path or alias"`
	Project        string `json:"project,omitempty" jsonschema:"Optional project slug filter"`
	Type           string `json:"type,omitempty" jsonschema:"Optional entity type filter: project, ticket, epic, adr, doc or artifact"`
	Status         string `json:"status,omitempty" jsonschema:"Optional entity status filter"`
	Priority       string `json:"priority,omitempty" jsonschema:"Optional ticket priority filter"`
	Assignee       string `json:"assignee,omitempty" jsonschema:"Optional ticket assignee filter"`
	Tag            string `json:"tag,omitempty" jsonschema:"Optional tag or label filter"`
	ExternalSource string `json:"external_source,omitempty" jsonschema:"Optional external system/source filter (e.g. legacy, jira, github)"`
	ExternalID     string `json:"external_id,omitempty" jsonschema:"Optional external entity identifier filter (e.g. EXT-001)"`
	Limit          int    `json:"limit,omitempty" jsonschema:"Maximum number of entities to return"`
	Offset         int    `json:"offset,omitempty" jsonschema:"Pagination offset"`
}

type epicFilters struct {
	EpicID      string `json:"epic_id,omitempty" jsonschema:"Only tickets in this epic (e.g. EPIC-001)."`
	WithoutEpic bool   `json:"without_epic,omitempty" jsonschema:"Only tickets without an epic. Omit epic_id when true."`
}

type getEpicContextInput struct {
	Project string             `json:"project" jsonschema:"Project slug."`
	EpicID  string             `json:"epic_id" jsonschema:"Local epic ID (e.g. EPIC-001)."`
	Limit   int                `json:"limit,omitempty" jsonschema:"Maximum items per list."`
	Cursors sqlite.EpicCursors `json:"cursors,omitempty" jsonschema:"Use each list's next_cursor to continue it independently."`
}

type getEntityInput struct {
	Project   string `json:"project,omitempty" jsonschema:"Required for path aliases"`
	SourceUID string `json:"source_uid,omitempty" jsonschema:"Source of a scoped alias"`
	UID       string `json:"uid" jsonschema:"Entity UID, canonical URI or historical address"`
}

type getProjectContextInput struct {
	Project string `json:"project" jsonschema:"Project slug identifier"`
}

type validateProjectInput struct {
	CheckLinks             *bool  `json:"check_links,omitempty" jsonschema:"Check internal links (default true)"`
	CheckArtifactLinks     *bool  `json:"check_artifact_links,omitempty" jsonschema:"Check file references (default true)"`
	CheckCrossProjectLinks *bool  `json:"check_cross_project_links,omitempty" jsonschema:"Check references across projects (default true)"`
	Limit                  int    `json:"limit,omitempty"`
	Cursor                 string `json:"cursor,omitempty"`
	Project                string `json:"project,omitempty" jsonschema:"Optional project slug to validate; omit to validate all projects in data-dir"`
	Rescan                 *bool  `json:"rescan,omitempty" jsonschema:"Whether to rescan all Markdown/artifact/audit files on disk in-memory (default true)"`
}

type listEntityArtifactsInput struct {
	UID string `json:"uid" jsonschema:"Canonical entity UID in format <project>:<type>:<local_id> (project, ticket, epic, adr or doc)"`
}

func registerReadTools(s *sdkmcp.Server, svc *app.AppService) {
	registerTool(s, "search", "Full-text FTS5 search across Scrolls entities with snippets and optional filters.", func(ctx context.Context, in searchInput) (any, error) {
		query := strings.TrimSpace(in.Query)
		if query == "" {
			return nil, domain.NewValidationError("query", "empty", "search query must not be empty")
		}
		results, err := svc.Search(ctx, sqlite.SearchOptions{
			Query:       query,
			Project:     strings.TrimSpace(in.Project),
			Type:        domain.EntityType(strings.TrimSpace(in.Type)),
			EpicID:      strings.TrimSpace(in.EpicID),
			WithoutEpic: in.WithoutEpic,
			Status:      strings.TrimSpace(in.Status),
			Tag:         strings.TrimSpace(in.Tag),
			Limit:       in.Limit,
			Offset:      in.Offset,
		})
		if err != nil {
			return nil, err
		}
		if results == nil {
			results = []sqlite.SearchResult{}
		}
		return map[string]any{"results": results}, nil
	})

	registerTool(s, "list_entities", "List entity metadata summaries and revisions without full Markdown bodies.", func(ctx context.Context, in listEntitiesInput) (any, error) {
		entities, err := svc.ListEntities(ctx, sqlite.ListEntitiesOptions{
			NeedsVerification: in.NeedsVerification,

			Query:          strings.TrimSpace(in.Query),
			Project:        strings.TrimSpace(in.Project),
			Type:           domain.EntityType(strings.TrimSpace(in.Type)),
			EpicID:         strings.TrimSpace(in.EpicID),
			WithoutEpic:    in.WithoutEpic,
			Status:         strings.TrimSpace(in.Status),
			Priority:       strings.TrimSpace(in.Priority),
			Assignee:       strings.TrimSpace(in.Assignee),
			Tag:            strings.TrimSpace(in.Tag),
			ExternalSource: strings.TrimSpace(in.ExternalSource),
			ExternalID:     strings.TrimSpace(in.ExternalID),
			Limit:          in.Limit,
			Offset:         in.Offset,
		})
		if err != nil {
			return nil, err
		}
		if entities == nil {
			entities = []sqlite.EntitySummary{}
		}
		return map[string]any{"entities": entities}, nil
	})

	registerTool(s, "get_entity", "Get full entity content, revision, tags, resolved links, and attached artifacts by UID.", func(ctx context.Context, in getEntityInput) (any, error) {
		uid := strings.TrimSpace(in.UID)
		if uid == "" {
			return nil, domain.NewValidationError("uid", "empty", "uid must not be empty")
		}
		return svc.GetEntityAt(ctx, strings.TrimSpace(in.Project), strings.TrimSpace(in.SourceUID), uid)
	})

	registerTool(s, "list_doc_versions", "List published document versions, newest first. Use the version_id marked current to compare with the live document.", func(ctx context.Context, in app.ListDocVersionsRequest) (any, error) {
		return svc.ListDocVersions(ctx, in)
	})

	registerTool(s, "get_doc_version", "Read a published document version with its metadata and full Markdown without restoring it.", func(ctx context.Context, in app.GetDocVersionRequest) (any, error) {
		return svc.GetDocVersion(ctx, in)
	})

	registerTool(s, "diff_doc_versions", "Compare two versions of the same document from source to target. Returns metadata changes and numbered Markdown lines. Counts cover all pages.", func(ctx context.Context, in app.DiffDocVersionsRequest) (any, error) {
		return svc.DiffDocVersions(ctx, in)
	})

	registerTool(s, "get_epic_context", "Get the epic goal, completion criteria, progress and paged lists of tickets, dependencies, materials, aliases and backlinks.", func(ctx context.Context, in getEpicContextInput) (any, error) {
		return svc.GetEpicContext(ctx, app.GetEpicContextRequest{
			ProjectID: strings.TrimSpace(in.Project), EpicID: strings.TrimSpace(in.EpicID),
			Limit: in.Limit, Cursors: in.Cursors,
		})
	})

	registerTool(s, "get_project_context", "Get the project overview, active epics and ADRs, open tickets, ticket count without an epic, and docs.", func(ctx context.Context, in getProjectContextInput) (any, error) {
		project := strings.TrimSpace(in.Project)
		if project == "" {
			return nil, domain.NewValidationError("project", "empty", "project must not be empty")
		}
		return svc.GetProjectContext(ctx, project)
	})

	registerTool(s, "validate_project", "Validate integrity of YAML frontmatter, depends_on DAG cycles, entity links, ADR supersedes symmetry, duplicate external IDs, artifact blobs, and audit logs without leaving MCP.", func(ctx context.Context, in validateProjectInput) (any, error) {
		rescan := true
		if in.Rescan != nil {
			rescan = *in.Rescan
		}
		return svc.ValidateProject(ctx, app.ValidateProjectRequest{
			ProjectID:  strings.TrimSpace(in.Project),
			Rescan:     rescan,
			CheckLinks: in.CheckLinks, CheckArtifactLinks: in.CheckArtifactLinks, CheckCrossProjectLinks: in.CheckCrossProjectLinks, Limit: in.Limit, Cursor: in.Cursor,
		})
	})

	registerTool(s, "list_entity_artifacts", "List attachments by owner UID, including <project>:project:<project> for shared files.", func(ctx context.Context, in listEntityArtifactsInput) (any, error) {
		arts, err := svc.ListEntityArtifacts(ctx, strings.TrimSpace(in.UID))
		if err != nil {
			return nil, err
		}
		if arts == nil {
			arts = []domain.ArtifactMeta{}
		}
		return map[string]any{"artifacts": arts}, nil
	})
}
