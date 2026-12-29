//go:build unix

package datalock

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

func (l *Lock) Inherit(cmd *exec.Cmd) (uintptr, error) {
	cmd.ExtraFiles = append(cmd.ExtraFiles, l.file)
	return uintptr(2 + len(cmd.ExtraFiles)), nil
}

func (l *Lock) lock(inherited uintptr) (func() error, error) {
	f := l.file
	if inherited != 0 {
		if inherited < 3 {
			return nil, errors.New("invalid inherited descriptor")
		}
		unix.CloseOnExec(int(inherited))
		parent := os.NewFile(inherited, l.Dir)
		want, err := f.Stat()
		got, statErr := parent.Stat()
		if err != nil || statErr != nil || !os.SameFile(want, got) {
			parent.Close()
			return nil, errors.New("inherited lock does not match data")
		}
		if err := f.Close(); err != nil {
			parent.Close()
			return nil, err
		}
		l.file = parent
		f = parent
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, os.NewSyscallError("flock", err)
	}
	return f.Close, nil
}

func busy(f *os.File) (bool, error) {
	// A shared probe conflicts only with the child's exclusive lock.
	err := unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, os.NewSyscallError("flock", err)
	}
	return false, nil
}
