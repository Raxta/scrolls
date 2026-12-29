package managed

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func availableBytes(path string) (uint64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(name, &free, nil, nil)
	return free, err
}

// Windows can deny replacement while a status reader has the old file
// open. Retry the atomic rename without ever removing the previous record.
func replaceInstance(temp, target string) error {
	deadline := time.Now().Add(controlTimeout / 2)
	for {
		err := os.Rename(temp, target)
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func publishNew(temp, target string) error {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// Omit MOVEFILE_REPLACE_EXISTING. The target must still be absent.
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}

// Windows allows a running image to move, but can refuse replacement.
// Move it over its verified identical copy in versions, keeping the old
// program available even if the second rename is interrupted.
func (m *maintenance) replaceEntry(temp, target string, previous Current) error {
	err := os.Rename(temp, target)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return err
	}
	if err := verifyVersion(previous); err != nil {
		return err
	}
	hash, err := fileHash(target, true)
	if err != nil || hash != previous.Installation.BinarySHA256 {
		return errors.New("the running entry changed")
	}
	m.report(fmt.Sprintf("If interrupted here, run in PowerShell: & '%s' update", strings.ReplaceAll(previous.binary(), "'", "''")))
	if err := os.Rename(target, previous.binary()); err != nil {
		return err
	}
	m.report("Moved the running executable to its version directory")
	return publishNew(temp, target)
}

func beginRemoval(root *os.Root) error {
	// Pin the parent while MoveFileEx commits the rename without replacement.
	state, err := os.Open(filepath.Join(root.Name(), "state"))
	if err != nil {
		return err
	}
	defer state.Close()
	return publishNew(filepath.Join(root.Name(), installedRecord), filepath.Join(root.Name(), removingRecord))
}

func makePrivateDir(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid.String()
	// Protect the DACL at creation. Children inherit only this user's access.
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attr := windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(attr))
	return windows.CreateDirectory(name, &attr)
}

func checkAccess(path string, info os.FileInfo, private bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	sid := user.User.Sid
	if owner == nil || !owner.Equals(sid) {
		return fmt.Errorf("unexpected owner of %q", path)
	}
	if !private {
		return nil
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if acl == nil || acl.AceCount != 1 {
		return fmt.Errorf("expected a private ACL on %q", path)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		return err
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(sid) {
		return fmt.Errorf("expected access only for the current user on %q", path)
	}
	if info.IsDir() {
		control, _, err := sd.Control()
		if err != nil {
			return err
		}
		if control&windows.SE_DACL_PROTECTED == 0 || ace.Header.AceFlags&3 != 3 {
			return fmt.Errorf("expected a protected, inheritable ACL on %q", path)
		}
	}
	return nil
}

func directoryID(path string, info os.FileInfo) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var id windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &id); err != nil {
		return "", err
	}
	return fmt.Sprintf("%08x:%08x%08x", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow), nil
}
