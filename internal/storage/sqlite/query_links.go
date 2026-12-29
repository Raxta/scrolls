package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

type LinkAddress struct {
	Raw  string            `json:"raw"`
	Kind markdown.LinkKind `json:"kind,omitempty"`
}

type LinkResult struct {
	TargetUID    string   `json:"target_uid,omitempty"`
	CanonicalURI string   `json:"canonical_uri,omitempty"`
	TargetType   string   `json:"target_type,omitempty"`
	ResolvedBy   string   `json:"resolved_by,omitempty"`
	Broken       bool     `json:"broken"`
	Reason       string   `json:"reason,omitempty"`
	Severity     string   `json:"severity,omitempty"`
	Candidates   []string `json:"candidates"`
}

type LinkChange struct {
	SourceUID string     `json:"source_uid"`
	Ordinal   int        `json:"ordinal"`
	Raw       string     `json:"raw"`
	Before    LinkResult `json:"before"`
	After     LinkResult `json:"after"`
}

type LinkOccurrence struct {
	LinkAddress
	LinkResult
	PathHint     string          `json:"path_hint,omitempty"`
	Fragment     string          `json:"fragment,omitempty"`
	Section      string          `json:"section,omitempty"`
	LinkType     domain.LinkType `json:"link_type,omitempty"`
	WorklogIndex int             `json:"worklog_idx"`
	Line         int             `json:"line,omitempty"`
	Column       int             `json:"col,omitempty"`
}

func (v resolution) public() (LinkResult, error) {
	out := LinkResult{TargetUID: v.uid, CanonicalURI: v.uri, ResolvedBy: v.by, Broken: v.broken, Reason: v.reason, Severity: v.severity, Candidates: []string{}}
	if v.candidates != "" && v.candidates != "[]" {
		if err := json.Unmarshal([]byte(v.candidates), &out.Candidates); err != nil {
			return LinkResult{}, err
		}
	}
	if v.uid != "" {
		_, rest, _ := strings.Cut(v.uid, ":")
		out.TargetType, _, _ = strings.Cut(rest, ":")
	} else if strings.HasPrefix(v.uri, "scrolls://") {
		out.TargetType = "view"
	} else if v.by == "workspace" {
		out.TargetType = "workspace"
	}
	return out, nil
}

func (d *DB) ResolveLinks(ctx context.Context, project, source string, links []LinkAddress) ([]LinkOccurrence, error) {
	results := make([]LinkOccurrence, 0, len(links))
	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		var scope, base, revision string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(external_source,''),COALESCE(json_extract(frontmatter_json,'$.source_path'),''),revision
  FROM entities WHERE project_id=? AND uid=?`, project, source).Scan(&scope, &base, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NewNotFoundError(source, "link source not found")
		}
		if err != nil {
			return err
		}
		r, err := loadLinkResolver(ctx, tx, "", nil)
		if err != nil {
			return err
		}
		if base == "" {
			base = r.sourceBases[source]
		}
		for _, l := range links {
			parsed := markdown.ParseLink(l.Raw, l.Kind, base)
			in := mentionInput(source, project, parsed)
			resolved := r.resolve(project, scope, in)
			if resolved == (resolution{}) {
				// Unlike the index, resolve_links returns one result per input.
				resolved = resolution{reason: "unresolved_hint", severity: "info"}
			}
			result, err := resolved.public()
			if err != nil {
				return err
			}
			occurrence := LinkOccurrence{LinkAddress: LinkAddress{l.Raw, parsed.Kind}, LinkResult: result, Fragment: in.fragment, WorklogIndex: -1}
			if result.Reason == "invalid_path" {
				occurrence.PathHint = markdown.InvalidPathHint(parsed.Kind, in.key, base, source, revision)
			}
			results = append(results, occurrence)
		}
		return nil
	})
	return results, err
}

// Immutable ADRs can have a verified source path registered outside frontmatter.
const pathHintSourceSQL = `CASE WHEN o.reason='invalid_path' AND o.lookup_kind='invalid_path' THEN
  COALESCE(json_extract(e.frontmatter_json,'$.source_path'),
    (SELECT normalized_path FROM project_aliases WHERE e.type='adr' AND project_id=e.project_id
      AND target_uid=e.uid AND kind='source_path' AND reason=''), '')
  ELSE '' END`

func (d *DB) linkOccurrences(ctx context.Context, uid string) ([]LinkOccurrence, error) {
	rows, err := d.sqlDB.QueryContext(ctx, `SELECT raw_text,link_kind,link_type,fragment,section,worklog_idx,line,col,
  target_uid,canonical_uri,resolved_by,broken,reason,severity,candidates_json,o.lookup_key,e.revision,`+pathHintSourceSQL+`
  FROM link_occurrences o JOIN entities e ON e.uid=o.source_uid
  WHERE source_uid=? AND (resolved_by<>'' OR reason<>'') ORDER BY ordinal`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []LinkOccurrence
	for rows.Next() {
		var l LinkOccurrence
		var v resolution
		var key, revision, base string
		if err := rows.Scan(&l.Raw, &l.Kind, &l.LinkType, &l.Fragment, &l.Section, &l.WorklogIndex, &l.Line, &l.Column,
			&v.uid, &v.uri, &v.by, &v.broken, &v.reason, &v.severity, &v.candidates, &key, &revision, &base); err != nil {
			return nil, err
		}
		l.LinkResult, err = v.public()
		if err != nil {
			return nil, err
		}
		if l.Reason == "invalid_path" {
			l.PathHint = markdown.InvalidPathHint(l.Kind, key, base, uid, revision)
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

type GraphCounts struct {
	Occurrences int `json:"occurrences"`
	Edges       int `json:"edges"`
	Errors      int `json:"errors"`
	Warnings    int `json:"warnings"`
	Info        int `json:"info"`
}

func (d *DB) GraphCounts(ctx context.Context, project string) (GraphCounts, error) {
	var counts GraphCounts
	err := d.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*),
 (SELECT COUNT(*) FROM entity_links l JOIN entities e ON e.uid=l.source_uid WHERE ?1='' OR e.project_id=?1),
 COUNT(*) FILTER(WHERE o.broken=1),COUNT(*) FILTER(WHERE o.severity='warning'),COUNT(*) FILTER(WHERE o.severity='info')
 FROM link_occurrences o JOIN entities e ON e.uid=o.source_uid
 WHERE (?1='' OR e.project_id=?1) AND (o.resolved_by<>'' OR o.reason<>'')`, project).Scan(&counts.Occurrences, &counts.Edges, &counts.Errors, &counts.Warnings, &counts.Info)
	return counts, err
}
