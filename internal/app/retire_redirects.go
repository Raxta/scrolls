package app

import (
	"context"
	"slices"
	"strings"

	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// If a page stays active, run the resolver again with its paths and outgoing
// links present. Only the final set can be committed together.
func previewRedirects(ctx context.Context, db *sqlite.DB, req RetireDocsRequest, old *fsrepo.AliasRegistry, docs []RetireDocPlan) ([]byte, error) {
	for {
		reg := *old
		reg.Aliases = slices.Clone(old.Aliases)
		targets := map[string]string{}
		keys := map[sqlite.RedirectAddress]string{}
		blocked := map[string]string{}
		for _, p := range docs {
			if len(p.Blockers) > 0 {
				continue
			}
			targets[p.DocUID] = p.target()
		}
		if len(targets) == 0 {
			return nil, nil
		}
		// Retarget each alias within its existing namespace. A scoped history
		// must not become a fallback for every source in the project.
		existing := map[sqlite.RedirectAddress]string{}
		for i := range reg.Aliases {
			a := &reg.Aliases[i]
			key := sqlite.RedirectAddress{Scope: a.ScopeSource, Path: a.NormalizedPath}
			if dest := targets[a.Target]; dest != "" {
				keys[key] = a.Target
				a.Target = dest
				a.RegisteredBy = req.Caller.Actor
			}
			existing[key] = a.Target
		}
		for _, p := range docs {
			if targets[p.DocUID] == "" {
				continue
			}
			id := strings.TrimPrefix(p.DocUID, req.ProjectID+":doc:")
			var sourceAddress string
			if p.SourcePath != nil {
				sourceAddress = sourcePathEscaper.Replace(*p.SourcePath)
			}
			for _, raw := range p.Addresses {
				scope := "*"
				if raw != p.OldURI && raw != id && raw != id+".md" {
					if raw != sourceAddress {
						continue // Already handled by the existing registry.
					}
					if p.ExternalSource != nil {
						scope = *p.ExternalSource
					}
				}
				normalized, err := fsrepo.NormalizeAliasAddress(raw)
				if err != nil {
					blocked[p.DocUID] = "invalid_address"
					continue
				}
				key := sqlite.RedirectAddress{Scope: scope, Path: normalized}
				if other := keys[key]; other != "" && other != p.DocUID {
					blocked[p.DocUID], blocked[other] = "alias_conflict", "alias_conflict"
				}
				keys[key] = p.DocUID
				if dest := existing[key]; dest != "" {
					if dest != p.target() {
						blocked[p.DocUID] = "alias_conflict"
					}
					continue
				}
				reg.Aliases = append(reg.Aliases, fsrepo.Alias{NormalizedPath: normalized, Raw: raw, ScopeSource: scope, Kind: "retired_doc", RegisteredBy: req.Caller.Actor, Target: p.target()})
				existing[key] = p.target()
			}
		}
		if len(blocked) == 0 {
			var err error
			blocked, err = db.PreviewRetirement(ctx, req.ProjectID, &reg, targets, keys)
			if err != nil {
				return nil, err
			}
		}
		if len(blocked) == 0 {
			return fsrepo.MarshalAliases(&reg)
		}
		for i := range docs {
			docs[i].block(blocked[docs[i].DocUID])
		}
	}
}
