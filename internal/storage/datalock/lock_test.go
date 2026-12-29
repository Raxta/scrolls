package datalock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireOwnership(t *testing.T) {
	dir := t.TempDir()
	if busy, err := Busy(dir); err != nil || busy {
		t.Fatalf("before acquire: %t, %v", busy, err)
	}
	old, err := Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if busy, err := Busy(dir); err != nil || !busy {
		t.Fatalf("held: %t, %v", busy, err)
	}
	// A delayed close must not release the new owner's handle.
	if err := old.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if other, err := Acquire(dir); !errors.Is(err, ErrBusy) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("want busy, got %v", err)
	}
}

func TestAcquireRequiresExistingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	if _, err := Acquire(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(path); err == nil {
		t.Fatal("locked a regular file")
	}
}
