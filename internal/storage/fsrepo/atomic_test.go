package fsrepo

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAtomicWriteFileCreateAndOverwrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "dir", "entity.md")

	first := []byte("first version\n")
	if err := AtomicWriteFile(target, first, 0o644); err != nil {
		t.Fatalf("AtomicWriteFile(first) error = %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(first) error = %v", err)
	}
	if !bytes.Equal(got, first) {
		t.Fatalf("content = %q, want %q", got, first)
	}

	second := []byte("second version with updated content\n")
	if err := AtomicWriteFile(target, second, 0o644); err != nil {
		t.Fatalf("AtomicWriteFile(second) error = %v", err)
	}
	got, err = os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile(second) error = %v", err)
	}
	if !bytes.Equal(got, second) {
		t.Fatalf("content = %q, want %q", got, second)
	}

	assertNoTempFiles(t, filepath.Dir(target))
}

func TestAtomicWriteFileRenameRetrySucceedsOnThirdAttempt(t *testing.T) {
	origRename := renameFunc
	origSleep := sleepFunc
	t.Cleanup(func() {
		renameFunc = origRename
		sleepFunc = origSleep
	})

	attempts := 0
	sleeps := 0
	renameFunc = func(oldpath, newpath string) error {
		attempts++
		if attempts < 3 {
			return errors.New("simulated Windows Defender lock")
		}
		return os.Rename(oldpath, newpath)
	}
	sleepFunc = func(time.Duration) {
		sleeps++
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "doc.md")
	want := []byte("saved on 3rd attempt\n")

	if err := AtomicWriteFile(target, want, 0o644); err != nil {
		t.Fatalf("AtomicWriteFile() unexpected error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("rename attempts = %d, want 3", attempts)
	}
	if sleeps != 2 {
		t.Fatalf("sleep calls = %d, want 2", sleeps)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("content = %q, want %q", got, want)
	}
	assertNoTempFiles(t, dir)
}

func TestAtomicWriteFileRenameFailureCleansUpTempFile(t *testing.T) {
	origRename := renameFunc
	origSleep := sleepFunc
	t.Cleanup(func() {
		renameFunc = origRename
		sleepFunc = origSleep
	})

	attempts := 0
	renameFunc = func(oldpath, newpath string) error {
		attempts++
		return errors.New("persistent lock error")
	}
	sleepFunc = func(time.Duration) {}

	dir := t.TempDir()
	target := filepath.Join(dir, "doc.md")
	original := []byte("original content\n")
	if err := os.WriteFile(target, original, 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	err := AtomicWriteFile(target, []byte("new content\n"), 0o644)
	if err == nil {
		t.Fatal("expected error after 3 failed rename attempts, got nil")
	}
	if attempts != maxRenameAttempts {
		t.Fatalf("rename attempts = %d, want %d", attempts, maxRenameAttempts)
	}

	// Original file must remain intact and no temp files should remain.
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("original file corrupted: got %q, want %q", got, original)
	}
	assertNoTempFiles(t, dir)
}

func TestAtomicWriteFileConcurrentDifferentFiles(t *testing.T) {
	dir := t.TempDir()
	const workers = 16
	const iterations = 10

	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			target := filepath.Join(dir, fmt.Sprintf("worker-%02d.md", id))
			for i := 0; i < iterations; i++ {
				payload := []byte(fmt.Sprintf("worker=%d iter=%d\n", id, i))
				if err := AtomicWriteFile(target, payload, 0o644); err != nil {
					errCh <- err
					return
				}
				got, err := os.ReadFile(target)
				if err != nil {
					errCh <- err
					return
				}
				if !bytes.Equal(got, payload) {
					errCh <- fmt.Errorf("worker %d iter %d: got %q, want %q", id, i, got, payload)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent atomic write error: %v", err)
	}
	assertNoTempFiles(t, dir)
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file found: %s", e.Name())
		}
	}
}
