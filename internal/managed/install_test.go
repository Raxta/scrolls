package managed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"scrolls/internal/storage/datalock"
)

const testVersion = "v1.2.3-rc.1"
const testRevision = "0123456789abcdef0123456789abcdef01234567"

// The copied test executable behaves like a release for the subprocess check.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "_managed" {
		// Hold the real child lock without ever announcing readiness.
		d, err := DetectDistribution(testVersion, testRevision)
		if err != nil {
			os.Exit(1)
		}
		child, _, _, err := d.ReceiveStartup(context.Background())
		if err != nil {
			os.Exit(1)
		}
		time.Sleep(30 * time.Second)
		_ = child.Finish(1)
		os.Exit(1)
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("scrolls %s (revision %s)\n", testVersion, testRevision)
		return
	}
	os.Exit(m.Run())
}

func fixture(t *testing.T) (string, Options) {
	t.Helper()
	base := filepath.Join(canonicalTemp(t), "Профиль O'Neil")
	t.Setenv("HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	root, err := RootDir()
	if err != nil {
		t.Fatal(err)
	}
	if !within(base, root) {
		t.Fatal("refusing to use non-test root")
	}
	archive := filepath.Join(t.TempDir(), "Поставка ZIP")
	if err := os.MkdirAll(filepath.Join(archive, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	opts := Options{Executable: filepath.Join(archive, executableName()), Tag: testVersion, Revision: testRevision}
	me, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := copyFile(me, opts.Executable, "", 0o700); err != nil {
		t.Fatal(err)
	}
	for _, src := range releaseFiles(opts) {
		if src != opts.Executable {
			if err := os.WriteFile(src, []byte("release document"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	opts.FileHashes = map[string]string{}
	for _, src := range releaseFiles(opts) {
		name, err := filepath.Rel(archive, src)
		if err != nil {
			t.Fatal(err)
		}
		hash, err := fileHash(src, false)
		if err != nil {
			t.Fatal(err)
		}
		opts.FileHashes[filepath.ToSlash(name)] = hash
	}
	return root, opts
}

func canonicalTemp(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInstallAndRepeat(t *testing.T) {
	root, opts := fixture(t)
	t.Chdir(t.TempDir())
	opts.Listen = "127.0.0.1:18081"
	entry, err := Install(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if entry != filepath.Join(root, "bin", executableName()) {
		t.Fatalf("wrong entry %q", entry)
	}
	var record Installation
	state := filepath.Join(root, "state", "install.json")
	if err := readRecord(state, &record); err != nil {
		t.Fatal(err)
	}
	if len(record.Files) != 6 || record.Tag != testVersion || record.Revision != testRevision {
		t.Fatalf("wrong record %+v", record)
	}
	for rel, src := range releaseFiles(opts) {
		want, err := fileHash(src, false)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, rel)
		got, err := fileHash(path, true)
		if err != nil || want != got || got != record.Files[rel] {
			t.Fatalf("wrong copy %s: %v", rel, err)
		}
		if runtime.GOOS != "windows" {
			mode := os.FileMode(0o600)
			if filepath.Base(rel) == executableName() {
				mode = 0o700
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
				t.Fatalf("wrong permissions %s: %v", rel, err)
			}
		}
	}
	var p Profile
	if err := readRecord(filepath.Join(root, "config", "profile.json"), &p); err != nil {
		t.Fatal(err)
	}
	if p.ProfileID != record.ProfileID || p.DataDir != filepath.Join(root, "data") || p.Listen != opts.Listen {
		t.Fatalf("wrong profile %+v", p)
	}
	secret := filepath.Join(root, "config", "tokens.json")
	if err := os.WriteFile(secret, []byte("test-only"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := datalock.Acquire(p.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t.Chdir(t.TempDir())
	opts.Listen = ""
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	opts.Listen = "127.0.0.1:18082"
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("changed profile")
	}
	opts.Tag = "v2.0.0"
	if _, err := Install(t.Context(), opts); err == nil || !strings.Contains(err.Error(), "update") {
		t.Fatalf("wrong version error: %v", err)
	}
	var again Installation
	if err := readRecord(state, &again); err != nil || again.InstallID != record.InstallID {
		t.Fatal("changed installation")
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "test-only" {
		t.Fatal("changed tokens")
	}
	if _, err := os.Stat("scrolls-data"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected portable store")
	}
}

func TestInterruptedInstall(t *testing.T) {
	root, opts := fixture(t)
	opts.DataDir = canonicalTemp(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts.Confirm = func(string) bool { cancel(); return true }
	if _, err := Install(ctx, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected interruption: %v", err)
	}
	state := filepath.Join(root, "state", "install.json")
	if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("selected an incomplete version")
	}
	pending := filepath.Join(root, "state", "installing.json")
	var plan installPlan
	if err := readRecord(pending, &plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "versions", opts.Tag, "LICENSE")
	failure := errors.New("out of space")
	reader := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(failure))
	if err := publish(path, reader, 0o600, ""); !errors.Is(err, failure) {
		t.Fatalf("expected failed copy: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published partial file")
	}
	if err := copyFile(filepath.Join(filepath.Dir(opts.Executable), "LICENSE"), path, "", 0o600); err != nil {
		t.Fatal(err)
	}
	opts.Confirm = nil
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	var installed Installation
	if err := readRecord(state, &installed); err != nil || installed.InstallID != plan.Installation.InstallID {
		t.Fatal("did not resume plan")
	}
	if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending record remains")
	}
}

func TestForeignEntry(t *testing.T) {
	root, opts := fixture(t)
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, filepath.Join(root, "bin")} {
		if err := makePrivateDir(path); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(root, "bin", executableName())
	if err := os.WriteFile(entry, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("accepted foreign entry")
	}
	if bytes, err := os.ReadFile(entry); err != nil || string(bytes) != "foreign" {
		t.Fatal("replaced foreign entry")
	}
}

func TestRefuseUnsafePaths(t *testing.T) {
	root, opts := fixture(t)
	opts.DataDir = filepath.Dir(root)
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("accepted overlapping store")
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created installation inside a selected store")
	}
	opts.DataDir = ""
	// A pre-existing installation root without private permissions is unsafe.
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("accepted unsafe permissions")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("wrote to unsafe root")
	}
}

func TestRejectOverlappingAliasesBeforeCreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory aliases")
	}
	for _, kind := range []string{"install parent", "data parent", "data leaf"} {
		t.Run(kind, func(t *testing.T) {
			root, opts := fixture(t)
			parent := filepath.Dir(root)
			dir := canonicalTemp(t)
			if err := os.MkdirAll(filepath.Dir(parent), 0o700); err != nil {
				t.Fatal(err)
			}
			if kind == "install parent" {
				if err := os.Symlink(dir, parent); err != nil {
					t.Fatal(err)
				}
				opts.DataDir = dir
			} else {
				if err := os.Mkdir(parent, 0o700); err != nil {
					t.Fatal(err)
				}
				alias := filepath.Join(dir, "alias")
				link := parent
				if kind == "data parent" {
					link = filepath.Dir(parent)
				}
				if err := os.Symlink(link, alias); err != nil {
					t.Fatal(err)
				}
				opts.DataDir = alias
				if kind == "data parent" {
					opts.DataDir = filepath.Join(alias, filepath.Base(parent))
				}
			}
			if _, err := Install(t.Context(), opts); err == nil {
				t.Fatal("accepted overlapping store")
			}
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Fatalf("changed store: %v, %v", entries, err)
			}
		})
	}
}

func TestRejectAmbiguousDataPathBeforeCreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix filenames with trailing spaces")
	}
	root, opts := fixture(t)
	dir := canonicalTemp(t)
	opts.DataDir = filepath.Join(dir, "store ") + "/."
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("accepted a path that serve would trim")
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created installation despite ambiguous data path")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("changed data parent: %v, %v", entries, err)
	}
}

func TestReusedStore(t *testing.T) {
	root, opts := fixture(t)
	opts.DataDir = canonicalTemp(t)
	if err := os.Mkdir(filepath.Join(opts.DataDir, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("missing confirmation")
	}
	opts.Confirm = func(path string) bool { return path == opts.DataDir }
	opts.Validate = func(string) bool { return false }
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("invalid store accepted")
	}
	opts.Validate = func(path string) bool { return path == opts.DataDir }
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(opts.DataDir); err != nil || len(entries) != 1 {
		t.Fatal("changed portable store")
	}
	if _, err := os.Lstat(filepath.Join(root, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created default store")
	}
	if err := os.Rename(opts.DataDir, opts.DataDir+".moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(t.Context(), opts); err == nil {
		t.Fatal("recreated missing store")
	}
}
