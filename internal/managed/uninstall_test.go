package managed

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/storage/datalock"
)

func acceptRemoval(Current, []string) bool { return true }

func TestUninstallAfterInstallCleanup(t *testing.T) {
	root, opts := fixture(t)
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "state", "installing.json")
	plan := installPlan{Installation: c.Installation, Profile: c.Profile}
	for _, mismatch := range []string{"installation", "profile"} {
		other := plan
		if mismatch == "installation" {
			other.Installation.InstallID += "-other"
		} else {
			other.Profile.MaxArtifactMB++
		}
		if err := writeRecord(path, other); err != nil {
			t.Fatal(err)
		}
		before, err := fileHash(path, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Install(t.Context(), opts); err == nil {
			t.Fatalf("ignored different pending %s", mismatch)
		}
		if err := Uninstall(t.Context(), acceptRemoval); err == nil {
			t.Fatal("uninstalled with conflicting records")
		}
		if got, err := fileHash(path, true); err != nil || got != before {
			t.Fatal("changed an unrelated plan")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	// Model a crash after publishing the selection but before removing its plan.
	if err := writeRecord(path, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed plan still blocks uninstall")
	}
	if err := Uninstall(t.Context(), acceptRemoval); err != nil || !Absent() {
		t.Fatalf("uninstall after retry: %v", err)
	}
}

func TestUninstallKeepsUserFiles(t *testing.T) {
	root, opts := fixture(t)
	opts.DataDir = canonicalTemp(t)
	opts.Confirm = func(string) bool { return true }
	opts.Validate = func(string) bool { return true }
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	before, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	keep := func(path string, create bool) {
		t.Helper()
		if create {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("synthetic user file "+filepath.Base(path)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		hash, err := fileHash(path, false)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = hash
	}
	keep(filepath.Join(root, "config/profile.json"), false)
	for _, rel := range []string{"config/tokens.json", "backups/copy/manifest.json", "logs/server.log", "bin/foreign", "versions/" + testVersion + "/docs/notes", "state/unrelated"} {
		keep(filepath.Join(root, rel), true)
	}
	for _, rel := range []string{"projects/demo/project.md", "_audit/log.jsonl", "_artifacts/blob", "_history/document", "_index/index.db"} {
		keep(filepath.Join(opts.DataDir, rel), true)
	}
	check := func() {
		t.Helper()
		for path, expected := range files {
			if actual, err := fileHash(path, false); err != nil || actual != expected {
				t.Errorf("changed %s: %v", path, err)
			}
		}
	}
	writer, err := datalock.Acquire(opts.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	err = Uninstall(t.Context(), acceptRemoval)
	writer.Close()
	if !errors.Is(err, datalock.ErrBusy) {
		t.Fatalf("expected refusal while a portable server owns the store: %v", err)
	}
	check()
	if err := Uninstall(t.Context(), func(c Current, names []string) bool {
		if c.Profile != before.Profile || !slices.Contains(names, installedRecord) || len(names) != len(c.Installation.Files)+1 {
			t.Fatal("invalid preview")
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	check()
	for name := range before.Installation.Files {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected release file", name)
		}
	}
	if err := Uninstall(t.Context(), nil); !errors.Is(err, ErrNotInstalled) {
		t.Fatal(err)
	}
	wrong := opts
	wrong.DataDir = filepath.Join(root, "data")
	if _, err := Install(t.Context(), wrong); err == nil {
		t.Fatal("silently changed data directory")
	}
	if _, err := os.Lstat(wrong.DataDir); !os.IsNotExist(err) {
		t.Fatal("created new store")
	}
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestInterruptedUninstall(t *testing.T) {
	root, opts := fixture(t)
	entry, err := Install(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	license := filepath.Join(root, "versions", testVersion, "LICENSE")
	if runtime.GOOS == "windows" {
		// Deny deletion while still allowing inventory checks.
		file, err := os.Open(entry)
		if err != nil {
			t.Fatal(err)
		}
		err = Uninstall(t.Context(), acceptRemoval)
		file.Close()
		if err == nil || !errors.Is(err, os.ErrPermission) && !strings.Contains(err.Error(), filepath.Base(entry)) {
			t.Fatalf("expected a locked executable: %v", err)
		}
	} else {
		// Model process termination immediately after the first removal.
		if err := os.Rename(filepath.Join(root, installedRecord), filepath.Join(root, removingRecord)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(license); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(license); !os.IsNotExist(err) {
		t.Fatal("expected partial removal")
	}
	if Absent() {
		t.Fatal("ignored pending removal")
	}
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("installed over partial removal")
	}
	if err := os.WriteFile(license, []byte("foreign file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(t.Context(), acceptRemoval); err == nil {
		t.Fatal("removed foreign replacement")
	}
	if got, err := os.ReadFile(license); err != nil || string(got) != "foreign file" {
		t.Fatal("changed replacement")
	}
	if _, err := os.Stat(entry); err != nil {
		t.Fatal("removed entry without verification")
	}
	if err := os.Remove(license); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(t.Context(), acceptRemoval); err != nil {
		t.Fatal(err)
	}
	if !Absent() {
		t.Fatal("pending removal remains")
	}
}

func TestUninstallRefusesChangedPaths(t *testing.T) {
	root, opts := fixture(t)
	entry, err := Install(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "versions", testVersion, "docs")
	moved := filepath.Join(canonicalTemp(t), "outside")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := Uninstall(t.Context(), acceptRemoval); err == nil {
			t.Fatal("ignored unsafe permissions")
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	err = Uninstall(t.Context(), func(Current, []string) bool {
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Symlink(moved, dir); err != nil {
				t.Fatal(err)
			}
		}
		return true
	})
	if err == nil {
		t.Fatal("accepted a changed directory")
	}
	for _, path := range []string{entry, filepath.Join(root, installedRecord), filepath.Join(moved, "first-run.md")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}
