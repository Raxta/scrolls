package fsrepo

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultFilePerm   os.FileMode = 0o644
	defaultDirPerm    os.FileMode = 0o755
	maxRenameAttempts             = 3
)

var (
	renameBackoffs = []time.Duration{
		15 * time.Millisecond,
		35 * time.Millisecond,
	}
	renameFunc = os.Rename
	sleepFunc  = time.Sleep
)

// AtomicWriteFile writes data to targetPath atomically by creating a temporary file
// in targetPath's directory, executing Write -> Sync -> Close, and renaming it over
// targetPath with a short retry loop (up to 3 attempts) to handle transient file
// locks such as Windows Defender scans.
func AtomicWriteFile(targetPath string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = defaultFilePerm
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, defaultDirPerm); err != nil {
		return fmt.Errorf("create parent directory %q: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpPath := tmpFile.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp file %q: %w", tmpPath, err)
	}

	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod temp file %q: %w", tmpPath, err)
	}

	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("sync temp file %q: %w", tmpPath, err)
	}

	// Closing the file descriptor prior to os.Rename is required on Windows.
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp file %q: %w", tmpPath, err)
	}

	if err := renameWithRetry(tmpPath, targetPath); err != nil {
		return fmt.Errorf("atomic rename %q -> %q: %w", tmpPath, targetPath, err)
	}

	cleanup = false
	return nil
}

func renameWithRetry(src, dst string) error {
	var lastErr error
	for attempt := 0; attempt < maxRenameAttempts; attempt++ {
		if err := renameFunc(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt < maxRenameAttempts-1 {
			delay := 25 * time.Millisecond
			if attempt < len(renameBackoffs) {
				delay = renameBackoffs[attempt]
			}
			sleepFunc(delay)
		}
	}
	return lastErr
}
