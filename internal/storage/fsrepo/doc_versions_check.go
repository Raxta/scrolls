package fsrepo

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"scrolls/internal/domain"
)

// CheckDocVersions scans the manifests instead of the live pages so retired
// pages are checked too. Unregistered snapshots can belong to pending writes.
func (r *Repository) CheckDocVersions(ctx context.Context, project string, report func(uid, versionID, rel string, err error)) error {
	if project != "" {
		if err := domain.ValidateProjectSlug(project); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(r.ProjectsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		slug := entry.Name()
		if !entry.IsDir() || (project != "" && slug != project) || domain.ValidateProjectSlug(slug) != nil {
			continue
		}
		root := path.Join(DirProjects, slug, DirDocVersions)
		dir, err := r.ResolvePath(root)
		if err != nil {
			report("", "", root, err)
			continue
		}
		err = filepath.WalkDir(dir, func(name string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if name == dir && errors.Is(walkErr, os.ErrNotExist) {
					return nil
				}
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, name)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !d.IsDir() && !d.Type().IsRegular() {
				report("", "", path.Join(root, rel), domain.NewValidationError("path", "invalid_history_path", "history paths must contain only ordinary files and directories"))
				return nil
			}
			if !d.IsDir() || !strings.HasSuffix(rel, ".history") {
				return nil
			}
			uid, err := domain.NewEntityUID(slug, domain.EntityTypeDoc, strings.TrimSuffix(rel, ".history"))
			if err != nil {
				report("", "", path.Join(root, rel), err)
				return filepath.SkipDir
			}
			versions, err := r.readDocManifest(uid)
			if err != nil {
				var versionID string
				if issue, ok := domain.AsDomainError(err); ok {
					versionID, _ = issue.Details["version_id"].(string)
				}
				report(uid.String(), versionID, path.Join(root, rel, "manifest.json"), err)
				return filepath.SkipDir
			}
			for _, version := range versions {
				if err := ctx.Err(); err != nil {
					return err
				}
				if _, err := r.ReadDocSnapshot(version); err != nil {
					report(uid.String(), version.VersionID, path.Join(root, rel, version.VersionID+".snapshot"), err)
				}
			}
			return filepath.SkipDir
		})
		if err != nil {
			return err
		}
	}
	return nil
}
