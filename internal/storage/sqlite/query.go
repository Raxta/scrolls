package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

const (
	defaultListLimit  = 100
	maxListLimit      = 1000
	defaultSearchLim  = 50
	maxSearchLim      = 200
	defaultAuditLimit = 100
)

// SearchOptions configures a full-text search query over entities_fts.
type SearchOptions struct {
	Query       string
	Project     string
	Type        domain.EntityType
	EpicID      string
	WithoutEpic bool
	Status      string
	Tag         string
	Limit       int
	Offset      int
}

// SearchResult represents a single ranked FTS5 search match with a highlighted snippet.
type SearchResult struct {
	MatchedAlias   string            `json:"matched_alias,omitempty"`
	UID            string            `json:"uid"`
	ProjectID      string            `json:"project_id"`
	Type           domain.EntityType `json:"type"`
	LocalID        string            `json:"local_id"`
	Title          string            `json:"title"`
	Status         string            `json:"status"`
	Priority       string            `json:"priority,omitempty"`
	Assignee       string            `json:"assignee,omitempty"`
	ExternalSource string            `json:"external_source,omitempty"`
	ExternalID     string            `json:"external_id,omitempty"`
	Revision       string            `json:"revision"`
	Snippet        string            `json:"snippet"`
	Rank           float64           `json:"rank"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// ResolvedLink represents an incoming or outgoing entity link enriched with target/source metadata.
type ResolvedLink struct {
	SourceUID string            `json:"source_uid"`
	TargetUID string            `json:"target_uid"`
	LinkType  domain.LinkType   `json:"link_type"`
	Title     string            `json:"title,omitempty"`
	Status    string            `json:"status,omitempty"`
	Type      domain.EntityType `json:"type,omitempty"`
	Broken    bool              `json:"broken"`
}

// EntitySummary contains entity metadata without body_md for list and overview queries.
type EntitySummary struct {
	MatchedAlias     string            `json:"matched_alias,omitempty"`
	UID              string            `json:"uid"`
	ProjectID        string            `json:"project_id"`
	Type             domain.EntityType `json:"type"`
	LocalID          string            `json:"local_id"`
	Title            string            `json:"title"`
	Status           string            `json:"status"`
	Priority         string            `json:"priority,omitempty"`
	Assignee         string            `json:"assignee,omitempty"`
	RequiresEvidence bool              `json:"requires_evidence"`
	ExternalSource   string            `json:"external_source,omitempty"`
	ExternalID       string            `json:"external_id,omitempty"`
	FilePath         string            `json:"file_path"`
	Revision         string            `json:"revision"`
	FrontmatterJSON  string            `json:"frontmatter_json"`
	Tags             []string          `json:"tags"`
	ArtifactCount    int               `json:"artifact_count"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	ClosedAt         time.Time         `json:"-"`
}

// EntityDetail contains the full entity record including body_md, tags, resolved links, and artifacts.
type EntityDetail struct {
	*ArtifactFields
	View             *ViewDetail           `json:"view,omitempty"`
	CanonicalURI     string                `json:"canonical_uri,omitempty"`
	Aliases          []EntityAlias         `json:"aliases,omitzero"`
	LinkOccurrences  []LinkOccurrence      `json:"link_occurrences,omitempty"`
	UID              string                `json:"uid"`
	ProjectID        string                `json:"project_id"`
	Type             domain.EntityType     `json:"type"`
	LocalID          string                `json:"local_id"`
	Title            string                `json:"title"`
	Status           string                `json:"status"`
	Priority         string                `json:"priority,omitempty"`
	Assignee         string                `json:"assignee,omitempty"`
	RequiresEvidence bool                  `json:"requires_evidence"`
	ExternalSource   string                `json:"external_source,omitempty"`
	ExternalID       string                `json:"external_id,omitempty"`
	FilePath         string                `json:"file_path"`
	Revision         string                `json:"revision"`
	MtimeNs          int64                 `json:"mtime_ns"`
	FrontmatterJSON  string                `json:"frontmatter_json"`
	BodyMD           string                `json:"body_md"`
	Tags             []string              `json:"tags"`
	OutgoingLinks    []ResolvedLink        `json:"outgoing_links"`
	IncomingLinks    []ResolvedLink        `json:"incoming_links"`
	Artifacts        []domain.ArtifactMeta `json:"artifacts"`
	Epic             *EpicSummary          `json:"epic,omitempty"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
}

// ListEntitiesOptions configures filtering and pagination for ListEntities.
type ListEntitiesOptions struct {
	NeedsVerification bool

	Query          string
	Project        string
	Type           domain.EntityType
	EpicID         string
	WithoutEpic    bool
	Status         string
	Priority       string
	Assignee       string
	Tag            string
	ExternalSource string
	ExternalID     string
	Limit          int
	Offset         int
}

// ProjectContext aggregates a project's overview, active ADRs, open tickets, and docs.
type ProjectContext struct {
	Project                   EntityDetail    `json:"project"`
	ActiveADRs                []EntitySummary `json:"active_adrs"`
	OpenTickets               []EntitySummary `json:"open_tickets"`
	Docs                      []EntitySummary `json:"docs"`
	TicketCounts              map[string]int  `json:"ticket_counts"`
	ActiveEpics               []EpicSummary   `json:"active_epics"`
	UnassignedEpicTicketCount int             `json:"unassigned_epic_ticket_count"`
}

// ProjectStats represents a project entry with aggregated ticket, ADR, doc, and artifact counters.
type ProjectStats struct {
	UID             string         `json:"uid"`
	ProjectID       string         `json:"project_id"`
	Title           string         `json:"title"`
	Status          string         `json:"status"`
	Revision        string         `json:"revision"`
	FrontmatterJSON string         `json:"frontmatter_json"`
	TicketCounts    map[string]int `json:"ticket_counts"`
	TotalTickets    int            `json:"total_tickets"`
	OpenTickets     int            `json:"open_tickets"`
	ADRCount        int            `json:"adr_count"`
	DocCount        int            `json:"doc_count"`
	ArtifactCount   int            `json:"artifact_count"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// ListAuditOptions configures filtering and pagination for ListAuditEvents.
type ListAuditOptions struct {
	Actor     string
	RunID     string
	Project   string
	EntityUID string
	Action    string
	AfterID   int64
	Limit     int
	Offset    int
	Ascending bool
}

// HealthStats reports index counters and current disk validation errors.
type HealthStats struct {
	TotalEntities    int                       `json:"total_entities"`
	EntitiesByType   map[domain.EntityType]int `json:"entities_by_type"`
	TotalProjects    int                       `json:"total_projects"`
	TotalArtifacts   int                       `json:"total_artifacts"`
	TotalAuditEvents int                       `json:"total_audit_events"`
	ValidationErrors []ValidationErrorRecord   `json:"validation_errors"`
}

// Collapse all exact address matches before applying filters or pagination.
// The artifact projection is only used for a matched address, never in FTS.
const addressMatches = `WITH aliases AS (
 SELECT project_id,scope_source,target_uid,raw FROM project_aliases
 WHERE normalized_path=?1 AND reason='' AND (?2='' OR project_id=?2)
), addresses AS (
 SELECT uid,MIN(raw) AS matched_alias FROM (
  SELECT target_uid AS uid,raw FROM aliases WHERE target_uid IS NOT NULL
  UNION ALL
  SELECT uid,json_extract(frontmatter_json,'$.source_path') FROM entities
   WHERE json_extract(frontmatter_json,'$.source_path')=?1 AND (?2='' OR project_id=?2)
  UNION ALL
  SELECT project_id||':artifact:'||artifact_id,rel_source FROM ticket_artifacts t
   WHERE rel_source=?1 AND (?2='' OR project_id=?2)
   AND NOT EXISTS (SELECT 1 FROM aliases a WHERE a.project_id=t.project_id AND a.scope_source='*')
 ) WHERE ?1<>'' GROUP BY uid
), searchable AS (
 SELECT uid,project_id,type,local_id,title,status,priority,assignee,requires_evidence,
 external_source,external_id,file_path,revision,frontmatter_json,created_at,updated_at FROM entities
 UNION ALL
 SELECT project_id||':artifact:'||artifact_id,project_id,'artifact',artifact_id,filename,'','','',0,
 '','','',sha256,'{}',created_at,created_at FROM ticket_artifacts
 WHERE project_id||':artifact:'||artifact_id IN (SELECT uid FROM addresses)
)`

// SearchFTS performs a full-text search using FTS5 with bm25() ranking and snippet() extraction,
// supporting optional filtering by project, type, status, and tag.
func (d *DB) SearchFTS(ctx context.Context, opts SearchOptions) ([]SearchResult, error) {
	filter, filterArgs, err := ticketEpicFilter(opts.EpicID, opts.WithoutEpic)
	if err != nil {
		return nil, err
	}
	ftsQuery := buildFTSQuery(opts.Query)
	address, _ := fsrepo.NormalizeAliasAddress(strings.TrimSpace(opts.Query))
	if ftsQuery == "" {
		if address == "" {
			return []SearchResult{}, nil
		}
		ftsQuery = `""`
	}

	limit := normalizeLimit(opts.Limit, defaultSearchLim, maxSearchLim)
	offset := max(opts.Offset, 0)

	var (
		where []string
		args  []any
	)
	args = append(args, address, opts.Project, ftsQuery)
	where = append(where, "(a.uid IS NOT NULL OR (h.uid IS NOT NULL AND (?2='' OR e.project_id=?2)))")
	if filter != "" {
		where = append(where, filter)
		args = append(args, filterArgs...)
	}
	if opts.Type != "" {
		where = append(where, "e.type = ?")
		args = append(args, string(opts.Type))
	}
	if opts.Status != "" {
		where = append(where, "e.status = ?")
		args = append(args, opts.Status)
	}
	if opts.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM entity_tags t WHERE t.entity_uid = e.uid AND t.tag = ?)")
		args = append(args, opts.Tag)
	}

	args = append(args, limit, offset)

	query := fmt.Sprintf(addressMatches+`, hits AS MATERIALIZED (
 SELECT uid,snippet(entities_fts, -1, '<mark>', '</mark>', '...', 24) AS snip,
 bm25(entities_fts, 0.0, 0.0, 0.0, 5.0, 1.0) AS score
 FROM entities_fts WHERE entities_fts MATCH ?
)
SELECT
	e.uid,
	e.project_id,
	e.type,
	e.local_id,
	e.title,
	e.status,
	COALESCE(e.priority, ''),
	COALESCE(e.assignee, ''),
	COALESCE(e.external_source, ''),
	COALESCE(e.external_id, ''),
	e.revision,
 COALESCE(h.snip,''),COALESCE(h.score,0) AS rank,e.updated_at,COALESCE(a.matched_alias,'')
FROM searchable e
LEFT JOIN hits h ON h.uid=e.uid
LEFT JOIN addresses a ON a.uid=e.uid
WHERE %s
ORDER BY (a.uid IS NOT NULL) DESC,rank ASC, e.updated_at DESC, e.uid ASC
LIMIT ? OFFSET ?;
`, strings.Join(where, " AND "))

	rows, err := d.sqlDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search fts5: %w", err)
	}
	defer rows.Close()

	results := make([]SearchResult, 0)
	for rows.Next() {
		var (
			r         SearchResult
			typStr    string
			updatedAt string
		)
		if err := rows.Scan(
			&r.UID,
			&r.ProjectID,
			&typStr,
			&r.LocalID,
			&r.Title,
			&r.Status,
			&r.Priority,
			&r.Assignee,
			&r.ExternalSource,
			&r.ExternalID,
			&r.Revision,
			&r.Snippet,
			&r.Rank,
			&updatedAt, &r.MatchedAlias,
		); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}
		r.Type = domain.EntityType(typStr)
		r.UpdatedAt = parseTime(updatedAt)
		results = append(results, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate search results: %w", err)
	}

	return results, nil
}

// GetEntity loads a full entity by UID together with its tags, outgoing links (marking missing
// target_uid entries with Broken: true), incoming links, and attached ticket artifacts.
func (d *DB) GetEntity(ctx context.Context, uid string) (*EntityDetail, error) {
	if strings.TrimSpace(uid) == "" {
		return nil, domain.NewValidationError("uid", "empty", "entity uid must not be empty")
	}

	const entitySQL = `
SELECT
	uid, project_id, type, local_id, title, status,
	COALESCE(priority, ''), COALESCE(assignee, ''), requires_evidence,
	COALESCE(external_source, ''), COALESCE(external_id, ''),
	file_path, revision, mtime_ns, frontmatter_json, body_md,
	created_at, updated_at
FROM entities
WHERE uid = ?;
`
	var (
		detail    EntityDetail
		typStr    string
		reqEv     int
		createdAt string
		updatedAt string
	)
	err := d.sqlDB.QueryRowContext(ctx, entitySQL, uid).Scan(
		&detail.UID,
		&detail.ProjectID,
		&typStr,
		&detail.LocalID,
		&detail.Title,
		&detail.Status,
		&detail.Priority,
		&detail.Assignee,
		&reqEv,
		&detail.ExternalSource,
		&detail.ExternalID,
		&detail.FilePath,
		&detail.Revision,
		&detail.MtimeNs,
		&detail.FrontmatterJSON,
		&detail.BodyMD,
		&createdAt,
		&updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NewNotFoundError(uid, fmt.Sprintf("entity %q not found", uid))
	}
	if err != nil {
		return nil, fmt.Errorf("get entity %q: %w", uid, err)
	}

	detail.Type = domain.EntityType(typStr)
	detail.RequiresEvidence = reqEv != 0
	detail.CreatedAt = parseTime(createdAt)
	detail.UpdatedAt = parseTime(updatedAt)

	tags, err := d.listEntityTags(ctx, uid)
	if err != nil {
		return nil, err
	}
	detail.Tags = tags

	outgoing, err := d.listOutgoingLinks(ctx, uid)
	if err != nil {
		return nil, err
	}
	detail.OutgoingLinks = outgoing
	detail.LinkOccurrences, err = d.linkOccurrences(ctx, uid)
	if err != nil {
		return nil, err
	}
	if detail.Type == domain.EntityTypeEpic {
		detail.CanonicalURI = canonicalURI(domain.EntityUID{Project: detail.ProjectID, Type: detail.Type, LocalID: detail.LocalID})
		detail.Aliases, err = d.listEntityAliases(ctx, uid)
		if err != nil {
			return nil, err
		}
	}
	if detail.Type == domain.EntityTypeTicket {
		for _, link := range outgoing {
			if link.LinkType != domain.LinkTypeBelongsToEpic || link.Broken {
				continue
			}
			summaries, err := epicSummaries(ctx, d.sqlDB, detail.ProjectID, epicSummaryFilter{uid: link.TargetUID})
			if err != nil {
				return nil, err
			}
			if len(summaries) > 0 {
				detail.Epic = &summaries[0]
			}
			break
		}
	}

	incoming, err := d.listIncomingLinks(ctx, uid)
	if err != nil {
		return nil, err
	}
	detail.IncomingLinks = incoming

	artifacts, err := d.ListTicketArtifacts(ctx, uid)
	if err != nil {
		return nil, err
	}
	detail.Artifacts = artifacts

	return &detail, nil
}

// ListEntities returns filtered entity metadata summaries without body_md.
func (d *DB) ListEntities(ctx context.Context, opts ListEntitiesOptions) ([]EntitySummary, error) {
	limit := normalizeLimit(opts.Limit, defaultListLimit, maxListLimit)
	offset := max(opts.Offset, 0)

	var (
		where []string
		args  []any
	)
	prefix, from, matched := "", "entities e", "''"
	if opts.Query != "" {
		address, err := fsrepo.NormalizeAliasAddress(strings.TrimSpace(opts.Query))
		if err != nil {
			return nil, err
		}
		prefix, from, matched = addressMatches, "searchable e JOIN addresses a ON a.uid=e.uid", "a.matched_alias"
		args = append(args, address, opts.Project)
	} else if opts.Project != "" {
		where = append(where, "e.project_id = ?")
		args = append(args, opts.Project)
	}
	filter, filterArgs, err := ticketEpicFilter(opts.EpicID, opts.WithoutEpic)
	if err != nil {
		return nil, err
	}
	if filter != "" {
		where = append(where, filter)
		args = append(args, filterArgs...)
	}
	if opts.Type != "" {
		where = append(where, "e.type = ?")
		args = append(args, string(opts.Type))
	}
	if opts.Status != "" {
		where = append(where, "e.status = ?")
		args = append(args, opts.Status)
	}
	if opts.Priority != "" {
		where = append(where, "e.priority = ?")
		args = append(args, opts.Priority)
	}
	if opts.NeedsVerification {
		where = append(where, `e.type = 'ticket' AND json_extract(e.frontmatter_json, '$.verification.needs_verification') = 1`)
	}
	if opts.Assignee != "" {
		where = append(where, "e.assignee = ?")
		args = append(args, opts.Assignee)
	}
	if opts.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM entity_tags t WHERE t.entity_uid = e.uid AND t.tag = ?)")
		args = append(args, opts.Tag)
	}
	if opts.ExternalSource != "" {
		where = append(where, "e.external_source = ?")
		args = append(args, opts.ExternalSource)
	}
	if opts.ExternalID != "" {
		where = append(where, "e.external_id = ?")
		args = append(args, opts.ExternalID)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	args = append(args, limit, offset)

	query := fmt.Sprintf(prefix+`
SELECT
	e.uid,
	e.project_id,
	e.type,
	e.local_id,
	e.title,
	e.status,
	COALESCE(e.priority, ''),
	COALESCE(e.assignee, ''),
	e.requires_evidence,
	COALESCE(e.external_source, ''),
	COALESCE(e.external_id, ''),
	e.file_path,
	e.revision,
	e.frontmatter_json,
	(SELECT COUNT(*) FROM ticket_artifacts a WHERE a.ticket_uid = e.uid) AS artifact_count,
	e.created_at,
	e.updated_at, %s,
	-- A worklog edit can change updated_at after closure. Only use the latest
	-- transition if it still describes the indexed ticket.
	CASE WHEN e.type = 'ticket' AND e.status IN ('done', 'canceled') THEN (
		SELECT CASE WHEN json_extract(a.details_json, '$.to') = e.status THEN a.timestamp END
		FROM audit_events a
		WHERE a.entity_uid = e.uid AND a.action IN ('ticket.set_status', 'ticket.create')
		ORDER BY a.id DESC LIMIT 1
	) END AS closed_at
FROM %s
%s
ORDER BY e.updated_at DESC, e.uid ASC
LIMIT ? OFFSET ?;
`, matched, from, whereClause)

	return d.scanEntitySummaries(ctx, query, args...)
}

// GetProjectContext loads a project's full details along with its active ADRs,
// open tickets, active/draft docs, and ticket status counters.
func (d *DB) GetProjectContext(ctx context.Context, projectID string) (*ProjectContext, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, domain.NewValidationError("project", "empty", "project id must not be empty")
	}

	projectUID := projectID + ":" + string(domain.EntityTypeProject) + ":" + projectID
	proj, err := d.GetEntity(ctx, projectUID)
	if err != nil {
		return nil, err
	}

	const activeADRsSQL = `
SELECT
	e.uid, e.project_id, e.type, e.local_id, e.title, e.status,
	COALESCE(e.priority, ''), COALESCE(e.assignee, ''), e.requires_evidence,
	COALESCE(e.external_source, ''), COALESCE(e.external_id, ''),
	e.file_path, e.revision, e.frontmatter_json,
	(SELECT COUNT(*) FROM ticket_artifacts a WHERE a.ticket_uid = e.uid) AS artifact_count,
	e.created_at, e.updated_at, '', NULL
FROM entities e
WHERE e.project_id = ? AND e.type = 'adr' AND e.status = 'accepted'
ORDER BY e.local_id ASC;
`
	activeADRs, err := d.scanEntitySummaries(ctx, activeADRsSQL, projectID)
	if err != nil {
		return nil, fmt.Errorf("load active ADRs for %q: %w", projectID, err)
	}

	const openTicketsSQL = `
SELECT
	e.uid, e.project_id, e.type, e.local_id, e.title, e.status,
	COALESCE(e.priority, ''), COALESCE(e.assignee, ''), e.requires_evidence,
	COALESCE(e.external_source, ''), COALESCE(e.external_id, ''),
	e.file_path, e.revision, e.frontmatter_json,
	(SELECT COUNT(*) FROM ticket_artifacts a WHERE a.ticket_uid = e.uid) AS artifact_count,
	e.created_at, e.updated_at, '', NULL
FROM entities e
WHERE e.project_id = ? AND e.type = 'ticket' AND e.status NOT IN ('done', 'canceled')
ORDER BY e.local_id ASC;
`
	openTickets, err := d.scanEntitySummaries(ctx, openTicketsSQL, projectID)
	if err != nil {
		return nil, fmt.Errorf("load open tickets for %q: %w", projectID, err)
	}

	const docsSQL = `
SELECT
	e.uid, e.project_id, e.type, e.local_id, e.title, e.status,
	COALESCE(e.priority, ''), COALESCE(e.assignee, ''), e.requires_evidence,
	COALESCE(e.external_source, ''), COALESCE(e.external_id, ''),
	e.file_path, e.revision, e.frontmatter_json,
	(SELECT COUNT(*) FROM ticket_artifacts a WHERE a.ticket_uid = e.uid) AS artifact_count,
	e.created_at, e.updated_at, '', NULL
FROM entities e
WHERE e.project_id = ? AND e.type = 'doc' AND e.status != 'deprecated'
ORDER BY e.local_id ASC;
`
	docs, err := d.scanEntitySummaries(ctx, docsSQL, projectID)
	if err != nil {
		return nil, fmt.Errorf("load docs for %q: %w", projectID, err)
	}

	epics, err := epicSummaries(ctx, d.sqlDB, projectID, epicSummaryFilter{status: domain.EpicStatusActive})
	if err != nil {
		return nil, fmt.Errorf("load active epics for %q: %w", projectID, err)
	}
	ticketCounts := make(map[string]int)
	var unassigned int
	rows, err := d.sqlDB.QueryContext(
		ctx,
		`SELECT status, COUNT(*), SUM(NOT EXISTS (
			SELECT 1 FROM entity_links l WHERE l.source_uid=e.uid AND l.link_type='belongs_to_epic'
		)) FROM entities e WHERE project_id = ? AND type = 'ticket' GROUP BY status;`,
		projectID,
	)
	if err != nil {
		return nil, fmt.Errorf("count tickets by status for %q: %w", projectID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			status           string
			cnt, withoutEpic int
		)
		if err := rows.Scan(&status, &cnt, &withoutEpic); err != nil {
			return nil, fmt.Errorf("scan ticket count: %w", err)
		}
		ticketCounts[status] = cnt
		unassigned += withoutEpic
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ticket counts: %w", err)
	}

	return &ProjectContext{
		Project:                   *proj,
		ActiveADRs:                activeADRs,
		OpenTickets:               openTickets,
		Docs:                      docs,
		TicketCounts:              ticketCounts,
		ActiveEpics:               epics,
		UnassignedEpicTicketCount: unassigned,
	}, nil
}

// ListProjectsWithStats returns all indexed projects along with ticket counts by status
// and aggregate counts for ADRs, docs, and artifacts.
func (d *DB) ListProjectsWithStats(ctx context.Context) ([]ProjectStats, error) {
	const projectsSQL = `
SELECT
	uid, project_id, title, status, revision, frontmatter_json, created_at, updated_at
FROM entities
WHERE type = 'project'
ORDER BY project_id ASC;
`
	rows, err := d.sqlDB.QueryContext(ctx, projectsSQL)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()

	projects := make([]ProjectStats, 0)
	byProject := make(map[string]int)

	for rows.Next() {
		var (
			p         ProjectStats
			createdAt string
			updatedAt string
		)
		if err := rows.Scan(
			&p.UID,
			&p.ProjectID,
			&p.Title,
			&p.Status,
			&p.Revision,
			&p.FrontmatterJSON,
			&createdAt,
			&updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan project row: %w", err)
		}
		p.CreatedAt = parseTime(createdAt)
		p.UpdatedAt = parseTime(updatedAt)
		p.TicketCounts = make(map[string]int)
		byProject[p.ProjectID] = len(projects)
		projects = append(projects, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate projects: %w", err)
	}

	if len(projects) == 0 {
		return projects, nil
	}

	// Aggregate entity counts by (project_id, type, status).
	const entityCountsSQL = `
SELECT project_id, type, status, COUNT(*)
FROM entities
WHERE type IN ('ticket', 'adr', 'doc')
GROUP BY project_id, type, status;
`
	cRows, err := d.sqlDB.QueryContext(ctx, entityCountsSQL)
	if err != nil {
		return nil, fmt.Errorf("aggregate project entity stats: %w", err)
	}
	defer cRows.Close()

	for cRows.Next() {
		var (
			projectID string
			typ       string
			status    string
			cnt       int
		)
		if err := cRows.Scan(&projectID, &typ, &status, &cnt); err != nil {
			return nil, fmt.Errorf("scan project entity stat: %w", err)
		}
		idx, ok := byProject[projectID]
		if !ok {
			continue
		}
		switch domain.EntityType(typ) {
		case domain.EntityTypeTicket:
			projects[idx].TicketCounts[status] += cnt
			projects[idx].TotalTickets += cnt
			if status != string(domain.TicketStatusDone) && status != string(domain.TicketStatusCanceled) {
				projects[idx].OpenTickets += cnt
			}
		case domain.EntityTypeADR:
			projects[idx].ADRCount += cnt
		case domain.EntityTypeDoc:
			projects[idx].DocCount += cnt
		}
	}
	if err := cRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate project entity stats: %w", err)
	}

	// Aggregate artifact counts per project.
	aRows, err := d.sqlDB.QueryContext(ctx, `SELECT project_id, COUNT(*) FROM ticket_artifacts GROUP BY project_id;`)
	if err != nil {
		return nil, fmt.Errorf("aggregate project artifact stats: %w", err)
	}
	defer aRows.Close()

	for aRows.Next() {
		var (
			projectID string
			cnt       int
		)
		if err := aRows.Scan(&projectID, &cnt); err != nil {
			return nil, fmt.Errorf("scan project artifact stat: %w", err)
		}
		if idx, ok := byProject[projectID]; ok {
			projects[idx].ArtifactCount = cnt
		}
	}
	if err := aRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate project artifact stats: %w", err)
	}

	return projects, nil
}

// GetArtifactByID fetches a single artifact's metadata by artifact_id.
func (d *DB) GetArtifactByID(ctx context.Context, artifactID string) (*domain.ArtifactMeta, error) {
	if strings.TrimSpace(artifactID) == "" {
		return nil, domain.NewValidationError("artifact_id", "empty", "artifact_id must not be empty")
	}

	const q = `
SELECT
	artifact_id, ticket_uid, project_id, ticket_id,
	filename, rel_source, kind, mime_type,
	size_bytes, sha256, blob_path, caption,
	actor, run_id, created_at,
	COUNT(*) OVER () + EXISTS (SELECT 1 FROM artifact_issues i WHERE i.artifact_id = a.artifact_id)
FROM ticket_artifacts a
WHERE artifact_id = ?;
`
	var (
		a         domain.ArtifactMeta
		kindStr   string
		createdAt string
	)
	var matches int
	err := d.sqlDB.QueryRowContext(ctx, q, artifactID).Scan(
		&a.ArtifactID,
		&a.TicketUID,
		&a.ProjectID,
		&a.TicketID,
		&a.Filename,
		&a.RelSource,
		&kindStr,
		&a.MimeType,
		&a.SizeBytes,
		&a.SHA256,
		&a.BlobPath,
		&a.Caption,
		&a.Actor,
		&a.RunID,
		&createdAt,
		&matches,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.NewNotFoundError(artifactID, fmt.Sprintf("artifact %q not found", artifactID))
	}
	if err != nil {
		return nil, fmt.Errorf("get artifact %q: %w", artifactID, err)
	}
	if matches > 1 {
		return nil, domain.NewValidationError("artifact_id", "ambiguous_target", "artifact ID exists in more than one project")
	}
	a.EntityUID = a.TicketUID
	a.Kind = domain.ArtifactKind(kindStr)
	a.CreatedAt = parseTime(createdAt)
	return &a, nil
}

// FindEntityByExternalRef looks up the canonical UID and local_id of an entity matching
// (projectID, entityType, externalSource, externalID). Returns ("", "", nil) if not found.
func (d *DB) FindEntityByExternalRef(
	ctx context.Context,
	projectID string,
	entityType domain.EntityType,
	externalSource string,
	externalID string,
) (uid string, localID string, err error) {
	if projectID == "" || externalSource == "" || externalID == "" {
		return "", "", nil
	}
	const q = `
SELECT uid, local_id
FROM entities
WHERE project_id = ? AND type = ? AND external_source = ? AND external_id = ?
ORDER BY uid ASC
LIMIT 1;
`
	err = d.sqlDB.QueryRowContext(ctx, q, projectID, string(entityType), externalSource, externalID).Scan(&uid, &localID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("find entity by external ref (%s, %s, %s, %s): %w", projectID, entityType, externalSource, externalID, err)
	}
	return uid, localID, nil
}

// ListTicketArtifacts returns all artifacts attached to ticketUID ordered chronologically.
func (d *DB) ListTicketArtifacts(ctx context.Context, ticketUID string) ([]domain.ArtifactMeta, error) {
	const q = `
SELECT
	artifact_id, ticket_uid, project_id, ticket_id,
	filename, rel_source, kind, mime_type,
	size_bytes, sha256, blob_path, caption,
	actor, run_id, created_at
FROM ticket_artifacts
WHERE ticket_uid = ?
ORDER BY created_at ASC, artifact_id ASC;
`
	rows, err := d.sqlDB.QueryContext(ctx, q, ticketUID)
	if err != nil {
		return nil, fmt.Errorf("list ticket artifacts for %q: %w", ticketUID, err)
	}
	defer rows.Close()

	artifacts := make([]domain.ArtifactMeta, 0)
	for rows.Next() {
		var (
			a         domain.ArtifactMeta
			kindStr   string
			createdAt string
		)
		if err := rows.Scan(
			&a.ArtifactID,
			&a.TicketUID,
			&a.ProjectID,
			&a.TicketID,
			&a.Filename,
			&a.RelSource,
			&kindStr,
			&a.MimeType,
			&a.SizeBytes,
			&a.SHA256,
			&a.BlobPath,
			&a.Caption,
			&a.Actor,
			&a.RunID,
			&createdAt,
		); err != nil {
			return nil, fmt.Errorf("scan ticket artifact: %w", err)
		}
		a.EntityUID = a.TicketUID
		a.Kind = domain.ArtifactKind(kindStr)
		a.CreatedAt = parseTime(createdAt)
		artifacts = append(artifacts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ticket artifacts: %w", err)
	}
	return artifacts, nil
}

// ListAuditEvents returns audit log entries matching the supplied filters.
func (d *DB) ListAuditEvents(ctx context.Context, opts ListAuditOptions) ([]domain.AuditEvent, error) {
	limit := normalizeLimit(opts.Limit, defaultAuditLimit, maxListLimit)
	offset := max(opts.Offset, 0)

	var (
		where []string
		args  []any
	)
	if opts.Actor != "" {
		where = append(where, "actor = ?")
		args = append(args, opts.Actor)
	}
	if opts.RunID != "" {
		where = append(where, "run_id = ?")
		args = append(args, opts.RunID)
	}
	if opts.Project != "" {
		where = append(where, "(entity_uid LIKE ? OR entity_uid = ?)")
		args = append(args, opts.Project+":%", opts.Project)
	}
	if opts.EntityUID != "" {
		where = append(where, "entity_uid = ?")
		args = append(args, opts.EntityUID)
	}
	if opts.Action != "" {
		where = append(where, "action = ?")
		args = append(args, opts.Action)
	}
	if opts.AfterID > 0 {
		where = append(where, "id > ?")
		args = append(args, opts.AfterID)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	orderDir := "DESC"
	if opts.Ascending {
		orderDir = "ASC"
	}

	args = append(args, limit, offset)

	query := fmt.Sprintf(`
SELECT
	id, timestamp, actor, role, run_id, action,
	entity_uid, COALESCE(prev_rev, ''), COALESCE(new_rev, ''), details_json
FROM audit_events
%s
ORDER BY id %s
LIMIT ? OFFSET ?;
`, whereClause, orderDir)

	rows, err := d.sqlDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}
	defer rows.Close()

	events := make([]domain.AuditEvent, 0)
	for rows.Next() {
		var (
			ev          domain.AuditEvent
			tsStr       string
			roleStr     string
			detailsJSON string
		)
		if err := rows.Scan(
			&ev.ID,
			&tsStr,
			&ev.Actor,
			&roleStr,
			&ev.RunID,
			&ev.Action,
			&ev.EntityUID,
			&ev.PrevRev,
			&ev.NewRev,
			&detailsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan audit event: %w", err)
		}
		ev.Timestamp = parseTime(tsStr)
		ev.Role = domain.Role(roleStr)
		if detailsJSON != "" && detailsJSON != "{}" {
			var details map[string]any
			if err := json.Unmarshal([]byte(detailsJSON), &details); err == nil {
				ev.Details = details
			}
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit events: %w", err)
	}
	return events, nil
}

// GetHealthStats returns entity/artifact/audit counters and all recorded validation_errors.
func (d *DB) GetHealthStats(ctx context.Context) (*HealthStats, error) {
	stats := &HealthStats{
		EntitiesByType:   make(map[domain.EntityType]int),
		ValidationErrors: make([]ValidationErrorRecord, 0),
	}

	rows, err := d.sqlDB.QueryContext(ctx, `SELECT type, COUNT(*) FROM entities GROUP BY type;`)
	if err != nil {
		return nil, fmt.Errorf("count entities by type: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			typ string
			cnt int
		)
		if err := rows.Scan(&typ, &cnt); err != nil {
			return nil, fmt.Errorf("scan entity type count: %w", err)
		}
		et := domain.EntityType(typ)
		stats.EntitiesByType[et] = cnt
		stats.TotalEntities += cnt
		if et == domain.EntityTypeProject {
			stats.TotalProjects = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate entity type counts: %w", err)
	}

	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM ticket_artifacts;`).Scan(&stats.TotalArtifacts); err != nil {
		return nil, fmt.Errorf("count ticket artifacts: %w", err)
	}
	if err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events;`).Scan(&stats.TotalAuditEvents); err != nil {
		return nil, fmt.Errorf("count audit events: %w", err)
	}

	vRows, err := d.sqlDB.QueryContext(
		ctx,
		`SELECT file_path, error_code, message, detected_at FROM validation_errors ORDER BY detected_at DESC, file_path ASC;`,
	)
	if err != nil {
		return nil, fmt.Errorf("list validation errors: %w", err)
	}
	defer vRows.Close()

	for vRows.Next() {
		var (
			rec        ValidationErrorRecord
			detectedAt string
		)
		if err := vRows.Scan(&rec.FilePath, &rec.ErrorCode, &rec.Message, &detectedAt); err != nil {
			return nil, fmt.Errorf("scan validation error: %w", err)
		}
		rec.DetectedAt = parseTime(detectedAt)
		stats.ValidationErrors = append(stats.ValidationErrors, rec)
	}
	if err := vRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate validation errors: %w", err)
	}

	return stats, nil
}

func (d *DB) listEntityTags(ctx context.Context, uid string) ([]string, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `SELECT tag FROM entity_tags WHERE entity_uid = ? ORDER BY tag ASC;`, uid)
	if err != nil {
		return nil, fmt.Errorf("list tags for %q: %w", uid, err)
	}
	defer rows.Close()

	tags := make([]string, 0)
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		tags = append(tags, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tags: %w", err)
	}
	return tags, nil
}

func (d *DB) listOutgoingLinks(ctx context.Context, uid string) ([]ResolvedLink, error) {
	const q = `
SELECT
	l.source_uid,
	l.target_uid,
	l.link_type,
	COALESCE(e.title, a.filename, ''),
	COALESCE(e.status, ''),
	COALESCE(e.type, CASE WHEN a.artifact_id IS NOT NULL THEN 'artifact' ELSE '' END),
	EXISTS (SELECT 1 FROM link_occurrences o WHERE o.source_uid=l.source_uid AND o.target_uid=l.target_uid AND o.link_type=l.link_type AND o.broken=1)
FROM entity_links l
LEFT JOIN entities e ON e.uid = l.target_uid
LEFT JOIN ticket_artifacts a ON a.project_id || ':artifact:' || a.artifact_id = l.target_uid
WHERE l.source_uid = ?
ORDER BY l.link_type ASC, l.target_uid ASC;
`
	rows, err := d.sqlDB.QueryContext(ctx, q, uid)
	if err != nil {
		return nil, fmt.Errorf("list outgoing links for %q: %w", uid, err)
	}
	defer rows.Close()

	links := make([]ResolvedLink, 0)
	for rows.Next() {
		var (
			l      ResolvedLink
			ltStr  string
			typStr string
			broken int
		)
		if err := rows.Scan(&l.SourceUID, &l.TargetUID, &ltStr, &l.Title, &l.Status, &typStr, &broken); err != nil {
			return nil, fmt.Errorf("scan outgoing link: %w", err)
		}
		l.LinkType = domain.LinkType(ltStr)
		l.Type = domain.EntityType(typStr)
		l.Broken = broken != 0
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate outgoing links: %w", err)
	}
	return links, nil
}

const incomingLinksSQL = `
SELECT
	l.source_uid,
	l.target_uid,
	l.link_type,
	e.title,
	e.status,
	e.type,
	EXISTS (SELECT 1 FROM link_occurrences o WHERE o.source_uid=l.source_uid AND o.target_uid=l.target_uid AND o.link_type=l.link_type AND o.broken=1)
FROM entity_links l
INNER JOIN entities e ON e.uid = l.source_uid
WHERE l.target_uid = ?1`

func (d *DB) listIncomingLinks(ctx context.Context, uid string) ([]ResolvedLink, error) {
	rows, err := d.sqlDB.QueryContext(ctx, incomingLinksSQL+" ORDER BY l.link_type, l.source_uid", uid)
	if err != nil {
		return nil, fmt.Errorf("list incoming links for %q: %w", uid, err)
	}
	defer rows.Close()

	links := make([]ResolvedLink, 0)
	for rows.Next() {
		var (
			l      ResolvedLink
			ltStr  string
			typStr string
		)
		if err := rows.Scan(&l.SourceUID, &l.TargetUID, &ltStr, &l.Title, &l.Status, &typStr, &l.Broken); err != nil {
			return nil, fmt.Errorf("scan incoming link: %w", err)
		}
		l.LinkType = domain.LinkType(ltStr)
		l.Type = domain.EntityType(typStr)
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate incoming links: %w", err)
	}
	return links, nil
}

func (d *DB) scanEntitySummaries(ctx context.Context, query string, args ...any) ([]EntitySummary, error) {
	rows, err := d.sqlDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query entity summaries: %w", err)
	}
	defer rows.Close()

	summaries := make([]EntitySummary, 0)
	for rows.Next() {
		var (
			s         EntitySummary
			typStr    string
			reqEv     int
			createdAt string
			updatedAt string
			closedAt  sql.NullString
		)
		if err := rows.Scan(
			&s.UID,
			&s.ProjectID,
			&typStr,
			&s.LocalID,
			&s.Title,
			&s.Status,
			&s.Priority,
			&s.Assignee,
			&reqEv,
			&s.ExternalSource,
			&s.ExternalID,
			&s.FilePath,
			&s.Revision,
			&s.FrontmatterJSON,
			&s.ArtifactCount,
			&createdAt,
			&updatedAt, &s.MatchedAlias, &closedAt,
		); err != nil {
			return nil, fmt.Errorf("scan entity summary: %w", err)
		}
		s.Type = domain.EntityType(typStr)
		s.RequiresEvidence = reqEv != 0
		s.CreatedAt = parseTime(createdAt)
		s.UpdatedAt = parseTime(updatedAt)
		s.ClosedAt = parseTime(closedAt.String)
		s.Tags = []string{}
		summaries = append(summaries, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate entity summaries: %w", err)
	}

	if err := d.populateSummaryTags(ctx, summaries); err != nil {
		return nil, err
	}

	return summaries, nil
}

func (d *DB) populateSummaryTags(ctx context.Context, summaries []EntitySummary) error {
	if len(summaries) == 0 {
		return nil
	}

	indexByUID := make(map[string]int, len(summaries))
	placeholders := make([]string, len(summaries))
	args := make([]any, len(summaries))
	for i, s := range summaries {
		indexByUID[s.UID] = i
		placeholders[i] = "?"
		args[i] = s.UID
	}

	query := fmt.Sprintf(
		`SELECT entity_uid, tag FROM entity_tags WHERE entity_uid IN (%s) ORDER BY entity_uid ASC, tag ASC;`,
		strings.Join(placeholders, ","),
	)
	rows, err := d.sqlDB.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("load summary tags: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var uid, tag string
		if err := rows.Scan(&uid, &tag); err != nil {
			return fmt.Errorf("scan summary tag: %w", err)
		}
		if idx, ok := indexByUID[uid]; ok {
			summaries[idx].Tags = append(summaries[idx].Tags, tag)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate summary tags: %w", err)
	}
	return nil
}

func normalizeLimit(limit, def, maxVal int) int {
	if limit <= 0 {
		return def
	}
	if limit > maxVal {
		return maxVal
	}
	return limit
}

// buildFTSQuery converts a user query string into a safe FTS5 MATCH expression.
// Quoted phrases are preserved, trailing '*' enables prefix matching, and punctuation
// (such as hyphens in "SCROLLS-001" or slashes in "docs/architecture") is safely quoted
// so it never triggers FTS5 syntax errors.
func buildFTSQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	var parts []string
	runes := []rune(trimmed)
	n := len(runes)
	i := 0

	for i < n {
		for i < n && unicode.IsSpace(runes[i]) {
			i++
		}
		if i >= n {
			break
		}

		if runes[i] == '"' {
			i++
			start := i
			for i < n && runes[i] != '"' {
				i++
			}
			phrase := strings.TrimSpace(string(runes[start:i]))
			if i < n && runes[i] == '"' {
				i++
			}
			if phrase != "" {
				parts = append(parts, `"`+strings.ReplaceAll(phrase, `"`, `""`)+`"`)
			}
			continue
		}

		start := i
		for i < n && !unicode.IsSpace(runes[i]) {
			i++
		}
		tok := string(runes[start:i])
		if tok == "" {
			continue
		}

		prefix := false
		if strings.HasSuffix(tok, "*") && len(tok) > 1 {
			prefix = true
			tok = strings.TrimSuffix(tok, "*")
		}

		// Skip tokens that contain no letters or digits (pure punctuation causes empty FTS5 terms).
		if !hasSearchableRune(tok) {
			continue
		}

		quoted := `"` + strings.ReplaceAll(tok, `"`, `""`) + `"`
		if prefix {
			quoted += "*"
		}
		parts = append(parts, quoted)
	}

	return strings.Join(parts, " ")
}

func hasSearchableRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
