package managed

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
	"scrolls/web"
)

type Options struct {
	Executable, Tag, Revision string
	FileHashes                map[string]string // Authenticated ZIP entries, keyed by archive path.
	DataDir, Listen           string
	Confirm, Validate         func(string) bool
}

type Profile struct {
	Schema        int    `json:"schema"`
	ProfileID     string `json:"profile_id"`
	DataDir       string `json:"data_dir"`
	DataIdentity  string `json:"data_identity"`
	Listen        string `json:"listen"`
	MaxArtifactMB int    `json:"max_artifact_mb"`
}

type Installation struct {
	Schema            int               `json:"schema"`
	InstallID         string            `json:"install_id"`
	ProfileID         string            `json:"profile_id"`
	Tag               string            `json:"tag"`
	Revision          string            `json:"revision"`
	Platform          string            `json:"platform"`
	BinarySHA256      string            `json:"binary_sha256"`
	DataFormat        int               `json:"data_format"`
	Files             map[string]string `json:"files"`
	PreviousSnapshot  string            `json:"previous_snapshot_id,omitempty"`
	RestoredSnapshot  string            `json:"restored_snapshot_id,omitempty"`
	PreservedSnapshot string            `json:"preserved_snapshot_id,omitempty"`
	Retained          map[string]string `json:"retained_files,omitempty"`
}

type installPlan struct {
	Installation Installation `json:"installation"`
	Profile      Profile      `json:"profile"`
}

var tagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$`)
var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func checkVersion(ctx context.Context, exe, tag, revision string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Dir = filepath.Dir(exe)
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != fmt.Sprintf("scrolls %s (revision %s)", tag, revision) {
		return errors.New("failed to verify the release executable with --version")
	}
	return nil
}

func checkBuild(ctx context.Context, exe string, opts Options) error {
	if err := checkVersion(ctx, exe, opts.Tag, opts.Revision); err != nil {
		return err
	}
	// The checked executable and both copies must have identical hashes.
	ui, err := web.DistFS()
	if err != nil {
		return err
	}
	index, err := fs.ReadFile(ui, "index.html")
	if err != nil {
		return err
	}
	script := regexp.MustCompile(`src="/(assets/[^"]+\.js)"`).FindSubmatch(index)
	if len(script) != 2 {
		return errors.New("missing embedded interface script")
	}
	info, err := fs.Stat(ui, string(script[1]))
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("invalid embedded interface script")
	}
	return nil
}

func releaseFiles(opts Options) map[string]string {
	sources := map[string]string{"bin/" + executableName(): opts.Executable}
	for _, file := range []string{executableName(), "LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md"} {
		sources["versions/"+opts.Tag+"/"+file] = filepath.Join(filepath.Dir(opts.Executable), file)
	}
	return sources
}

func hashRelease(sources map[string]string) (map[string]string, error) {
	hashes := map[string]string{}
	for name, source := range sources {
		hash, err := fileHash(source, false)
		if err != nil {
			return nil, err
		}
		hashes[name] = hash
	}
	return hashes, nil
}

func verifyFiles(root string, plan installPlan, opts Options) error {
	return verifyInventory(root, plan, opts, false)
}

// Only an interrupted uninstall can be missing files from a valid inventory.
func verifyInventory(root string, plan installPlan, opts Options, removing bool) error {
	return checkInventory(root, plan, opts, removing, false)
}

func verifyVersion(c Current) error {
	for _, dir := range []string{filepath.Dir(c.binary()), filepath.Join(filepath.Dir(c.binary()), "docs")} {
		if err := ensurePrivateDir(dir, false); err != nil {
			return err
		}
	}
	return checkInventory(c.Root, installPlan{c.Installation, c.Profile}, Options{Tag: c.Installation.Tag}, false, true)
}

func checkInventory(root string, plan installPlan, opts Options, removing, versionOnly bool) error {
	i, p := plan.Installation, plan.Profile
	sources := releaseFiles(opts)
	if i.Schema != 1 || i.InstallID == "" || i.DataFormat != 1 || i.ProfileID == "" || i.ProfileID != p.ProfileID ||
		i.PreviousSnapshot != "" && !controlKeyPattern.MatchString(i.PreviousSnapshot) ||
		(i.RestoredSnapshot != "" || i.PreservedSnapshot != "") && (!controlKeyPattern.MatchString(i.RestoredSnapshot) ||
			!controlKeyPattern.MatchString(i.PreservedSnapshot) || i.RestoredSnapshot == i.PreservedSnapshot) ||
		i.Platform != runtime.GOOS+"-"+runtime.GOARCH || p.Schema != 1 || p.MaxArtifactMB <= 0 || p.Listen == "" ||
		len(sources) != len(i.Files) || i.BinarySHA256 != i.Files["bin/"+executableName()] ||
		i.BinarySHA256 != i.Files["versions/"+opts.Tag+"/"+executableName()] {
		return errors.New("invalid installation or profile")
	}
	if err := validSelection(root, p, opts); err != nil {
		return err
	}
	for rel := range sources {
		if versionOnly && rel == "bin/"+executableName() {
			continue
		}
		path := filepath.Join(root, rel)
		if len(i.Files[rel]) != 64 {
			return errors.New("invalid installation inventory")
		}
		hash, err := fileHash(path, true)
		if removing && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if hash != i.Files[rel] {
			return fmt.Errorf("changed installation file %q", path)
		}
	}
	return nil
}

func newPlan(root string, opts Options, hashes map[string]string) (installPlan, error) {
	var plan installPlan
	for rel := range hashes {
		path := filepath.Join(root, rel)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return plan, fmt.Errorf("refusing to replace %q", path)
		}
	}
	err := readRecord(filepath.Join(root, "config", "profile.json"), &plan.Profile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		listen := opts.Listen
		if listen == "" {
			listen = config.DefaultListen
		}
		dir, err := dataPath(root, opts.DataDir)
		if err != nil {
			return plan, err
		}
		id, err := selectData(dir, opts)
		if err != nil {
			return plan, err
		}
		plan.Profile = Profile{Schema: 1, ProfileID: rand.Text(), DataDir: dir, DataIdentity: id, Listen: listen, MaxArtifactMB: config.DefaultMaxArtifactMB}
	case err != nil:
		return plan, errors.New("cannot read the retained profile")
	default:
		// Do not create a replacement directory if the original has disappeared.
		p := plan.Profile
		if opts.DataDir == "" || !validProfile(p) || validSelection(root, p, opts) != nil {
			return plan, errors.New("reinstall with --data-dir pointing to the retained profile's original directory")
		}
		if err := confirmData(p.DataDir, opts); err != nil {
			return plan, err
		}
	}
	plan.Installation = Installation{Schema: 1, InstallID: rand.Text(), ProfileID: plan.Profile.ProfileID, Tag: opts.Tag,
		Revision: opts.Revision, Platform: runtime.GOOS + "-" + runtime.GOARCH, BinarySHA256: hashes["bin/"+executableName()], DataFormat: 1, Files: hashes}
	return plan, nil
}

// Install publishes install.json last. A retry can finish only the recorded
// build and profile. It never repairs a changed file by overwriting it.
func Install(ctx context.Context, opts Options) (string, error) {
	if !tagPattern.MatchString(opts.Tag) || !revisionPattern.MatchString(opts.Revision) || filepath.Base(opts.Executable) != executableName() {
		return "", errors.New("use the scrolls executable from a verified, extracted release")
	}
	if info, err := os.Lstat(filepath.Join(filepath.Dir(opts.Executable), "docs")); err != nil || !info.IsDir() {
		return "", errors.New("expected a docs directory in the extracted release")
	}
	sources := releaseFiles(opts)
	hashes, err := hashRelease(sources)
	if err != nil {
		return "", err
	}
	for rel, hash := range hashes {
		name := strings.TrimPrefix(strings.TrimPrefix(rel, "versions/"+opts.Tag+"/"), "bin/")
		if opts.FileHashes[name] != hash {
			return "", fmt.Errorf("extracted file differs from the signed archive: %q", name)
		}
	}
	root, err := RootDir()
	if err != nil {
		return "", err
	}
	// Do not create an application tree inside a selected portable store.
	if opts.DataDir != "" {
		opts.DataDir, err = dataPath(root, opts.DataDir)
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return "", err
	}
	if err := ensurePrivateDir(root, true); err != nil {
		return "", err
	}
	lock, err := datalock.Acquire(root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	root = lock.Dir
	if err := ensurePrivateDir(filepath.Join(root, "state"), true); err != nil {
		return "", err
	}
	if _, err := os.Lstat(filepath.Join(root, removingRecord)); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("finish scrolls uninstall from the extracted release first")
	}
	if err := checkMaintenance(root); err != nil {
		return "", err
	}
	selected := filepath.Join(root, installedRecord)
	pending := filepath.Join(root, installingRecord)
	profile := filepath.Join(root, "config", "profile.json")
	entry := filepath.Join(root, "bin", executableName())
	var plan installPlan
	err = readRecord(selected, &plan.Installation)
	installed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if !installed {
		err = readRecord(pending, &plan)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	fresh := errors.Is(err, os.ErrNotExist)
	if !fresh && (plan.Installation.Tag != opts.Tag || plan.Installation.Revision != opts.Revision) {
		return "", errors.New("a different build is selected. Finish any pending installation and use scrolls update")
	}
	for _, sub := range []string{"bin", "config", "versions", "versions/" + opts.Tag, "versions/" + opts.Tag + "/docs"} {
		if err := ensurePrivateDir(filepath.Join(root, sub), !installed); err != nil {
			return "", err
		}
	}
	if installed {
		if err := readRecord(profile, &plan.Profile); err != nil {
			return "", err
		}
		if err := verifyFiles(root, plan, opts); err != nil {
			return "", err
		}
		if !maps.Equal(hashes, plan.Installation.Files) {
			return "", errors.New("different files for the same release")
		}
		if err := checkBuild(ctx, entry, opts); err != nil {
			return "", err
		}
		return entry, finishInstall(root, plan)
	}
	if fresh {
		plan, err = newPlan(root, opts, hashes)
		if err != nil {
			return "", err
		}
		if err := writeRecord(pending, plan); err != nil {
			return "", err
		}
	} else {
		if !maps.Equal(hashes, plan.Installation.Files) {
			return "", errors.New("use the original extracted release to finish installation")
		}
		if err := validSelection(root, plan.Profile, opts); err != nil {
			return "", err
		}
	}
	// Copy the version before exposing the stable entry point in bin.
	names := slices.Sorted(maps.Keys(sources))
	slices.Reverse(names)
	for _, rel := range names {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		path := filepath.Join(root, rel)
		hash, err := fileHash(path, true)
		if err == nil && hash == hashes[rel] {
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("refusing to replace %q", path)
		}
		mode := os.FileMode(0o600)
		if filepath.Base(rel) == executableName() {
			mode = 0o700
		}
		if err := copyFile(sources[rel], path, hashes[rel], mode); err != nil {
			return "", err
		}
	}
	if err := verifyFiles(root, plan, opts); err != nil {
		return "", err
	}
	if err := checkBuild(ctx, entry, opts); err != nil {
		return "", err
	}
	var saved Profile
	if err := readRecord(profile, &saved); errors.Is(err, os.ErrNotExist) {
		if err := writeRecord(profile, plan.Profile); err != nil {
			return "", err
		}
	} else if err != nil || saved != plan.Profile {
		return "", errors.New("refusing to replace an existing profile")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := writeRecord(selected, plan.Installation); err != nil {
		return "", err
	}
	return entry, finishInstall(root, plan)
}

// A crash after publishing install.json can leave the completed plan behind.
// Compare the entire record, including the saved profile, before removing it.
func finishInstall(dir string, plan installPlan) error {
	if _, err := os.Lstat(filepath.Join(dir, installingRecord)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	data, err := recordBytes(plan)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := removeVerified(root, installingRecord, fmt.Sprintf("%x", sha256.Sum256(data))); err != nil {
		return fmt.Errorf("cannot finish the pending installation: %w", err)
	}
	return nil
}
