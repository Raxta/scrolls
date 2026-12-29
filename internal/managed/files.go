package managed

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func openRegular(path string, private bool) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, fmt.Errorf("expected a nonempty regular file at %q", path)
	}
	if private {
		if err := checkAccess(path, info, true); err != nil {
			return nil, err
		}
	}
	return os.Open(path)
}

func fileHash(path string, private bool) (string, error) {
	f, err := openRegular(path, private)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Publish a complete file without replacing a concurrent or foreign entry.
// An interrupted copy can leave a temporary file but never a partial target.
func publish(path string, src io.Reader, mode os.FileMode, want string) error {
	return publishWith(path, src, mode, want, publishNew)
}

func publishWith(path string, src io.Reader, mode os.FileMode, want string, commit func(string, string) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), src); err != nil {
		return err
	}
	if want != "" && hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("release changed during installation")
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return commit(tmp.Name(), path)
}

func recordBytes(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func writeRecord(path string, value any) error {
	data, err := recordBytes(value)
	if err != nil {
		return err
	}
	return publish(path, bytes.NewReader(data), 0o600, "")
}

func readRecord(path string, value any) error {
	f, err := openRegular(path, true)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("invalid record %q: %w", path, err)
	}
	return nil
}

func copyFile(source, path, want string, mode os.FileMode) error {
	f, err := openRegular(source, false)
	if err != nil {
		return err
	}
	defer f.Close()
	return publish(path, f, mode, want)
}
