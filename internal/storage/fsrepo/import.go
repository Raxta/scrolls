package fsrepo

import (
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

// WalkImportFiles includes canonical files that have not reached SQLite yet.
func (r *Repository) WalkImportFiles(project string, visit func(string) error) error {
	if err := domain.ValidateProjectSlug(project); err != nil {
		return err
	}
	for _, dir := range []string{"adr", "docs", "epics", "tickets"} {
		root, err := r.ResolvePath(path.Join(DirProjects, project, dir))
		if err != nil {
			return err
		}
		err = filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
			if name == root && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(name, ".md") {
				return nil
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			return visit(path.Join(DirProjects, project, dir, filepath.ToSlash(rel)))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type ImportFile struct {
	Path           string
	UID            domain.EntityUID
	Original, Data []byte
	Revision       string
	Restore        DocRestoreSource `json:"-"`
}

// WriteImport runs with the project and entity locks held. Check every input
// before the first replacement and publish sequence numbers only on success.
func (r *Repository) WriteImport(files []ImportFile, revisions map[string]string, op *DocOperation, finish func() error) error {
	if len(files) == 0 {
		return nil
	}
	project := files[0].UID.Project
	conflict := func(rel, rev string) error {
		e := domain.NewConflictError(rel, rev, "import input changed")
		e.Details["reason"] = "stale_plan"
		return e
	}
	if err := r.WalkImportFiles(project, func(rel string) error {
		if _, ok := revisions[rel]; !ok {
			return conflict(rel, "")
		}
		return nil
	}); err != nil {
		return err
	}
	for rel, rev := range revisions {
		raw, err := r.ReadFile(rel)
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
			if rev == "" {
				continue
			}
			return conflict(rel, "")
		}
		if err != nil {
			return err
		}
		if current := markdown.ComputeRevision(raw); current != rev {
			return conflict(rel, current)
		}
	}
	return r.ApplyDocChanges(files, op, func() error {
		if err := finish(); err != nil {
			return err
		}
		// The receipt reserves these IDs even if journal cleanup fails.
		for _, f := range files {
			switch f.UID.Type {
			case domain.EntityTypeTicket:
				r.counters.ObserveTicketID(project, f.UID.LocalID)
			case domain.EntityTypeEpic:
				r.counters.ObserveEpicID(project, f.UID.LocalID)
			case domain.EntityTypeADR:
				r.counters.ObserveADRID(project, f.UID.LocalID)
			}
		}
		return nil
	})
}
