package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path"
	"slices"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

type ImportLinkSummary struct {
	Total      int            `json:"total"`
	Resolved   int            `json:"resolved"`
	Unresolved int            `json:"unresolved"`
	ByReason   map[string]int `json:"by_reason"`
}

type ImportFileTarget struct {
	EntityUID        string `json:"entity_uid"`
	Path             string `json:"path"`
	ExpectedRevision string `json:"expected_revision"`
}

// ApplyImport previews the final targets before any writes. The callback
// returns true only after the complete metadata batch is on disk.
func (idx *Indexer) ApplyImport(
	ctx context.Context, project string, records []EntityRecord, reg *fsrepo.AliasRegistry,
	registryChanged bool, persist func(ImportLinkSummary, []ImportFileTarget) (bool, error),
) error {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	summary := ImportLinkSummary{ByReason: make(map[string]int)}
	files := []ImportFileTarget{}
	err := idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		overlay := make(map[string]EntityRecord, len(records))
		for _, rec := range records {
			overlay[rec.UID] = rec
		}
		r, err := loadPlannedResolver(ctx, tx, project, reg, overlay)
		if err != nil {
			return err
		}
		for _, a := range reg.Aliases {
			if err := r.checkAlias(project, a); err != nil {
				return err
			}
		}
		for _, v := range reg.Views {
			if reason := r.targetReason(v.URI(project)); reason != "" {
				return domain.NewValidationError("views", reason, "view references an unavailable member or source")
			}
		}
		for a, targets := range r.paths {
			if a.project != project {
				continue
			}
			for _, uid := range targets {
				if _, ok := overlay[uid]; !ok {
					continue
				}
				for _, scope := range scopes(a.scope) {
					key := address{project, scope, a.key}
					if slices.ContainsFunc(r.paths[key], func(other string) bool { return other != uid }) || len(r.files[key]) > 0 {
						return domain.NewError(domain.ErrCodeConflict, "source path has another target", map[string]any{"reason": "ambiguous_target", "path": a.key})
					}
				}
			}
		}
		var impact []LinkChange
		if err := r.updateGraph(ctx, tx, false, &impact); err != nil {
			return err
		}
		for _, change := range impact {
			if change.After.Reason == "ambiguous_target" || change.After.Reason == "alias_conflict" {
				return domain.NewError(domain.ErrCodeConflict, "import makes an existing address ambiguous", map[string]any{"reason": change.After.Reason, "source_uid": change.SourceUID})
			}
		}
		seen := make(map[ImportFileTarget]bool)
		for _, rec := range records {
			for _, in := range rec.occurrences {
				in = r.withSourceBase(rec.UID, in)
				link := r.resolve(project, rec.ExternalSource, in)
				if link == (resolution{}) {
					continue
				}
				summary.Total++
				if link.reason == "" {
					summary.Resolved++
					continue
				}
				summary.Unresolved++
				summary.ByReason[link.reason]++
				if link.reason == "ambiguous_target" || link.reason == "alias_conflict" {
					return domain.NewError(domain.ErrCodeConflict, "ambiguous import address", map[string]any{"reason": link.reason, "source_uid": rec.UID})
				}
				if in.lookup == "path" && (link.reason == "missing_target" || link.severity == "warning") {
					target := ImportFileTarget{EntityUID: rec.UID, Path: in.key, ExpectedRevision: rec.Revision}
					if !seen[target] {
						files = append(files, target)
						seen[target] = true
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The audit logger mirrors the durable receipt using the same SQLite
	// connection. Release the preview transaction before calling it.
	saved, err := persist(summary, files)
	if err != nil || !saved {
		return err
	}
	return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		for i, rec := range records {
			abs, err := idx.repo.ResolvePath(rec.FilePath)
			if err != nil {
				return err
			}
			info, err := os.Stat(abs)
			if err != nil {
				return err
			}
			records[i].MtimeNs = info.ModTime().UnixNano()
		}
		if err := putEntitiesInTx(ctx, tx, records); err != nil {
			return err
		}
		if registryChanged {
			if err := clearRegistry(ctx, tx, project, path.Join(fsrepo.DirProjects, project, "aliases.yaml")); err != nil {
				return err
			}
			if err := insertAliases(ctx, tx, project, reg); err != nil {
				return err
			}
		}
		return resolveLinksInTx(ctx, tx)
	})
}
