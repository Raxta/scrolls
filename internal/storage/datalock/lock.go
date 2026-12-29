// Package datalock coordinates writers to one local Scrolls data directory.
package datalock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var ErrBusy = errors.New("data directory is already in use; stop the other writer or select a different directory")

type Lock struct {
	Dir     string
	file    *os.File
	handle  uintptr
	release func() error
}

func (l *Lock) Close() error {
	return l.release()
}

// Busy observes the writer without making concurrent observers look like
// writers. The result is a snapshot, never permission to modify the store.
func Busy(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	return busy(f)
}

// Acquire locks an existing directory without waiting. Use Lock.Dir
// for all access and close the lock after the last writer stops.
// The OS releases the lock on process exit, including after a crash.
func Acquire(dir string) (*Lock, error) {
	return acquire(dir, 0)
}

// Adopt checks and holds the reservation inherited from a maintenance
// process. A missing handle must never fall back to an unlocked start.
func Adopt(dir string, handle uintptr) (*Lock, error) {
	if handle == 0 {
		return nil, errors.New("missing inherited data lock")
	}
	return acquire(dir, handle)
}

func acquire(dir string, inherited uintptr) (*Lock, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	l := &Lock{Dir: path, file: f}
	release, err := l.lock(inherited)
	if err != nil {
		_ = l.file.Close()
		return nil, err
	}
	l.release = sync.OnceValue(release)
	return l, nil
}
