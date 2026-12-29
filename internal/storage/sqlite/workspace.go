package sqlite

import (
	"os"
	"path/filepath"
	"strings"
)

// Cache metadata only for one resolution pass. A reindex must observe changes
// in the workspace even if no Scrolls document changed.
type workspace struct {
	root  string
	found map[string]bool
}

func newWorkspace(root string) *workspace {
	if !filepath.IsAbs(root) || strings.HasPrefix(filepath.ToSlash(root), "//") || strings.EqualFold(filepath.Base(root), ".git") {
		return nil
	}
	return &workspace{root: root, found: make(map[string]bool)}
}

func (w *workspace) contains(key string) bool {
	if w == nil || key == "." {
		return false
	}
	if found, ok := w.found[key]; ok {
		return found
	}
	w.found[key] = false
	name, err := filepath.Localize(key)
	if err != nil {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	root, err := os.OpenRoot(w.root)
	if err != nil {
		return false
	}
	defer root.Close()
	// Root confines traversal even when a parent directory is a symlink.
	info, err := root.Lstat(name)
	if err == nil {
		w.found[key] = info.Mode().IsRegular() || info.IsDir()
	}
	return w.found[key]
}
