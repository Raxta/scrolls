// Package managed implements the per-user installation of Scrolls.
package managed

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"scrolls/internal/storage/datalock"
)

func RootDir() (string, error) {
	return Distribution{}.rootDir()
}

func (d Distribution) rootDir() (string, error) {
	var base, sub string
	switch runtime.GOOS {
	case "windows":
		base, sub = os.Getenv("LOCALAPPDATA"), "Scrolls"
		if d.Manager == "choco" {
			sub += "-Chocolatey"
		}
	case "linux", "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base, sub = home, ".local/share/scrolls"
		if runtime.GOOS == "darwin" {
			sub = "Library/Application Support/Scrolls"
			if d.Manager == "brew" {
				sub += "-Homebrew"
			}
		} else if d.Manager == "brew" {
			sub += "-homebrew"
		}
	default:
		return "", errors.New("unsupported installation platform")
	}
	if !filepath.IsAbs(base) {
		return "", errors.New("cannot locate an absolute per-user application directory")
	}
	return canonicalDir(filepath.Join(base, sub))
}

// Resolve the longest existing prefix before creating any directories. The
// selected leaf must be a real directory, even when an ancestor is a link.
func canonicalDir(path string) (string, error) {
	for prefix := path; ; prefix = filepath.Dir(prefix) {
		info, err := os.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) && filepath.Dir(prefix) != prefix {
			continue
		}
		if err != nil {
			return "", err
		}
		if prefix == path && !info.IsDir() {
			return "", fmt.Errorf("expected a directory without links at %q", path)
		}
		resolved, err := filepath.EvalSymlinks(prefix)
		if err != nil {
			return "", err
		}
		tail, err := filepath.Rel(prefix, path)
		if err != nil {
			return "", err
		}
		return filepath.Join(resolved, tail), nil
	}
}

func executableName() string {
	if runtime.GOOS == "windows" {
		return "scrolls.exe"
	}
	return "scrolls"
}

// Never follow a redirected installation directory or relax its permissions.
func ensurePrivateDir(path string, create bool) error {
	if create {
		if err := makePrivateDir(path); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create %q: %w", path, err)
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a directory without links at %q", path)
	}
	return checkAccess(path, info, true)
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func dataPath(root, requested string) (string, error) {
	def := filepath.Join(root, "data")
	if requested == "" {
		return def, nil
	}
	path, err := filepath.Abs(requested)
	if err != nil {
		return "", err
	}
	path, err = canonicalDir(path)
	if err != nil {
		return "", err
	}
	if path != strings.TrimSpace(path) {
		return "", errors.New("the resolved data directory must not end with whitespace")
	}
	if path != def && (within(root, path) || within(path, root)) {
		return "", errors.New("select a data directory separate from the application")
	}
	return path, nil
}

func DataIdentity(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("expected a data directory without links at %q", path)
	}
	if err := checkAccess(path, info, false); err != nil {
		return "", err
	}
	return directoryID(path, info)
}

func selectData(path string, opts Options) (string, error) {
	err := makePrivateDir(path)
	existing := errors.Is(err, os.ErrExist)
	if err != nil && !existing {
		return "", err
	}
	id, err := DataIdentity(path)
	if err != nil || !existing {
		return id, err
	}
	return id, confirmData(path, opts)
}

func confirmData(path string, opts Options) error {
	if opts.Confirm == nil || !opts.Confirm(path) {
		return errors.New("existing data selection canceled")
	}
	lock, err := datalock.Acquire(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		projects, err := os.Lstat(filepath.Join(path, "projects"))
		if err != nil || !projects.IsDir() || opts.Validate == nil || !opts.Validate(path) {
			return errors.New("expected an empty directory or a valid portable Scrolls store")
		}
	}
	return nil
}

func validSelection(root string, profile Profile, opts Options) error {
	path, err := dataPath(root, profile.DataDir)
	if err != nil || path != profile.DataDir || !filepath.IsAbs(path) {
		return errors.New("invalid saved data path")
	}
	if opts.DataDir != "" {
		requested, err := dataPath(root, opts.DataDir)
		if err != nil || requested != path {
			return errors.New("different data directory selected")
		}
	}
	if opts.Listen != "" && opts.Listen != profile.Listen {
		return errors.New("different listen address selected")
	}
	id, err := DataIdentity(path)
	if err != nil {
		return err
	}
	if id != profile.DataIdentity {
		return errors.New("the selected data directory was replaced")
	}
	return nil
}
