//go:build unix

package managed

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func availableBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}

func makePrivateDir(path string) error {
	return os.Mkdir(path, 0o700)
}

func createInstallTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".install-*")
}

func createServerLog(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0600)
}

func createUpdateFile(root *os.Root, name string, mode os.FileMode) (*os.File, error) {
	return root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
}

func replaceInstance(temp, target string) error { return os.Rename(temp, target) }

func (m *maintenance) replaceEntry(temp, target string, previous Current) error {
	return os.Rename(temp, target)
}

func publishNew(temp, target string) error {
	return os.Link(temp, target)
}

func beginRemoval(root *os.Root) error {
	return root.Rename(installedRecord, removingRecord)
}

func checkAccess(path string, info os.FileInfo, private bool) error {
	stat := info.Sys().(*syscall.Stat_t)
	// A portable store may be readable by others. Never change its mode.
	forbidden := os.FileMode(0o022)
	if private {
		forbidden = 0o077
	}
	if stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&forbidden != 0 ||
		(info.IsDir() && info.Mode().Perm()&0o700 != 0o700) {
		return fmt.Errorf("unsafe ownership or permissions on %q", path)
	}
	return nil
}

func directoryID(path string, info os.FileInfo) (string, error) {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), nil
}
