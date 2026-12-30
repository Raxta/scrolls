package managed

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const packageMarker = "scrolls.package"

// Distribution selects the executable and profile for one CLI invocation.
// The zero value uses the standalone installation.
type Distribution struct {
	Manager                   string
	executable, tag, revision string
}

// DetectDistribution reads only a fixed marker beside the real executable.
// Never select a package, a program path or a profile from the working directory.
func DetectDistribution(tag, revision string) (Distribution, error) {
	exe, err := os.Executable()
	if err != nil {
		return Distribution{}, err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return Distribution{}, err
	}
	d := Distribution{executable: exe, tag: tag, revision: revision}
	marker, err := openRegular(filepath.Join(filepath.Dir(exe), packageMarker), false)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return Distribution{}, err
	}
	defer marker.Close()
	raw, err := io.ReadAll(io.LimitReader(marker, 16))
	if err != nil {
		return Distribution{}, err
	}
	name := string(raw)
	if strings.HasSuffix(name, "\n") {
		name = strings.TrimSuffix(strings.TrimSuffix(name, "\n"), "\r")
	}
	switch {
	case name == "chocolatey" && runtime.GOOS == "windows":
		d.Manager = "choco"
	case name == "homebrew" && (runtime.GOOS == "darwin" || runtime.GOOS == "linux"):
		d.Manager = "brew"
	default:
		return Distribution{}, errors.New("invalid or unsupported scrolls.package marker")
	}
	if !tagPattern.MatchString(tag) || !revisionPattern.MatchString(revision) {
		return Distribution{}, errors.New("package manager mode requires a release build")
	}
	return d, nil
}

// The packages shipped for v0.1.0 use the profile ID as the installation ID.
// Retain it across keg and package replacements. Only start may create a profile,
// while holding the same installation lock used for stop.
func (d Distribution) load(root string, create bool) (Current, error) {
	if d.Manager == "" {
		return loadInstallation(root, false)
	}
	if err := ensurePrivateDir(root, false); err != nil {
		return Current{}, err
	}
	config := filepath.Join(root, "config")
	if err := ensurePrivateDir(config, create); err != nil {
		return Current{}, err
	}
	path := filepath.Join(config, "profile.json")
	var p Profile
	err := readRecord(path, &p)
	if create && errors.Is(err, os.ErrNotExist) {
		plan, err := newPlan(root, Options{}, nil)
		if err != nil {
			return Current{}, err
		}
		p = plan.Profile
		if err := writeRecord(path, p); err != nil {
			return Current{}, err
		}
	} else if err != nil {
		return Current{}, err
	}
	if !validProfile(p) || p.DataDir != filepath.Join(root, "data") || validSelection(root, p, Options{}) != nil {
		return Current{}, errors.New("invalid package profile or replaced data directory")
	}
	i := Installation{InstallID: p.ProfileID, Tag: d.tag, Revision: d.revision}
	return Current{Root: root, Installation: i, Profile: p, packageBinary: d.executable}, nil
}

// Chocolatey can remove the shim and marker before it notices a busy binary.
// Keep the files open without delete sharing until the server exits.
func (d Distribution) PinPackage() (func(), error) {
	var files []*os.File
	closeFiles := func() {
		for _, file := range files {
			file.Close()
		}
	}
	if d.Manager != "choco" {
		return closeFiles, nil
	}
	tools := filepath.Dir(d.executable)
	paths := []string{d.executable, filepath.Join(tools, packageMarker)}
	prefix := filepath.Dir(filepath.Dir(filepath.Dir(tools)))
	if strings.EqualFold(tools, filepath.Join(prefix, "lib", "scrolls", "tools")) {
		paths = append(paths, filepath.Join(prefix, "bin", "scrolls.exe"))
	}
	for _, path := range paths {
		file, err := openRegular(path, false)
		if err != nil {
			closeFiles()
			return nil, err
		}
		files = append(files, file)
	}
	return closeFiles, nil
}
