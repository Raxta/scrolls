package datalock

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func mutexName(f *os.File) (*uint16, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return nil, os.NewSyscallError("GetFileInformationByHandle", err)
	}
	name := fmt.Sprintf("Global\\Scrolls-Data-%08x-%08x%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	return windows.StringToUTF16Ptr(name), nil
}

func busy(f *os.File) (bool, error) {
	name, err := mutexName(f)
	if err != nil {
		return false, err
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return false, nil
	}
	if err != nil {
		return false, os.NewSyscallError("OpenMutex", err)
	}
	return true, windows.CloseHandle(h)
}

func (l *Lock) Inherit(cmd *exec.Cmd) (uintptr, error) {
	if err := windows.SetHandleInformation(windows.Handle(l.handle), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		return 0, err
	}
	cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(l.handle))
	return l.handle, nil
}

func (l *Lock) lock(inherited uintptr) (func() error, error) {
	f := l.file
	// Directory share restrictions also block atomic renames. Instead,
	// reserve the filesystem identity across sessions until the last
	// handle closes. No thread owns the mutex or needs to release it.
	name, err := mutexName(f)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if inherited != 0 {
		compare := windows.NewLazySystemDLL("kernelbase.dll").NewProc("CompareObjectHandles")
		if uintptr(h) == inherited || !errors.Is(err, windows.ERROR_ALREADY_EXISTS) || compare.Find() != nil {
			windows.CloseHandle(h)
			return nil, errors.New("missing data reservation")
		}
		same, _, _ := compare.Call(uintptr(h), inherited)
		if same == 0 {
			windows.CloseHandle(h)
			return nil, errors.New("inherited lock does not match data")
		}
		windows.CloseHandle(windows.Handle(inherited))
		err = nil
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(h)
		return nil, ErrBusy
	}
	if err != nil {
		return nil, os.NewSyscallError("CreateMutex", err)
	}
	l.handle = uintptr(h)
	return func() error {
		return errors.Join(f.Close(), windows.CloseHandle(h))
	}, nil
}
