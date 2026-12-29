package managed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"scrolls/internal/storage/datalock"
)

const (
	installingRecord = "state/installing.json"
	installedRecord  = "state/install.json"
	removingRecord   = "state/uninstalling.json"
)

var ErrNotInstalled = errors.New("Scrolls is not installed")

// Uninstall removes verified files individually. The installation record
// doubles as the recovery inventory until the last file is gone.
func Uninstall(ctx context.Context, confirm func(Current, []string) bool) error {
	if Absent() {
		return ErrNotInstalled
	}
	dir, err := RootDir()
	if err != nil {
		return err
	}
	lock, err := datalock.Acquire(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := ensurePrivateDir(filepath.Join(dir, "state"), false); err != nil {
		return err
	}
	for _, name := range []string{installingRecord, "state/recovery.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("resolve the pending installation or recovery before removal")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = root.Lstat(removingRecord)
	resume := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	record := installedRecord
	if resume {
		if _, err := root.Lstat(installedRecord); !errors.Is(err, os.ErrNotExist) {
			return errors.New("conflicting installation records")
		}
		record = removingRecord
	}
	c, err := loadInstallation(dir, resume)
	if err != nil {
		return err
	}
	// The installation lock excludes start. The run lock is released
	// by the OS only after a previously launched child exits.
	if err := ensurePrivateDir(c.runDir(), false); err == nil {
		run, err := datalock.Acquire(c.runDir())
		if err != nil {
			return errors.New("cannot confirm exit. Run scrolls stop and retry")
		}
		defer run.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A portable server using this store does not hold the managed run lock.
	data, err := datalock.Acquire(c.Profile.DataDir)
	if err != nil {
		return fmt.Errorf("stop writers to the selected data directory first: %w", err)
	}
	defer data.Close()
	files, err := c.removalFiles(record)
	if err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(files))
	// Keep the stable command available for retries. Remove the key
	// before the instance record that can prove ownership of a legacy key.
	if names[0] == "bin/"+executableName() {
		names = append(names[1:], names[0])
	}
	if confirm == nil || !confirm(c, slices.Clone(names)) {
		return errors.New("uninstall canceled")
	}
	// Files can change while the user reads the confirmation prompt.
	if err := ctx.Err(); err != nil {
		return err
	}
	checked, err := loadInstallation(dir, resume)
	if err != nil || checked.Profile != c.Profile {
		return errors.New("installation changed before removal")
	}
	again, err := checked.removalFiles(record)
	if err != nil || !maps.Equal(files, again) {
		return errors.New("removal list changed before confirmation")
	}
	if !resume {
		if _, err := root.Lstat(removingRecord); !errors.Is(err, os.ErrNotExist) {
			return errors.New("unexpected pending removal")
		}
		if err := beginRemoval(root); err != nil {
			return err
		}
	}
	for _, name := range names {
		if name == record {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := removeVerified(root, name, files[name]); err != nil {
			return err
		}
	}
	return removeVerified(root, removingRecord, files[record])
}

func (c Current) removalFiles(record string) (map[string]string, error) {
	if err := ensurePrivateDir(c.runDir(), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	files := make(map[string]string)
	owned := maps.Clone(c.Installation.Files)
	for rel, hash := range c.Installation.Retained {
		dir, ok := strings.CutPrefix(rel, "versions/")
		tag, _, _ := strings.Cut(dir, "/")
		if !ok || !tagPattern.MatchString(tag) || tag == c.Installation.Tag || releaseFiles(Options{Tag: tag})[rel] == "" {
			return nil, errors.New("invalid retained version inventory")
		}
		for _, sub := range []string{"", "docs"} {
			if err := ensurePrivateDir(filepath.Join(c.Root, "versions", tag, sub), false); err != nil {
				return nil, err
			}
		}
		got, err := fileHash(filepath.Join(c.Root, rel), true)
		if record == removingRecord && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || got != hash {
			return nil, errors.New("cannot verify a retained version")
		}
		owned[rel] = hash
	}
	for rel, hash := range owned {
		info, err := os.Lstat(filepath.Join(c.Root, rel))
		if record == removingRecord && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if runtime.GOOS == "windows" && filepath.Base(rel) == executableName() {
			exe, err := os.Executable()
			if err != nil {
				return nil, err
			}
			self, err := os.Stat(exe)
			if err != nil || os.SameFile(info, self) {
				return nil, errors.New("Windows locks the running executable. Run scrolls.exe uninstall from the extracted release")
			}
		}
		files[rel] = hash
	}
	i, err := c.readInstance()
	if err == nil {
		if i.State != "stopped" && i.State != "failed" {
			return nil, errors.New("cannot confirm a stopped instance. Check scrolls status")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot confirm ownership of the instance record")
	}
	for _, rel := range []string{record, "run/instance.json", "run/control.key"} {
		hash, err := fileHash(filepath.Join(c.Root, rel), true)
		if rel != record && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if rel == "run/control.key" {
			key, err := c.controlKey(false)
			if err != nil || (!strings.HasPrefix(key, c.Installation.InstallID+".") && i.InstallID == "") {
				return nil, errors.New("cannot confirm ownership of the private control key")
			}
		}
		files[rel] = hash
	}
	return files, nil
}

func removeVerified(root *os.Root, rel, expected string) error {
	path := filepath.Join(root.Name(), rel)
	hash, err := fileHash(path, true)
	if err != nil || hash != expected {
		return fmt.Errorf("cannot verify %q before removal", path)
	}
	return root.Remove(rel)
}
