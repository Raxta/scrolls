package app

import (
	"context"
	"path"
	"reflect"
	"slices"
	"strings"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// Registry addresses are URL-decoded once. A source path is literal.
var sourcePathEscaper = strings.NewReplacer("%", "%25", "#", "%23")

type ListAliasesRequest struct {
	ProjectID      string `json:"project"`
	ExternalSource string `json:"external_source,omitempty"`
	Prefix         string `json:"prefix,omitempty"`
	Path           string `json:"path,omitempty"`
	TargetUID      string `json:"target_uid,omitempty"`
}

type Alias struct {
	ScopeSource    string `json:"scope_source"`
	Raw            string `json:"raw"`
	NormalizedPath string `json:"normalized_path"`
	Kind           string `json:"kind"`
	RegisteredBy   string `json:"registered_by"`
	TargetUID      string `json:"target_uid,omitempty"`
	ViewURI        string `json:"view_uri,omitempty"`
}

type ListAliasesResult struct {
	Revision string        `json:"revision"`
	Aliases  []Alias       `json:"aliases"`
	Views    []fsrepo.View `json:"views,omitempty"`
}

func (s *AppService) ListAliases(ctx context.Context, req ListAliasesRequest) (*ListAliasesResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, _, err := s.repo.ReadProject(req.ProjectID); err != nil {
		return nil, err
	}
	reg, _, err := s.repo.ReadAliases(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if req.Path != "" {
		req.Path, err = fsrepo.NormalizeAliasAddress(req.Path)
		if err != nil {
			return nil, err
		}
	}
	if req.TargetUID != "" {
		if _, err := domain.ParseEntityUID(req.TargetUID); err != nil {
			return nil, err
		}
	}
	out := &ListAliasesResult{Revision: reg.Revision, Aliases: []Alias{}, Views: reg.Views}
	for _, a := range reg.Aliases {
		if req.ExternalSource != "" && req.ExternalSource != a.ScopeSource ||
			req.Path != "" && req.Path != a.NormalizedPath ||
			!strings.HasPrefix(a.NormalizedPath, req.Prefix) ||
			req.TargetUID != "" && req.TargetUID != a.Target {
			continue
		}
		row := Alias{ScopeSource: a.ScopeSource, Raw: a.Raw, NormalizedPath: a.NormalizedPath, Kind: a.Kind, RegisteredBy: a.RegisteredBy}
		if strings.HasPrefix(a.Target, "scrolls://") {
			row.ViewURI = a.Target
		} else {
			row.TargetUID = a.Target
		}
		out.Aliases = append(out.Aliases, row)
	}
	return out, nil
}

type AliasChange struct {
	Action            string `json:"action,omitempty" jsonschema:"add (default), replace or remove"`
	Raw               string `json:"raw"`
	Kind              string `json:"kind,omitempty"`
	ScopeSource       string `json:"scope_source,omitempty" jsonschema:"External source or * for all sources (default)"`
	TargetUID         string `json:"target_uid,omitempty"`
	ViewURI           string `json:"view_uri,omitempty"`
	PreviousTargetUID string `json:"previous_target_uid,omitempty"`
	PreviousViewURI   string `json:"previous_view_uri,omitempty"`
}

type RegisterAliasesRequest struct {
	domain.ProjectMaintenanceOptions
	Caller           Caller        `json:"-"`
	ProjectID        string        `json:"project"`
	ExpectedRevision string        `json:"expected_revision"`
	Aliases          []AliasChange `json:"aliases,omitempty"`
	Views            []fsrepo.View `json:"views,omitempty"`
	DryRun           bool          `json:"dry_run,omitempty"`
}

type RegisterAliasesResult struct {
	Revision         string              `json:"revision"`
	PreviousRevision string              `json:"previous_revision"`
	Changed          bool                `json:"changed"`
	IncomingLinks    []sqlite.LinkChange `json:"incoming_links"`
}

func aliasTarget(uid, view string) (string, error) {
	if uid != "" && view == "" {
		if _, err := domain.ParseEntityUID(uid); err != nil {
			return "", err
		}
		return uid, nil
	}
	if uid == "" && view != "" {
		if a, err := markdown.ParseScrollsURI(view); err == nil && a.ViewID != "" {
			return view, nil
		}
	}
	return "", domain.NewValidationError("aliases", "invalid_target", "provide one target UID or view URI")
}

func mergeAliases(reg *fsrepo.AliasRegistry, req RegisterAliasesRequest) ([]string, error) {
	type key struct{ scope, path string }
	index := make(map[key]int)
	for i, a := range reg.Aliases {
		index[key{a.ScopeSource, a.NormalizedPath}] = i
	}
	seen := make(map[key]bool)
	var targets []string
	for _, op := range req.Aliases {
		normalized, err := fsrepo.NormalizeAliasAddress(op.Raw)
		if err != nil {
			return nil, err
		}
		if op.ScopeSource == "" {
			op.ScopeSource = "*"
		}
		k := key{op.ScopeSource, normalized}
		i, exists := index[k]
		conflict := func(msg string) error {
			return domain.NewError(domain.ErrCodeConflict, msg, map[string]any{"reason": "alias_conflict", "raw": op.Raw})
		}
		if seen[k] {
			return nil, conflict("duplicate alias address in batch")
		}
		seen[k] = true
		if op.Action == "" {
			op.Action = "add"
		}
		if op.Action != "add" && op.Action != "replace" && op.Action != "remove" {
			return nil, domain.NewValidationError("action", "invalid_action", "expected add, replace or remove")
		}
		previous := op.PreviousTargetUID != "" || op.PreviousViewURI != ""
		if previous {
			target, err := aliasTarget(op.PreviousTargetUID, op.PreviousViewURI)
			if err != nil {
				return nil, err
			}
			if !exists || reg.Aliases[i].Target != target {
				return nil, conflict("previous target does not match")
			}
		}
		if op.Action == "remove" {
			if op.TargetUID != "" || op.ViewURI != "" {
				return nil, domain.NewValidationError("aliases", "invalid_removal", "remove does not take a new target")
			}
			if exists {
				targets = append(targets, reg.Aliases[i].Target)
				reg.Aliases[i].Target = ""
			}
			continue
		}
		target, err := aliasTarget(op.TargetUID, op.ViewURI)
		if err != nil {
			return nil, err
		}
		if exists && reg.Aliases[i].Target == target {
			continue
		}
		if exists && !previous || op.Action == "replace" && !exists {
			return nil, conflict("replacement requires the current target")
		}
		if op.Kind == "" {
			op.Kind = "path"
		}
		entry := fsrepo.Alias{ScopeSource: k.scope, NormalizedPath: k.path, Raw: op.Raw, Kind: op.Kind, RegisteredBy: req.Caller.Actor, Target: target}
		if exists {
			targets = append(targets, reg.Aliases[i].Target)
			reg.Aliases[i] = entry
		} else {
			reg.Aliases = append(reg.Aliases, entry)
		}
		targets = append(targets, target)
	}
	reg.Aliases = slices.DeleteFunc(reg.Aliases, func(a fsrepo.Alias) bool { return a.Target == "" })
	viewIDs := make(map[string]bool)
	for _, v := range req.Views {
		if viewIDs[v.ViewID] {
			return nil, domain.NewValidationError("views", "duplicate_id", "duplicate view_id in batch")
		}
		viewIDs[v.ViewID] = true
		i := slices.IndexFunc(reg.Views, func(old fsrepo.View) bool { return old.ViewID == v.ViewID })
		if i < 0 {
			reg.Views = append(reg.Views, v)
		} else {
			if reflect.DeepEqual(reg.Views[i], v) {
				continue
			}
			reg.Views[i] = v
		}
		targets = append(targets, v.URI(req.ProjectID))
	}
	return targets, nil
}

func (s *AppService) RegisterAliases(ctx context.Context, req RegisterAliasesRequest) (*RegisterAliasesResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if _, err := s.projectForWrite(req.Caller, req.ProjectID, domain.ActionRegisterAliases, req.ProjectMaintenanceOptions); err != nil {
		return nil, err
	}
	reg, original, err := s.repo.ReadAliases(req.ProjectID)
	if err != nil {
		return nil, err
	}
	uid := req.ProjectID + ":project:" + req.ProjectID
	if req.ExpectedRevision != reg.Revision {
		return nil, domain.NewConflictError(uid, reg.Revision, "alias registry revision changed")
	}
	if len(req.Aliases)+len(req.Views) == 0 {
		return nil, domain.NewValidationError("aliases", "empty", "provide aliases or views")
	}
	targets, err := mergeAliases(reg, req)
	if err != nil {
		return nil, err
	}
	result := &RegisterAliasesResult{Revision: reg.Revision, PreviousRevision: reg.Revision, Changed: len(targets) > 0, IncomingLinks: []sqlite.LinkChange{}}
	if !result.Changed {
		return result, nil
	}
	data, err := fsrepo.MarshalAliases(reg)
	if de, ok := domain.AsDomainError(err); ok && de.Details["reason"] == "alias_chain" {
		return nil, domain.NewError(domain.ErrCodeConflict, de.Message, map[string]any{"reason": "alias_conflict"})
	}
	if err != nil {
		return nil, err
	}
	reg.Revision = markdown.ComputeRevision(data)
	result.Revision = reg.Revision
	if req.DryRun {
		result.IncomingLinks, err = s.indexer.ApplyAliases(ctx, req.ProjectID, reg, nil)
		if err != nil {
			return nil, err
		}
		return result, nil
	}

	details := map[string]any{"aliases": len(req.Aliases), "views": len(req.Views)}
	event := domain.AuditEvent{Actor: req.Caller.Actor, Role: req.Caller.Role, RunID: req.Caller.RunID, Action: "aliases.register", EntityUID: uid, PrevRev: result.PreviousRevision, NewRev: reg.Revision, Details: details}
	if req.Maintenance {
		var mirrorFailed bool
		result.IncomingLinks, err = s.indexer.ApplyArchivedAliases(ctx, req.ProjectID, reg, func(links []sqlite.LinkChange) error {
			uids := append(targets, uid)
			for _, v := range req.Views {
				uids = append(uids, v.UIDs...)
				if v.Filter != nil {
					uids = append(uids, v.Filter.OwnerUID, v.Filter.SourceUID)
				}
			}
			for _, link := range links {
				uids = append(uids, link.SourceUID)
			}
			details["affected_links"] = len(links)
			addMaintenanceDetails(details, req.ProjectMaintenanceOptions, uids)
			return s.repo.CommitAliases(req.ProjectID, original, data, func() error {
				event.Timestamp = s.now()
				written, err := s.auditLog.Log(context.WithoutCancel(ctx), event)
				if err != nil && written.ID == 0 {
					return domain.NewPreconditionFailedError("audit_failed", nil, "could not record alias maintenance")
				}
				if err != nil {
					mirrorFailed = true
					s.indexer.MarkDirty(path.Join(fsrepo.DirAudit, audit.FileEvents))
				}
				return nil
			})
		})
		if err == nil && mirrorFailed {
			return nil, domain.NewIndexDirtyError(reg.Revision, "alias registry and audit saved but audit indexing failed")
		}
	} else {
		var written string
		result.IncomingLinks, err = s.indexer.ApplyAliases(ctx, req.ProjectID, reg, func() error {
			_, rel, err := s.repo.WriteAliases(req.ProjectID, reg)
			if err == nil {
				written = rel
			}
			return err
		})
		if written != "" {
			details["affected_links"] = len(result.IncomingLinks)
			s.recordAudit(ctx, event)
			if err != nil {
				s.indexer.MarkDirty(written)
				return nil, domain.NewIndexDirtyError(reg.Revision, "alias registry saved but link indexing failed")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	s.publishEvent(audit.Event{Type: audit.EventEntityUpdated, Project: req.ProjectID, EntityUID: uid, Actor: req.Caller.Actor, RunID: req.Caller.RunID, Payload: details})
	return result, nil
}

type ResolveLinksRequest struct {
	ProjectID string               `json:"project"`
	SourceUID string               `json:"source_uid,omitempty"`
	Links     []sqlite.LinkAddress `json:"links"`
}

type ResolveLinksResult struct {
	Results []sqlite.LinkOccurrence `json:"results"`
}

func (s *AppService) ResolveLinks(ctx context.Context, req ResolveLinksRequest) (*ResolveLinksResult, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	return s.resolveLinks(ctx, req)
}

func (s *AppService) resolveLinks(ctx context.Context, req ResolveLinksRequest) (*ResolveLinksResult, error) {
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	if req.SourceUID == "" {
		req.SourceUID = req.ProjectID + ":project:" + req.ProjectID
	}
	source, err := domain.ParseEntityUID(req.SourceUID)
	if err != nil {
		return nil, err
	}
	if source.Project != req.ProjectID {
		return nil, domain.NewValidationError("source_uid", "wrong_project", "source must belong to the selected project")
	}
	if len(req.Links) == 0 {
		return nil, domain.NewValidationError("links", "empty", "provide at least one link")
	}
	results, err := s.db.ResolveLinks(ctx, req.ProjectID, req.SourceUID, req.Links)
	if err != nil {
		return nil, err
	}
	return &ResolveLinksResult{Results: results}, nil
}

type ReindexLinksResult struct {
	Before sqlite.GraphCounts `json:"before"`
	After  sqlite.GraphCounts `json:"after"`
}

func (s *AppService) ReindexLinks(ctx context.Context, caller Caller, project string) (*ReindexLinksResult, error) {
	if err := domain.CheckRolePermission(caller.Role, domain.ActionReindexLinks); err != nil {
		return nil, err
	}
	if err := caller.Validate(); err != nil {
		return nil, err
	}
	if project != "" {
		if _, _, err := s.repo.ReadProject(project); err != nil {
			return nil, err
		}
	}
	before, err := s.db.GraphCounts(ctx, project)
	if err != nil {
		return nil, err
	}
	// Sources in other projects can refer to any changed target.
	if _, err := s.FullReindex(ctx, caller); err != nil {
		return nil, err
	}
	after, err := s.db.GraphCounts(ctx, project)
	if err != nil {
		return nil, err
	}
	return &ReindexLinksResult{Before: before, After: after}, nil
}
