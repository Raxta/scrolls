package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

func (idx *Indexer) readAliases(project string, now time.Time) (*fsrepo.AliasRegistry, *ValidationErrorRecord, error) {
	reg, _, err := idx.repo.ReadAliases(project)
	if err == nil {
		return reg, nil, nil
	}
	if _, ok := domain.AsDomainError(err); !ok {
		return nil, nil, err
	}
	code, msg := classifyValidationError(err)
	return nil, &ValidationErrorRecord{
		FilePath: path.Join(fsrepo.DirProjects, project, "aliases.yaml"), ErrorCode: code, Message: msg, DetectedAt: now,
	}, nil
}

func (idx *Indexer) scanAliases(ctx context.Context, now time.Time, issues map[string]ValidationErrorRecord) (map[string]*fsrepo.AliasRegistry, error) {
	entries, err := os.ReadDir(idx.repo.ProjectsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	registries := make(map[string]*fsrepo.AliasRegistry)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || domain.ValidateProjectSlug(entry.Name()) != nil {
			continue
		}
		reg, issue, err := idx.readAliases(entry.Name(), now)
		if err != nil {
			return nil, err
		}
		if issue != nil {
			issues[issue.FilePath] = *issue
			continue
		}
		registries[entry.Name()] = reg
	}
	return registries, nil
}

func insertAliases(ctx context.Context, tx *sql.Tx, project string, reg *fsrepo.AliasRegistry) error {
	if reg == nil {
		return nil
	}
	for _, v := range reg.Views {
		def, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_views(uri,project_id,definition_json,revision) VALUES (?,?,?,?)`, v.URI(project), project, string(def), reg.Revision); err != nil {
			return err
		}
	}
	for _, a := range reg.Aliases {
		var uid, view any
		typ := "view"
		if id, err := domain.ParseEntityUID(a.Target); err == nil {
			uid, typ = a.Target, string(id.Type)
		} else {
			view = a.Target
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_aliases
			(project_id,scope_source,normalized_path,raw,kind,registered_by,target_type,target_uid,view_uri,revision)
			VALUES (?,?,?,?,?,?,?,?,?,?)`, project, a.ScopeSource, a.NormalizedPath, a.Raw, a.Kind, a.RegisteredBy, typ, uid, view, reg.Revision); err != nil {
			return fmt.Errorf("index alias %q: %w", a.Raw, err)
		}
	}
	return nil
}

func (idx *Indexer) reindexAliases(ctx context.Context, project, rel string, now time.Time) error {
	reg, issue, err := idx.readAliases(project, now)
	if err != nil {
		return err
	}
	return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		if err := clearRegistry(ctx, tx, project, rel); err != nil {
			return err
		}
		if issue != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO validation_errors(file_path,error_code,message,detected_at) VALUES(?,?,?,?)`,
				rel, issue.ErrorCode, issue.Message, formatTime(now)); err != nil {
				return err
			}
		}
		if err := insertAliases(ctx, tx, project, reg); err != nil {
			return err
		}
		return resolveLinksInTx(ctx, tx)
	})
}

func replaceAliasesInTx(ctx context.Context, tx *sql.Tx, registries map[string]*fsrepo.AliasRegistry) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM project_views; DELETE FROM project_aliases`); err != nil {
		return err
	}
	for project, reg := range registries {
		if err := insertAliases(ctx, tx, project, reg); err != nil {
			return err
		}
	}
	return nil
}

func clearRegistry(ctx context.Context, tx *sql.Tx, project, rel string) error {
	for _, stmt := range []string{`DELETE FROM project_views WHERE project_id=?`, `DELETE FROM project_aliases WHERE project_id=?`} {
		if _, err := tx.ExecContext(ctx, stmt, project); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM validation_errors WHERE file_path=?`, rel)
	return err
}

// ApplyAliases checks all incoming occurrences against one snapshot. A nil
// persist callback previews the same registry without changing either store.
func (idx *Indexer) ApplyAliases(ctx context.Context, project string, reg *fsrepo.AliasRegistry, persist func() error) ([]LinkChange, error) {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	return idx.applyAliases(ctx, project, reg, persist)
}

// The audit logger also writes to SQLite. Release the preview transaction
// before logging, but keep a background rebuild from observing uncommitted files.
func (idx *Indexer) ApplyArchivedAliases(ctx context.Context, project string, reg *fsrepo.AliasRegistry, commit func([]LinkChange) error) ([]LinkChange, error) {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	impact, err := idx.applyAliases(ctx, project, reg, nil)
	if err != nil {
		return nil, err
	}
	if err := commit(impact); err != nil {
		return nil, err
	}
	rel := path.Join(fsrepo.DirProjects, project, "aliases.yaml")
	if err := idx.reindexAliases(context.WithoutCancel(ctx), project, rel, idx.nowFunc().UTC()); err != nil {
		idx.MarkDirty(rel)
		return nil, domain.NewIndexDirtyError(reg.Revision, "alias registry saved but link indexing failed")
	}
	return impact, nil
}

func (idx *Indexer) applyAliases(ctx context.Context, project string, reg *fsrepo.AliasRegistry, persist func() error) ([]LinkChange, error) {
	impact := []LinkChange{}
	err := idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		r, err := loadLinkResolver(ctx, tx, project, reg)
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
		if persist != nil {
			if err := clearRegistry(ctx, tx, project, path.Join(fsrepo.DirProjects, project, "aliases.yaml")); err != nil {
				return err
			}
			if err := insertAliases(ctx, tx, project, reg); err != nil {
				return err
			}
		}
		if err := r.updateGraph(ctx, tx, persist != nil, &impact); err != nil {
			return err
		}
		for _, change := range impact {
			if change.After.Reason == "ambiguous_target" || change.After.Reason == "alias_conflict" {
				return domain.NewError(domain.ErrCodeConflict, "alias change makes an incoming link ambiguous", map[string]any{"reason": change.After.Reason, "source_uid": change.SourceUID, "raw": change.Raw})
			}
		}
		// The atomic file replacement is the last fallible step before commit.
		if persist != nil {
			return persist()
		}
		return nil
	})
	return impact, err
}

func (r *linkResolver) checkAlias(project string, a fsrepo.Alias) error {
	key := address{project, a.ScopeSource, a.NormalizedPath}
	reason := r.aliases[key].reason
	if uid, err := domain.ParseEntityUID(key.key); err == nil && uid.Project != project {
		return domain.NewValidationError("raw", "wrong_project", "the alias address belongs to another project")
	}
	if strings.HasPrefix(key.key, "scrolls://") {
		return domain.NewValidationError("raw", "invalid_path", "a view URI cannot be redirected")
	}
	if files := r.files[address{project, "*", key.key}]; len(files) > 0 && !slices.Contains(files, a.Target) {
		reason = "alias_conflict"
	}
	// Short IDs take precedence over paths in the Markdown parser.
	l := markdown.ParseLink(a.Raw, markdown.LinkPath, "")
	if l.Project == "" && l.Type != "" {
		uid, err := domain.ParseEntityUID(a.Target)
		if err != nil || uid.Type != l.Type || uid.Project != project || l.Type == domain.EntityTypeArtifact {
			reason = "alias_conflict"
		} else {
			// For an unscoped source the resolver considers all external
			// IDs in the project. Validate a shared alias against that set.
			scope := a.ScopeSource
			if scope == "*" {
				scope = ""
			}
			res := r.resolve(project, scope, mentionInput("", project, l))
			if res.uid != a.Target || res.reason == "ambiguous_target" {
				reason = "alias_conflict"
			}
		}
	}
	if reason != "" {
		return domain.NewError(domain.ErrCodeConflict, "alias target is unavailable or conflicts with an existing address", map[string]any{"reason": reason, "raw": a.Raw})
	}
	return nil
}
