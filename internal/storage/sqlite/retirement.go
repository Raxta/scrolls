package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"path"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

type IncomingLink struct {
	SourceUID    string          `json:"source_uid"`
	Revision     string          `json:"revision"`
	Ordinal      int             `json:"ordinal"`
	Raw          string          `json:"raw"`
	Fragment     string          `json:"fragment,omitempty"`
	Relation     domain.LinkType `json:"link_type"`
	Line         int             `json:"line"`
	Section      string          `json:"section"`
	WorklogIndex int             `json:"worklog_idx"`
}

type RetirementInputs struct {
	Revisions      map[string]string
	ArtifactOwners map[string]string
	ArtifactIssues map[string]string
	Imported       map[string]string
	Incoming       map[string][]IncomingLink
	Outgoing       map[string][]LinkOccurrence
	Blocked        map[string]string
}

// RetirementInputs reads all source projects, including archived ones. The
// caller builds this index from disk so a stale live index cannot hide a link.
func (d *DB) RetirementInputs(ctx context.Context, project string) (*RetirementInputs, error) {
	out := &RetirementInputs{
		Revisions: map[string]string{}, Imported: map[string]string{}, Blocked: map[string]string{},
		Incoming: map[string][]IncomingLink{}, Outgoing: map[string][]LinkOccurrence{},
		ArtifactOwners: map[string]string{}, ArtifactIssues: map[string]string{},
	}
	rows, err := d.sqlDB.QueryContext(ctx, `SELECT uid,revision,'','' FROM entities
 UNION ALL SELECT uri,revision,'','' FROM project_views
 UNION ALL SELECT project_id||':artifact:'||artifact_id,sha256,ticket_uid,'' FROM ticket_artifacts
 UNION ALL SELECT project_id||':artifact:'||artifact_id,'','',reason FROM artifact_issues`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, rev, owner, reason string
		if err = rows.Scan(&uid, &rev, &owner, &reason); err != nil {
			return nil, err
		}
		if reason != "" {
			out.ArtifactIssues[uid] = reason
			continue
		}
		if owner != "" {
			out.ArtifactOwners[uid] = owner
		}
		out.Revisions[uid] = rev
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = d.sqlDB.QueryContext(ctx, `SELECT entity_uid,COALESCE(new_rev,'') FROM audit_events
 WHERE action='doc.create' AND json_extract(details_json,'$.batch')=1 AND role='harness' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, rev string
		if err = rows.Scan(&uid, &rev); err != nil {
			return nil, err
		}
		out.Imported[uid] = rev
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows, err = d.sqlDB.QueryContext(ctx, `SELECT o.target_uid,o.source_uid,e.revision,o.ordinal,o.raw_text,o.fragment,o.link_type,o.line,o.section,o.worklog_idx
 FROM link_occurrences o JOIN entities e ON e.uid=o.source_uid WHERE o.target_uid GLOB ? ORDER BY o.source_uid,o.ordinal`, project+":doc:*")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		var l IncomingLink
		if err = rows.Scan(&uid, &l.SourceUID, &l.Revision, &l.Ordinal, &l.Raw, &l.Fragment, &l.Relation, &l.Line, &l.Section, &l.WorklogIndex); err != nil {
			return nil, err
		}
		out.Incoming[uid] = append(out.Incoming[uid], l)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// An unresolved hint or a discarded ID candidate is still document text.
	rows, err = d.sqlDB.QueryContext(ctx, `SELECT source_uid,raw_text,canonical_uri,fragment,resolved_by,broken
 FROM link_occurrences WHERE source_uid GLOB ? AND section<>'frontmatter' AND (resolved_by<>'' OR broken=1)
 ORDER BY source_uid,ordinal`, project+":doc:*")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		var l LinkOccurrence
		if err = rows.Scan(&uid, &l.Raw, &l.CanonicalURI, &l.Fragment, &l.ResolvedBy, &l.Broken); err != nil {
			return nil, err
		}
		out.Outgoing[uid] = append(out.Outgoing[uid], l)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// A different registry cannot be rewritten by a single-project operation.
	rows, err = d.sqlDB.QueryContext(ctx, `SELECT target_uid,'' FROM project_aliases WHERE project_id<>? AND target_uid IS NOT NULL
 UNION ALL SELECT '',definition_json FROM project_views`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, definition string
		if err = rows.Scan(&uid, &definition); err != nil {
			return nil, err
		}
		if uid != "" {
			out.Blocked[uid] = "foreign_alias"
			continue
		}
		var v fsrepo.View
		if err = json.Unmarshal([]byte(definition), &v); err != nil {
			return nil, err
		}
		if v.Filter != nil {
			v.UIDs = append(v.UIDs, v.Filter.SourceUID, v.Filter.OwnerUID)
		}
		for _, id := range v.UIDs {
			out.Blocked[id] = "view_member"
		}
	}
	return out, rows.Err()
}

type RedirectAddress struct {
	Scope, Path string
}

// PreviewRetirement removes all candidate paths inside a disposable transaction
// before resolving the proposed registry. This includes typed links and anchors.
func (d *DB) PreviewRetirement(ctx context.Context, project string, reg *fsrepo.AliasRegistry, targets map[string]string, addresses map[RedirectAddress]string) (map[string]string, error) {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The resolver reads only entities and their cascading rows. FTS remains
	// untouched in this transaction, which always rolls back.
	keys, err := json.Marshal(targets)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM entities WHERE project_id=? AND type='doc'
		AND uid IN (SELECT key FROM json_each(?))`, project, string(keys)); err != nil {
		return nil, err
	}
	r, err := loadLinkResolver(ctx, tx, project, reg)
	if err != nil {
		return nil, err
	}
	blocked := map[string]string{}
	for _, a := range reg.Aliases {
		uid := addresses[RedirectAddress{Scope: a.ScopeSource, Path: a.NormalizedPath}]
		if uid == "" {
			continue
		}
		if err := r.checkAlias(project, a); err != nil || a.Target != targets[uid] {
			blocked[uid] = "alias_conflict"
		}
	}
	var changes []LinkChange
	if err = r.updateGraph(ctx, tx, false, &changes); err != nil {
		return nil, err
	}
	for _, ch := range changes {
		owner := ch.Before.TargetUID
		if dest, ok := targets[owner]; ok {
			if ch.After.Reason != "" {
				blocked[owner] = ch.After.Reason
			} else if ch.After.TargetUID != dest && ch.After.CanonicalURI != dest {
				blocked[owner] = "unexpected_target"
			}
		} else if ch.After.Broken || ch.Before.Reason == "" && (ch.Before.TargetUID != ch.After.TargetUID || ch.Before.CanonicalURI != ch.After.CanonicalURI) {
			for key := range targets {
				blocked[key] = "graph_conflict"
			}
		}
	}
	return blocked, nil
}

// RestorePreview reconstructs the old graph in the private planning index.
func (d *DB) RestorePreview(ctx context.Context, project string, reg *fsrepo.AliasRegistry, records []EntityRecord) error {
	if d.Path() != ":memory:" {
		return domain.NewValidationError("db", "invalid_preview", "restore preview requires an in-memory index")
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if err := bulkInsertEntitiesInTx(ctx, tx, records); err != nil {
			return err
		}
		if err := clearRegistry(ctx, tx, project, path.Join(fsrepo.DirProjects, project, "aliases.yaml")); err != nil {
			return err
		}
		if err := insertAliases(ctx, tx, project, reg); err != nil {
			return err
		}
		return resolveLinksInTx(ctx, tx)
	})
}
