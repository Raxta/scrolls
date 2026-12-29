package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"scrolls/internal/storage/fsrepo"
)

type SnapshotFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Paths use slashes and are relative to the snapshot's data directory.
// Record directories separately so empty projects and registries survive.
type Inventory struct {
	Files       []SnapshotFile `json:"files"`
	Directories []string       `json:"directories"`
}

func (in Inventory) equal(other Inventory) bool {
	return slices.Equal(in.Files, other.Files) && slices.Equal(in.Directories, other.Directories)
}

func (in Inventory) canonical() Inventory {
	var result Inventory
	for _, dir := range in.Directories {
		if dir != fsrepo.DirIndex && !strings.HasPrefix(dir, fsrepo.DirIndex+"/") {
			result.Directories = append(result.Directories, dir)
		}
	}
	for _, f := range in.Files {
		if !strings.HasPrefix(f.Path, fsrepo.DirIndex+"/") {
			result.Files = append(result.Files, f)
		}
	}
	return result
}

type snapshotReader struct {
	ctx context.Context
	src io.Reader
}

func (r snapshotReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

// An empty destination requests a read-only comparison. Each copy goes
// into a new private directory. Never follow links in a portable store.
func inventory(ctx context.Context, source, destination string, skipIndex bool) (Inventory, error) {
	in := Inventory{Files: []SnapshotFile{}, Directories: []string{}}
	root, err := os.OpenRoot(source)
	if err != nil {
		return in, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if !utf8.ValidString(name) || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return errors.New("unsupported path or file type in the data directory")
		}
		if name == fsrepo.DirIndex {
			if !entry.IsDir() {
				return errors.New("expected an index directory")
			}
			if skipIndex {
				return fs.SkipDir
			}
		}
		target := filepath.Join(destination, name)
		if entry.IsDir() {
			in.Directories = append(in.Directories, name)
			if destination != "" {
				return makePrivateDir(target)
			}
			return nil
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("expected a regular data file")
		}
		hash := sha256.New()
		reader := snapshotReader{ctx, f}
		if destination != "" {
			err = publish(target, io.TeeReader(reader, hash), 0600, "")
		} else {
			_, err = io.Copy(hash, reader)
		}
		if err != nil {
			return err
		}
		in.Files = append(in.Files, SnapshotFile{Path: name, Size: info.Size(), SHA256: hex.EncodeToString(hash.Sum(nil))})
		return nil
	})
	return in, err
}

// Allow for the complete store, two clean rebuilds and the old executable.
// SQLite and manifests can grow beyond this estimate. Every write must
// still succeed before manifest.json can be published.
func checkSpace(ctx context.Context, source, exe string, free uint64) error {
	const reserve = 8 << 20
	insufficient := errors.New("insufficient free space for backup and test restores")
	info, err := os.Stat(exe)
	if err != nil {
		return err
	}
	if free < reserve || uint64(info.Size()) > free-reserve {
		return insufficient
	}
	free -= reserve + uint64(info.Size())
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !utf8.ValidString(path) {
			return errors.New("cannot back up links or special files")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		size := uint64(info.Size())
		if size > free/3 {
			return insufficient
		}
		free -= 3 * size
		return nil
	})
}
