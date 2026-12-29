package release

import (
	"archive/zip"
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const maxArchive = 256 << 20

// VerifyDownload does not execute or extract the download. It returns the
// hashes of the exact files that the installer may copy from the extracted ZIP.
func VerifyDownload(key *mldsa.PublicKey, tag, revision, platform, dir string) (map[string]string, error) {
	data, err := readFile(filepath.Join(dir, "manifest.json"), MaxManifestSize)
	if err != nil {
		return nil, err
	}
	sig, err := readFile(filepath.Join(dir, "manifest.json.sig"), mldsa.MLDSA65SignatureSize)
	if err != nil {
		return nil, err
	}
	manifest, err := VerifyManifest(key, data, sig, tag, revision)
	if err != nil {
		return nil, err
	}
	sums, err := readFile(filepath.Join(dir, "SHA256SUMS"), MaxManifestSize)
	if err != nil || string(sums) != manifest.Checksums() {
		return nil, errors.New("SHA256SUMS does not match the signed manifest")
	}
	a, err := manifest.Archive(platform)
	if err != nil {
		return nil, err
	}
	// Inspect the same bytes that passed authentication, even if a new
	// download replaces the archive during verification.
	if a.Size > maxArchive {
		return nil, errors.New("release ZIP exceeds 256 MiB")
	}
	content, err := readFile(filepath.Join(dir, a.Name), a.Size)
	if err != nil {
		return nil, err
	}
	reader, err := a.open(content)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]string, len(reader.File))
	for _, entry := range reader.File {
		f, err := entry.Open()
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return nil, errors.New("cannot verify ZIP entry")
		}
		hashes[entry.Name] = hex.EncodeToString(h.Sum(nil))
	}
	return hashes, nil
}

// Both installation and update use the same authenticated, fixed inventory.
func (a Archive) open(content []byte) (*zip.Reader, error) {
	if err := a.Verify(a.Name, bytes.NewReader(content)); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(content), a.Size)
	if err != nil {
		return nil, err
	}
	binary := "scrolls"
	if a.OS == "windows" {
		binary += ".exe"
	}
	names := []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "docs/first-run.md", "docs/first-run.ru.md", binary}
	if len(reader.File) != len(names) {
		return nil, errors.New("unexpected ZIP contents")
	}
	remaining := uint64(maxArchive)
	for i, entry := range reader.File {
		if entry.Name != names[i] || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > remaining {
			return nil, errors.New("unexpected ZIP entry")
		}
		remaining -= entry.UncompressedSize64
	}
	return reader, nil
}

func readFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("invalid release file %q", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file too large: %q", path)
	}
	return data, nil
}
