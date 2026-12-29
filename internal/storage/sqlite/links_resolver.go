package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

type address struct{ project, scope, key string }
type aliasTarget struct{ target, reason string }
type headingKey struct{ uid, slug string }

type linkResolver struct {
	sourceBases map[string]string
	workspaces  map[string]*workspace
	prefixes    map[string]string
	// A present key with a non-empty reason identifies an unavailable artifact.
	targets                       map[string]string
	headings                      map[headingKey]bool
	htmlArtifacts                 map[string]bool
	aliases                       map[address]aliasTarget
	changedAliases                []address
	paths, files, stems, external map[address][]string
}

func canonicalURI(uid domain.EntityUID) string {
	base := "scrolls://projects/" + uid.Project
	switch uid.Type {
	case domain.EntityTypeProject:
		return base
	case domain.EntityTypeDoc:
		return base + "/" + uid.LocalID
	case domain.EntityTypeADR:
		return base + "/adr/" + uid.LocalID
	default:
		return base + "/" + string(uid.Type) + "s/" + uid.LocalID
	}
}

func (r *linkResolver) addPath(a address, target string, artifact bool) {
	if a.key == "" {
		return
	}
	if artifact {
		r.files[a] = append(r.files[a], target)
	} else {
		r.paths[a] = append(r.paths[a], target)
	}
	r.addStem(a, target)
}

func (r *linkResolver) addStem(a address, target string) {
	ext := path.Ext(a.key)
	if ext != "" {
		a.key = strings.TrimSuffix(a.key, ext)
		r.stems[a] = append(r.stems[a], target)
	}
}

func (r *linkResolver) addEntity(uid, project, typ, scope, ext, file, source string) {
	r.targets[uid] = ""
	r.addPath(address{project, "*", strings.TrimPrefix(file, "projects/"+project+"/")}, uid, false)
	if scope == "" {
		scope = "*"
	}
	r.addPath(address{project, scope, source}, uid, false)
	if ext != "" {
		key := address{project, scope, typ + ":" + ext}
		r.external[key] = append(r.external[key], uid)
		key.scope = "" // An unscoped source can use a unique project-wide match.
		r.external[key] = append(r.external[key], uid)
	}
}

// A proposed registry replaces only its project's aliases in memory. Reads and
// previews must not write validation results back to the working index.
func loadLinkResolver(ctx context.Context, tx *sql.Tx, projectID string, proposed *fsrepo.AliasRegistry) (*linkResolver, error) {
	return loadPlannedResolver(ctx, tx, projectID, proposed, nil)
}

func loadPlannedResolver(ctx context.Context, tx *sql.Tx, projectID string, proposed *fsrepo.AliasRegistry, overlay map[string]EntityRecord) (*linkResolver, error) {
	r := &linkResolver{
		htmlArtifacts: make(map[string]bool),
		sourceBases:   make(map[string]string),
		workspaces:    make(map[string]*workspace),
		prefixes:      make(map[string]string),
		targets:       make(map[string]string), headings: make(map[headingKey]bool), aliases: make(map[address]aliasTarget),
		paths: make(map[address][]string), files: make(map[address][]string), stems: make(map[address][]string), external: make(map[address][]string),
	}
	rows, err := tx.QueryContext(ctx, `SELECT uid,project_id,type,COALESCE(external_source,''),COALESCE(external_id,''),
		file_path,COALESCE(json_extract(frontmatter_json,'$.source_path'),''),
		COALESCE(json_extract(frontmatter_json,'$.workspace_root'),''),
		COALESCE(json_extract(frontmatter_json,'$.prefix'),'') FROM entities`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid, project, typ, scope, ext, file, source, root, prefix string
		if err := rows.Scan(&uid, &project, &typ, &scope, &ext, &file, &source, &root, &prefix); err != nil {
			return nil, err
		}
		if _, replaced := overlay[uid]; !replaced {
			r.addEntity(uid, project, typ, scope, ext, file, source)
			if typ == string(domain.EntityTypeProject) {
				r.prefixes[project] = prefix
				r.workspaces[project] = newWorkspace(root)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for uid, rec := range overlay {
		var fm struct {
			SourcePath    string `json:"source_path"`
			WorkspaceRoot string `json:"workspace_root"`
			Prefix        string `json:"prefix"`
		}
		if err := json.Unmarshal([]byte(rec.FrontmatterJSON), &fm); err != nil {
			return nil, err
		}
		r.addEntity(uid, rec.ProjectID, string(rec.Type), rec.ExternalSource, rec.ExternalID, rec.FilePath, fm.SourcePath)
		if rec.Type == domain.EntityTypeProject {
			r.prefixes[rec.ProjectID] = fm.Prefix
			r.workspaces[rec.ProjectID] = newWorkspace(fm.WorkspaceRoot)
		}
		for _, h := range rec.headings {
			r.headings[headingKey{uid, h.Slug}] = true
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT entity_uid,slug FROM entity_headings
		UNION ALL SELECT artifact_uid,pointer FROM artifact_definitions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h headingKey
		if err := rows.Scan(&h.uid, &h.slug); err != nil {
			return nil, err
		}
		if _, replaced := overlay[h.uid]; !replaced {
			r.headings[h] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT project_id,artifact_id,rel_source,'',mime_type FROM ticket_artifacts
		UNION ALL SELECT project_id,artifact_id,rel_source,reason,'' FROM artifact_issues`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var project, id, rel, reason, mimeType string
		if err := rows.Scan(&project, &id, &rel, &reason, &mimeType); err != nil {
			return nil, err
		}
		uid := project + ":artifact:" + id
		if mimeType == "text/html" {
			r.htmlArtifacts[uid] = true
		}
		r.targets[uid] = reason
		r.addPath(address{project, "*", normalizeRelPath(rel)}, uid, true)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT uri,definition_json FROM project_views WHERE project_id<>?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uri, definition string
		if err := rows.Scan(&uri, &definition); err != nil {
			return nil, err
		}
		var v fsrepo.View
		if err := json.Unmarshal([]byte(definition), &v); err != nil {
			return nil, err
		}
		r.targets[uri] = r.viewReason(v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if proposed != nil {
		for _, v := range proposed.Views {
			r.targets[v.URI(projectID)] = r.viewReason(v)
		}
		for _, a := range proposed.Aliases {
			r.addAlias(address{projectID, a.ScopeSource, a.NormalizedPath}, a.Target, "", a.Kind)
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT project_id,scope_source,normalized_path,COALESCE(target_uid,view_uri),reason,kind FROM project_aliases WHERE project_id<>?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var a address
		var target, previous, kind string
		if err := rows.Scan(&a.project, &a.scope, &a.key, &target, &previous, &kind); err != nil {
			return nil, err
		}
		r.addAlias(a, target, previous, kind)
	}
	return r, rows.Err()
}

func (r *linkResolver) viewReason(v fsrepo.View) string {
	for _, uid := range v.UIDs {
		if reason := r.targetReason(uid); reason != "" {
			return reason
		}
	}
	if v.Filter != nil {
		for _, uid := range []string{v.Filter.OwnerUID, v.Filter.SourceUID} {
			if uid != "" {
				if reason := r.targetReason(uid); reason != "" {
					return reason
				}
			}
		}
	}
	return ""
}

func (r *linkResolver) addAlias(a address, target, previous, kind string) {
	// Older registries can point at a group of files with the same stem.
	if _, defined := r.targets[target]; !defined && strings.HasPrefix(target, "scrolls://projects/"+a.project+"/views/") {
		for file, uids := range r.files {
			if file.project == a.project && strings.TrimSuffix(file.key, path.Ext(file.key)) == a.key && slices.ContainsFunc(uids, func(uid string) bool { return r.targetReason(uid) == "" }) {
				r.targets[target] = ""
				break
			}
		}
	}
	reason := r.targetReason(target)
	if _, exists := r.targets[a.key]; exists && a.key != target {
		reason = "alias_conflict"
	}
	for _, scope := range scopes(a.scope) {
		for _, uid := range r.paths[address{a.project, scope, a.key}] {
			if uid != target {
				reason = "alias_conflict"
			}
		}
	}
	r.aliases[a] = aliasTarget{target, reason}
	if reason == "" {
		r.addStem(a, target)
		if kind == "source_path" && strings.HasPrefix(target, a.project+":adr:") {
			r.sourceBases[target] = a.key
		}
	}
	if reason != previous {
		r.changedAliases = append(r.changedAliases, a)
	}
}

func (r *linkResolver) updateAliases(ctx context.Context, tx *sql.Tx) error {
	for _, a := range r.changedAliases {
		if _, err := tx.ExecContext(ctx, `UPDATE project_aliases SET reason=? WHERE project_id=? AND scope_source=? AND normalized_path=?`,
			r.aliases[a].reason, a.project, a.scope, a.key); err != nil {
			return err
		}
	}
	return nil
}

func (r *linkResolver) targetReason(target string) string {
	if reason, ok := r.targets[target]; ok {
		return reason
	}
	return "missing_target"
}

type resolution struct {
	uid, uri, by, reason, severity, candidates string
	broken                                     bool
}

func failure(reason string) resolution {
	return resolution{reason: reason, severity: "error", broken: true}
}

func (r *linkResolver) target(key, by, fragment string) resolution {
	var result resolution
	if reason := r.targetReason(key); reason != "" {
		result = failure(reason)
	} else if fragment != "" && !r.htmlArtifacts[key] && !r.headings[headingKey{key, fragment}] {
		result = failure("missing_fragment")
	}
	result.by = by
	if strings.HasPrefix(key, "scrolls://") {
		result.uri = key
	} else {
		result.uid = key
		if uid, err := domain.ParseEntityUID(key); err == nil {
			result.uri = canonicalURI(uid)
		}
	}
	return result
}

func (r *linkResolver) choose(matches []string, by, fragment string) resolution {
	if len(matches) > 1 {
		matches = slices.Clone(matches)
		slices.Sort(matches)
		matches = slices.Compact(matches)
	}
	if len(matches) == 1 {
		return r.target(matches[0], by, fragment)
	}
	result := failure("ambiguous_target")
	raw, _ := json.Marshal(matches)
	result.candidates = string(raw)
	return result
}

func scopes(scope string) []string {
	if scope == "" || scope == "*" {
		return []string{"*"}
	}
	return []string{scope, "*"}
}

func (r *linkResolver) alias(a address, fragment string) (resolution, bool) {
	entry, ok := r.aliases[a]
	if !ok {
		return resolution{}, false
	}
	if entry.reason == "alias_conflict" {
		return failure(entry.reason), true
	}
	return r.target(entry.target, "alias", fragment), true
}

func (r *linkResolver) resolvePath(project, scope string, in linkInput) resolution {
	var stems []string
	for _, s := range scopes(scope) {
		a := address{project, s, in.key}
		if result, ok := r.alias(a, in.fragment); ok {
			return result
		}
		if matches := r.paths[a]; len(matches) > 0 {
			return r.choose(matches, "source_path", in.fragment)
		}
		if path.Ext(in.key) == "" {
			stems = append(stems, r.stems[a]...)
		}
	}
	if matches := r.files[address{project, "*", in.key}]; len(matches) > 0 {
		return r.choose(matches, "rel_source", in.fragment)
	}
	if len(stems) > 0 {
		return r.choose(stems, "stem", in.fragment)
	}
	// Only indexed targets have verifiable fragments. Never shadow a missing
	// blob, an ambiguous alias or a missing heading with a local file.
	if in.fragment == "" && r.workspaces[project].contains(in.key) {
		return resolution{by: "workspace"}
	}
	if in.kind == markdown.LinkPath || in.kind == markdown.LinkInlinePath {
		return resolution{reason: "unresolved_hint", severity: hintSeverity(in)}
	}
	return failure("missing_target")
}

// Only an identifiable Scrolls address warrants a warning. A bare directory
// or a command example such as ./tool in docs/ is not a document reference.
func hintSeverity(in linkInput) string {
	if in.fragment != "" || in.key == "project.md" {
		return "warning"
	}
	raw := strings.ReplaceAll(strings.Trim(in.raw, "`"), `\`, "/")
	if name, ok := strings.CutPrefix(raw, "./"); ok && !strings.Contains(name, "/") && path.Ext(name) == "" {
		return "info"
	}
	dir, _, nested := strings.Cut(in.key, "/")
	if nested && (dir == "docs" || dir == "tickets" || dir == "adr" || dir == "epics") {
		return "warning"
	}
	return "info"
}

// Immutable ADRs can acquire a source directory through the registry after
// their Markdown occurrences were indexed. Reparse only relative destinations.
func (r *linkResolver) withSourceBase(uid string, in linkInput) linkInput {
	base := r.sourceBases[uid]
	if base == "" || in.relation != domain.LinkTypeMentions || (in.lookup != "path" && in.lookup != "invalid_path") {
		return in
	}
	links := markdown.ExtractLinks(in.raw, base)
	if len(links) == 1 {
		parsed := mentionInput(uid, "", links[0])
		in.lookup, in.key, in.fragment = parsed.lookup, parsed.key, parsed.fragment
	}
	return in
}

func (r *linkResolver) resolve(project, scope string, in linkInput) resolution {
	switch in.lookup {
	case "external":
		return resolution{by: "external", uri: in.key}
	case "unresolved_hint":
		return resolution{reason: in.lookup, severity: "info"}
	case "invalid_path":
		if in.kind == markdown.LinkInlinePath && markdown.IsLocalCodePath(in.key) {
			return resolution{}
		}
		return failure(in.lookup)
	case "duplicate_dependency":
		return failure(in.lookup)
	case "path":
		return r.resolvePath(project, scope, in)
	case "artifact_id", "self", "view":
		return r.target(in.key, in.lookup, in.fragment)
	}
	uid, err := domain.ParseEntityUID(in.key)
	if err != nil {
		return failure("invalid_path")
	}
	// An alias must never move tickets or change the epic dependency graph.
	if uid.Type == domain.EntityTypeEpic && (in.relation == domain.LinkTypeBelongsToEpic || in.relation == domain.LinkTypeDependsOn) {
		return r.target(in.key, "canonical", in.fragment)
	}
	_, local := r.targets[in.key]
	if in.lookup == "short_id" {
		localPrefix := uid.Type != domain.EntityTypeTicket || strings.HasPrefix(uid.LocalID, r.prefixes[project]+"-")
		local = local && localPrefix
		matches := r.external[address{project, scope, string(uid.Type) + ":" + uid.LocalID}]
		// A scoped alias may disambiguate external IDs but cannot redirect
		// a canonical number or an unambiguous external reference.
		if !local && len(matches) != 1 {
			for _, s := range scopes(scope) {
				a, ok := r.alias(address{project, s, uid.LocalID}, in.fragment)
				if !ok {
					a, ok = r.alias(address{project, s, in.key}, in.fragment)
				}
				if ok {
					dest, err := domain.ParseEntityUID(a.uid)
					if err != nil || dest.Project != project || dest.Type != uid.Type || len(matches) > 1 && !slices.Contains(matches, a.uid) {
						return failure("alias_conflict")
					}
					return a
				}
			}
		}
		if len(matches) > 0 {
			if local {
				matches = append(slices.Clone(matches), in.key)
			}
			return r.choose(matches, "external_id", in.fragment)
		}
		if !localPrefix {
			// Keep the candidate for future aliases without reporting a link
			// or inventing a local ticket for an unrelated technical term.
			return resolution{}
		}
		return r.target(in.key, "local_id", in.fragment)
	}
	if !local {
		for _, s := range scopes(scope) {
			if a, ok := r.alias(address{uid.Project, s, in.key}, in.fragment); ok {
				if in.relation != domain.LinkTypeMentions {
					dest, err := domain.ParseEntityUID(a.uid)
					if err != nil || dest.Type != uid.Type || uid.Type == domain.EntityTypeEpic && dest.Project != project {
						return failure("alias_conflict")
					}
				}
				return a
			}
		}
	}
	return r.target(in.key, "canonical", in.fragment)
}

// A change to an alias, heading or external ID can affect a different project,
// even for a previously unresolved address. Compare cached lookups and only
// rewrite changed results and their source's aggregate edges in this transaction.
func resolveLinksInTx(ctx context.Context, tx *sql.Tx) error {
	r, err := loadLinkResolver(ctx, tx, "", nil)
	if err != nil {
		return fmt.Errorf("load link targets: %w", err)
	}
	return r.updateGraph(ctx, tx, true, nil)
}

func (r *linkResolver) updateGraph(ctx context.Context, tx *sql.Tx, write bool, impact *[]LinkChange) error {
	if write {
		if err := r.updateAliases(ctx, tx); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT o.source_uid,o.ordinal,e.project_id,COALESCE(e.external_source,''),
		o.lookup_kind,o.lookup_key,o.link_kind,o.link_type,o.fragment,o.raw_text,
		o.target_uid,o.canonical_uri,o.resolved_by,o.reason,o.severity,o.broken,o.candidates_json
		FROM link_occurrences o JOIN entities e ON e.uid=o.source_uid ORDER BY o.source_uid,o.ordinal`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type change struct {
		src     string
		ordinal int
		result  resolution
	}
	var changes []change
	for rows.Next() {
		var src, project, scope string
		var ordinal int
		var in linkInput
		var old resolution
		if err := rows.Scan(&src, &ordinal, &project, &scope, &in.lookup, &in.key, &in.kind, &in.relation, &in.fragment, &in.raw,
			&old.uid, &old.uri, &old.by, &old.reason, &old.severity, &old.broken, &old.candidates); err != nil {
			return err
		}
		in = r.withSourceBase(src, in)
		next := r.resolve(project, scope, in)
		if next.candidates == "" {
			next.candidates = "[]"
		}
		if next != old {
			if impact != nil {
				before, err := old.public()
				if err != nil {
					return err
				}
				after, err := next.public()
				if err != nil {
					return err
				}
				*impact = append(*impact, LinkChange{SourceUID: src, Ordinal: ordinal, Raw: in.raw, Before: before, After: after})
			}
			if write {
				changes = append(changes, change{src, ordinal, next})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(changes) == 0 {
		return nil
	}
	update, err := tx.PrepareContext(ctx, `UPDATE link_occurrences SET target_uid=?,canonical_uri=?,resolved_by=?,reason=?,severity=?,broken=?,candidates_json=?
		WHERE source_uid=? AND ordinal=?`)
	if err != nil {
		return err
	}
	defer update.Close()
	var sources []string
	for _, c := range changes {
		v := c.result
		if _, err := update.ExecContext(ctx, v.uid, v.uri, v.by, v.reason, v.severity, v.broken, v.candidates, c.src, c.ordinal); err != nil {
			return err
		}
		if len(sources) == 0 || sources[len(sources)-1] != c.src {
			sources = append(sources, c.src)
		}
	}
	// A view has no UID. A local fragment is validated but is not a backlink.
	keys, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM entity_links WHERE source_uid IN (SELECT value FROM json_each(?))`, string(keys)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO entity_links(source_uid,target_uid,link_type)
		SELECT DISTINCT source_uid,target_uid,link_type FROM link_occurrences
		WHERE source_uid IN (SELECT value FROM json_each(?)) AND target_uid <> ''
		AND (source_uid <> target_uid OR link_type <> 'mentions')`, string(keys))
	return err
}
