package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

// EpicGraph contains local IDs only. The application holds the project lock
// while it checks a change against this snapshot.
type EpicGraph struct {
	Dependencies map[string][]string
	Statuses     map[string]domain.EpicStatus
}

func (d *DB) LoadEpicGraph(ctx context.Context, project string) (*EpicGraph, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `
        SELECT e.local_id, e.status, COALESCE(l.target_uid, '')
        FROM entities e LEFT JOIN entity_links l ON l.source_uid=e.uid AND l.link_type='depends_on'
        WHERE e.project_id=? AND e.type='epic' ORDER BY e.local_id,l.target_uid`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	g := &EpicGraph{Dependencies: make(map[string][]string), Statuses: make(map[string]domain.EpicStatus)}
	for rows.Next() {
		var id, dep string
		var status domain.EpicStatus
		if err := rows.Scan(&id, &status, &dep); err != nil {
			return nil, err
		}
		g.Statuses[id] = status
		if dep != "" {
			g.Dependencies[id] = append(g.Dependencies[id], strings.TrimPrefix(dep, project+":epic:"))
		}
	}
	return g, rows.Err()
}

const epicMembers = `
    SELECT t.uid, t.local_id, t.title, t.status, t.revision
    FROM entity_links l JOIN entities t ON t.uid=l.source_uid
    WHERE l.target_uid=?1 AND l.link_type='belongs_to_epic' AND t.type='ticket' AND t.project_id=?2`

// Use the same membership edges for ordinary lists, alias matches and FTS hits.
func ticketEpicFilter(epicID string, withoutEpic bool) (string, []any, error) {
	if withoutEpic {
		if epicID != "" {
			return "", nil, domain.NewValidationError("epic_id", "conflicting_filters", "epic_id and without_epic cannot be used together")
		}
		return `e.type='ticket' AND NOT EXISTS (
			SELECT 1 FROM entity_links l WHERE l.source_uid=e.uid AND l.link_type='belongs_to_epic'
		)`, nil, nil
	}
	if epicID == "" {
		return "", nil, nil
	}
	if err := domain.ValidateEpicID(epicID); err != nil {
		return "", nil, err
	}
	return `e.type='ticket' AND EXISTS (
		SELECT 1 FROM entity_links l WHERE l.source_uid=e.uid AND l.link_type='belongs_to_epic'
		AND l.target_uid=e.project_id||':epic:'||?
	)`, []any{epicID}, nil
}

func (d *DB) EpicTicketStatuses(ctx context.Context, uid domain.EntityUID) (map[string]domain.TicketStatus, error) {
	rows, err := d.sqlDB.QueryContext(ctx, "SELECT local_id,status FROM ("+epicMembers+")", uid.String(), uid.Project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	statuses := make(map[string]domain.TicketStatus)
	for rows.Next() {
		var id string
		var status domain.TicketStatus
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		statuses[id] = status
	}
	return statuses, rows.Err()
}

type EpicSummary struct {
	UID                    string                      `json:"uid"`
	URI                    string                      `json:"uri"`
	ID                     string                      `json:"id"`
	Title                  string                      `json:"title"`
	Status                 domain.EpicStatus           `json:"status"`
	Revision               string                      `json:"revision"`
	Total                  int                         `json:"total"`
	ByStatus               map[domain.TicketStatus]int `json:"by_status"`
	Open                   int                         `json:"open"`
	Blocked                int                         `json:"blocked"`
	Done                   int                         `json:"done"`
	Canceled               int                         `json:"canceled"`
	Progress               *float64                    `json:"progress"`
	UnfinishedDependencies int                         `json:"unfinished_dependencies"`
}

func (e *EpicSummary) summarize(project string) {
	e.URI = canonicalURI(domain.EntityUID{Project: project, Type: domain.EntityTypeEpic, LocalID: e.ID})
	e.Done = e.ByStatus[domain.TicketStatusDone]
	e.Blocked = e.ByStatus[domain.TicketStatusBlocked]
	e.Canceled = e.ByStatus[domain.TicketStatusCanceled]
	e.Open = e.Total - e.Done - e.Canceled
	if n := e.Total - e.Canceled; n > 0 {
		progress := float64(e.Done) / float64(n)
		e.Progress = &progress
	}
}

type epicSummaryFilter struct {
	uid    string
	status domain.EpicStatus
}

func (d *DB) ListEpics(ctx context.Context, project string) ([]EpicSummary, error) {
	return epicSummaries(ctx, d.sqlDB, project, epicSummaryFilter{})
}

func epicSummaries(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, project string, filter epicSummaryFilter) ([]EpicSummary, error) {
	where, args := "", []any{project}
	if filter.uid != "" {
		where += " AND e.uid=?"
		args = append(args, filter.uid)
	}
	if filter.status != "" {
		where += " AND e.status=?"
		args = append(args, filter.status)
	}
	rows, err := db.QueryContext(ctx, `
        SELECT e.uid,e.local_id,e.title,e.status,e.revision,COALESCE(t.status,''),COUNT(t.uid),
            (SELECT COUNT(*) FROM entity_links dep JOIN entities target ON target.uid=dep.target_uid
             WHERE dep.source_uid=e.uid AND dep.link_type='depends_on'
               AND target.project_id=e.project_id AND target.type='epic' AND target.status!='done')
        FROM entities e
        LEFT JOIN entity_links l ON l.target_uid=e.uid AND l.link_type='belongs_to_epic'
        LEFT JOIN entities t ON t.uid=l.source_uid AND t.project_id=e.project_id AND t.type='ticket'
        WHERE e.project_id=? AND e.type='epic'`+where+`
        GROUP BY e.uid,t.status ORDER BY e.uid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []EpicSummary{}
	for rows.Next() {
		var e EpicSummary
		var status domain.TicketStatus
		var count int
		if err := rows.Scan(&e.UID, &e.ID, &e.Title, &e.Status, &e.Revision, &status, &count, &e.UnfinishedDependencies); err != nil {
			return nil, err
		}
		if len(summaries) == 0 || summaries[len(summaries)-1].UID != e.UID {
			e.ByStatus = make(map[domain.TicketStatus]int)
			for _, st := range domain.AllTicketStatuses() {
				e.ByStatus[st] = 0
			}
			summaries = append(summaries, e)
		}
		if count > 0 {
			s := &summaries[len(summaries)-1]
			s.ByStatus[status] = count
			s.Total += count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range summaries {
		summaries[i].summarize(project)
	}
	return summaries, nil
}

type EpicPage[T any] struct {
	Total      int    `json:"total"`
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type EpicContextOptions struct {
	ProjectID    string              `json:"project_id"`
	EpicID       string              `json:"epic_id"`
	Limit        int                 `json:"limit,omitempty"`
	Cursors      EpicCursors         `json:"cursors,omitempty"`
	TicketStatus domain.TicketStatus `json:"ticket_status,omitempty"`
}

// Each list can advance independently. Links and aliases use composite keys
// because multiple entries can point to the same entity.
type EpicCursors struct {
	Tickets         string `json:"tickets,omitempty"`
	BlockingTickets string `json:"blocking_tickets,omitempty"`
	Dependencies    string `json:"dependencies,omitempty"`
	Docs            string `json:"docs,omitempty"`
	ADRs            string `json:"adrs,omitempty"`
	Artifacts       string `json:"artifacts,omitempty"`
	Aliases         string `json:"aliases,omitempty"`
	IncomingLinks   string `json:"incoming_links,omitempty"`
}

func (c EpicCursors) validate() error {
	for _, cursor := range []string{c.Tickets, c.BlockingTickets, c.Dependencies, c.Docs, c.ADRs, c.Artifacts} {
		if cursor != "" {
			if _, err := domain.ParseEntityUID(cursor); err != nil {
				return domain.NewValidationError("cursor", "invalid_cursor", "expected a full UID")
			}
		}
	}
	for _, key := range []struct {
		cursor string
		size   int
	}{{c.Aliases, 3}, {c.IncomingLinks, 2}} {
		var parts []string
		if key.cursor != "" && (json.Unmarshal([]byte(key.cursor), &parts) != nil || len(parts) != key.size) {
			return domain.NewValidationError("cursor", "invalid_cursor", "expected the cursor from the previous page")
		}
	}
	return nil
}

type EntityAlias struct {
	Project        string `json:"project"`
	ScopeSource    string `json:"scope_source"`
	NormalizedPath string `json:"normalized_path"`
	Raw            string `json:"raw"`
	Kind           string `json:"kind"`
	RegisteredBy   string `json:"registered_by"`
	TargetUID      string `json:"target_uid"`
}

const entityAliasesSQL = `SELECT project_id,scope_source,normalized_path,raw,kind,registered_by,target_uid
	FROM project_aliases WHERE target_uid=?1 AND reason=''`

func (d *DB) listEntityAliases(ctx context.Context, uid string) ([]EntityAlias, error) {
	rows, err := d.sqlDB.QueryContext(ctx, entityAliasesSQL+" ORDER BY project_id,scope_source,normalized_path", uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases := []EntityAlias{}
	for rows.Next() {
		var a EntityAlias
		if err := rows.Scan(&a.Project, &a.ScopeSource, &a.NormalizedPath, &a.Raw, &a.Kind, &a.RegisteredBy, &a.TargetUID); err != nil {
			return nil, err
		}
		aliases = append(aliases, a)
	}
	return aliases, rows.Err()
}

type EpicItem struct {
	UID        string   `json:"uid"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	Revision   string   `json:"revision"`
	SourceUIDs []string `json:"source_uids,omitempty"`
}

type EpicArtifact struct {
	UID        string   `json:"uid"`
	OwnerUID   string   `json:"owner_uid"`
	SourceUIDs []string `json:"source_uids"`
	Filename   string   `json:"filename"`
	Caption    string   `json:"caption"`
	MIMEType   string   `json:"mime_type"`
	SizeBytes  int64    `json:"size_bytes"`
	SHA256     string   `json:"sha256"`
}

type EpicContext struct {
	Epic               EpicSummary            `json:"epic"`
	Body               string                 `json:"body"`
	Goal               string                 `json:"goal"`
	CompletionCriteria string                 `json:"completion_criteria"`
	Tickets            EpicPage[EpicItem]     `json:"tickets"`
	BlockingTickets    EpicPage[EpicItem]     `json:"blocking_tickets"`
	Dependencies       EpicPage[EpicItem]     `json:"dependencies"`
	Docs               EpicPage[EpicItem]     `json:"docs"`
	ADRs               EpicPage[EpicItem]     `json:"adrs"`
	Artifacts          EpicPage[EpicArtifact] `json:"artifacts"`
	Aliases            EpicPage[EntityAlias]  `json:"aliases"`
	IncomingLinks      EpicPage[ResolvedLink] `json:"incoming_links"`
}

// Only explicit epic relations and materials linked by member tickets contribute.
// Keep all paths to each owner so shared documents and their files retain provenance.
const epicSources = `WITH members AS (` + epicMembers + `),
    materials AS (
        SELECT l.target_uid AS owner, l.source_uid AS source
        FROM entity_links l
        WHERE l.source_uid=?1 AND l.link_type IN ('related_doc','related_adr')
        UNION
        SELECT l.target_uid, m.uid FROM members m
        JOIN entity_links l ON l.source_uid=m.uid
        JOIN entities e ON e.uid=l.target_uid AND e.type IN ('doc','adr')
        WHERE l.link_type IN ('related_doc','related_adr','mentions')
    )`

const materialItems = `
    SELECT e.uid,e.title,e.status,e.revision,json_group_array(m.source ORDER BY m.source) AS sources
    FROM materials m JOIN entities e ON e.uid=m.owner
    WHERE e.type=?3 GROUP BY e.uid`

const artifactItems = `
    SELECT a.project_id||':artifact:'||a.artifact_id AS uid, a.ticket_uid,
        a.filename,a.caption,a.mime_type,a.size_bytes,a.sha256,
        json_group_array(o.source ORDER BY o.source) AS sources
    FROM (SELECT owner,source FROM materials UNION ALL SELECT uid,uid FROM members) o
    JOIN ticket_artifacts a ON a.ticket_uid=o.owner
    GROUP BY a.project_id,a.artifact_id`

const memberItems = `SELECT uid,title,status,revision,'[]' AS sources FROM members`
const aliasItems = `SELECT json_array(project_id,scope_source,normalized_path) AS uid,* FROM (` + entityAliasesSQL + `)`
const incomingItems = `SELECT json_array(link_type,source_uid) AS uid,* FROM (` + incomingLinksSQL + `)`
const dependencyItems = `
    SELECT e.uid,e.title,e.status,e.revision,'[]' AS sources
    FROM entity_links l JOIN entities e ON e.uid=l.target_uid
    WHERE l.source_uid=?1 AND l.link_type='depends_on' AND e.type='epic' AND e.project_id=?2`

// Count before applying the cursor. Fetch one extra row to distinguish a full
// final page from a page with a continuation.
func readEpicPage[T any](ctx context.Context, tx *sql.Tx, epic domain.EntityUID, limit int, cursor, query string,
	page *EpicPage[T], scan func(*sql.Rows, *T, *int) (string, error), extra ...any) error {
	args := append([]any{epic.String(), epic.Project}, extra...)
	items := epicSources + ", items AS (" + query + ")"
	rows, err := tx.QueryContext(ctx, items+`,
        counted AS (SELECT *,COUNT(*) OVER () AS total FROM items)
        SELECT * FROM counted WHERE uid>? ORDER BY uid LIMIT ?`, append(args, cursor, limit+1)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	page.Items = []T{}
	var last string
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = last
			break
		}
		var item T
		last, err = scan(rows, &item, &page.Total)
		if err != nil {
			return err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Items can disappear between requests. An empty continuation still needs
	// the current total, which cannot be read from a window with no result rows.
	if cursor != "" && len(page.Items) == 0 {
		return tx.QueryRowContext(ctx, items+" SELECT COUNT(*) FROM items", args...).Scan(&page.Total)
	}
	return nil
}

func scanEpicItem(rows *sql.Rows, item *EpicItem, total *int) (string, error) {
	var sources string
	if err := rows.Scan(&item.UID, &item.Title, &item.Status, &item.Revision, &sources, total); err != nil {
		return "", err
	}
	return item.UID, json.Unmarshal([]byte(sources), &item.SourceUIDs)
}

func scanEpicArtifact(rows *sql.Rows, a *EpicArtifact, total *int) (string, error) {
	var sources string
	if err := rows.Scan(&a.UID, &a.OwnerUID, &a.Filename, &a.Caption, &a.MIMEType, &a.SizeBytes, &a.SHA256, &sources, total); err != nil {
		return "", err
	}
	return a.UID, json.Unmarshal([]byte(sources), &a.SourceUIDs)
}

func scanEpicAlias(rows *sql.Rows, a *EntityAlias, total *int) (string, error) {
	var key string
	err := rows.Scan(&key, &a.Project, &a.ScopeSource, &a.NormalizedPath, &a.Raw, &a.Kind, &a.RegisteredBy, &a.TargetUID, total)
	return key, err
}

func scanEpicIncomingLink(rows *sql.Rows, l *ResolvedLink, total *int) (string, error) {
	var key string
	err := rows.Scan(&key, &l.SourceUID, &l.TargetUID, &l.LinkType, &l.Title, &l.Status, &l.Type, &l.Broken, total)
	return key, err
}

func (d *DB) GetEpicContext(ctx context.Context, opts EpicContextOptions) (*EpicContext, error) {
	uid, err := domain.NewEntityUID(opts.ProjectID, domain.EntityTypeEpic, opts.EpicID)
	if err != nil {
		return nil, err
	}
	if err := opts.Cursors.validate(); err != nil {
		return nil, err
	}
	tickets := memberItems
	var ticketArgs []any
	if opts.TicketStatus != "" {
		if !opts.TicketStatus.IsValid() {
			return nil, domain.NewValidationError("ticket_status", "invalid_status", "expected a ticket status")
		}
		// Only filter the ticket page. Progress and related materials cover the whole epic.
		tickets += " WHERE status=?3"
		ticketArgs = []any{opts.TicketStatus}
	}
	limit := normalizeLimit(opts.Limit, defaultListLimit, maxListLimit)
	var result EpicContext
	err = d.WithTx(ctx, func(tx *sql.Tx) error {
		summaries, err := epicSummaries(ctx, tx, uid.Project, epicSummaryFilter{uid: uid.String()})
		if err != nil {
			return err
		}
		if len(summaries) == 0 {
			return domain.NewNotFoundError(uid.String(), "")
		}
		result.Epic = summaries[0]
		if err := tx.QueryRowContext(ctx, "SELECT body_md FROM entities WHERE uid=?", uid.String()).Scan(&result.Body); err != nil {
			return err
		}
		result.Goal, result.CompletionCriteria = markdown.EpicDescription(result.Body)
		c := opts.Cursors
		for _, list := range []struct {
			page          *EpicPage[EpicItem]
			cursor, query string
			extra         []any
		}{
			{&result.Tickets, c.Tickets, tickets, ticketArgs},
			{&result.BlockingTickets, c.BlockingTickets, memberItems + " WHERE status NOT IN ('done','canceled')", nil},
			{&result.Dependencies, c.Dependencies, dependencyItems, nil},
			{&result.Docs, c.Docs, materialItems, []any{domain.EntityTypeDoc}},
			{&result.ADRs, c.ADRs, materialItems, []any{domain.EntityTypeADR}},
		} {
			if err := readEpicPage(ctx, tx, uid, limit, list.cursor, list.query, list.page, scanEpicItem, list.extra...); err != nil {
				return err
			}
		}
		if err := readEpicPage(ctx, tx, uid, limit, c.Aliases, aliasItems, &result.Aliases, scanEpicAlias); err != nil {
			return err
		}
		if err := readEpicPage(ctx, tx, uid, limit, c.IncomingLinks, incomingItems, &result.IncomingLinks, scanEpicIncomingLink); err != nil {
			return err
		}
		return readEpicPage(ctx, tx, uid, limit, c.Artifacts, artifactItems, &result.Artifacts, scanEpicArtifact)
	})
	if err != nil {
		return nil, fmt.Errorf("load epic context for %s: %w", uid, err)
	}
	return &result, nil
}
