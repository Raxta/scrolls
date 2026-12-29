package managed

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"

	"scrolls/internal/release"
)

// Only a verified, newer release carries a staging destination. Keep its
// authenticated metadata private until the download has been checked.
type Update struct {
	Result   string
	manifest release.Manifest
	source   release.Source
	versions string
	platform string
}

func (u Update) Tag() string {
	if u.manifest.Tag == "" {
		return "none"
	}
	return u.manifest.Tag
}

func (c Current) CheckUpdate(ctx context.Context, source release.Source, channel string) (Update, error) {
	m, err := source.Latest(ctx, channel)
	if err != nil {
		return Update{}, err
	}
	if m.Tag == "" {
		return Update{Result: "no release"}, nil
	}
	i := c.Installation
	order, err := release.CompareTags(m.Tag, i.Tag)
	if err != nil {
		return Update{}, err
	}
	if order < 0 {
		return Update{manifest: m, Result: "installed version is newer"}, nil
	}
	if order == 0 {
		if m.Revision != i.Revision {
			return Update{}, errors.New("release tag has a different revision")
		}
		return Update{manifest: m, Result: "up to date"}, nil
	}
	if i.DataFormat < m.ReadMin || i.DataFormat > m.ReadMax {
		return Update{}, errors.New("release cannot read the installed data format")
	}
	if _, err := m.Archive(i.Platform); err != nil {
		return Update{}, err
	}
	return Update{Result: "update available", manifest: m, source: source,
		versions: filepath.Join(c.Root, "versions"), platform: i.Platform}, nil
}

type PreparedUpdate struct {
	Manifest   release.Manifest
	Executable string
	FileHashes map[string]string
	dir        string
}

func (p *PreparedUpdate) Close() error {
	if p.dir == "" {
		return nil
	}
	err := os.RemoveAll(p.dir)
	if err == nil {
		p.dir = ""
	}
	return err
}

// Prepare requires the installation lock from before CheckUpdate through
// maintenance. The caller must close the result even if the switch fails.
// Neither the running server nor the installed files are changed here.
func (u Update) Prepare(ctx context.Context) (*PreparedUpdate, error) {
	if u.versions == "" {
		return nil, errors.New("no newer verified release")
	}
	if err := ensurePrivateDir(u.versions, false); err != nil {
		return nil, err
	}
	reader, err := u.source.Download(ctx, u.manifest, u.platform)
	if err != nil {
		return nil, err
	}
	free, err := availableBytes(u.versions)
	if err != nil {
		return nil, err
	}
	return u.stage(ctx, reader, free)
}

func (u Update) stage(ctx context.Context, reader *zip.Reader, free uint64) (_ *PreparedUpdate, err error) {
	for _, entry := range reader.File {
		if entry.UncompressedSize64 > free {
			return nil, errors.New("not enough space to extract the update")
		}
		free -= entry.UncompressedSize64
	}
	dir := filepath.Join(u.versions, ".prepare-"+rand.Text())
	if err := makePrivateDir(dir); err != nil {
		return nil, err
	}
	p := &PreparedUpdate{Manifest: u.manifest, Executable: filepath.Join(dir, executableName()),
		FileHashes: make(map[string]string), dir: dir}
	p.Manifest.Archives = slices.Clone(u.manifest.Archives)
	defer func() {
		if err != nil {
			err = errors.Join(err, p.Close())
		}
	}()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := makePrivateDir(filepath.Join(dir, "docs")); err != nil {
		return nil, err
	}
	for _, entry := range reader.File {
		hash, err := extract(ctx, root, entry)
		if err != nil {
			return nil, err
		}
		p.FileHashes[entry.Name] = hash
	}
	if err := verifyProgram(p.Executable, p.FileHashes[executableName()]); err != nil {
		return nil, err
	}
	if err := checkPlatform(p.Executable, u.platform); err != nil {
		return nil, err
	}
	if err := checkVersion(ctx, p.Executable, u.manifest.Tag, u.manifest.Revision); err != nil {
		return nil, err
	}
	return p, nil
}

// A mislabeled executable can still run under OS emulation.
func checkPlatform(exe, platform string) error {
	info, err := buildinfo.ReadFile(exe)
	if err != nil {
		return errors.New("cannot read update build information")
	}
	var system, arch string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			system = setting.Value
		case "GOARCH":
			arch = setting.Value
		}
	}
	if system+"-"+arch != platform {
		return errors.New("update executable does not match the installed platform")
	}
	return nil
}

// The release verifier has already checked all five names, modes and sizes.
func extract(ctx context.Context, root *os.Root, entry *zip.File) (string, error) {
	src, err := entry.Open()
	if err != nil {
		return "", err
	}
	mode := os.FileMode(0600)
	if entry.Name == executableName() {
		mode = 0700
	}
	dst, err := root.OpenFile(filepath.FromSlash(entry.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return "", errors.Join(err, src.Close())
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, h), snapshotReader{ctx, src})
	if err := errors.Join(err, src.Close(), dst.Sync(), dst.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
