package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"scrolls/internal/managed"
)

const consoleStart = "--console-start"

// A second copy of check owns the console even on a headless runner.
// The outer check waits for it to exit before invoking status.
func (t trial) terminal() *exec.Cmd {
	cmd := t.command(must(os.Executable()), consoleStart)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	return cmd
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != consoleStart {
		return
	}
	work, err := os.Getwd()
	if err != nil || work != os.Getenv("LOCALAPPDATA") || filepath.Join(work, next) != os.Getenv("SCROLLS_ACCEPTANCE_SOURCE") {
		os.Exit(2)
	}
	root, err := managed.RootDir()
	if err != nil {
		os.Exit(1)
	}
	start := exec.Command(filepath.Join(root, "bin", "scrolls.exe"), "start")
	start.Stdin, start.Stdout, start.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := start.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// If the server inherited the console, the launcher could exit while
	// the console stayed open. Only this helper may remain attached.
	list := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")
	var pid uint32
	n, _, err := list.Call(uintptr(unsafe.Pointer(&pid)), 1)
	if n == 0 {
		fmt.Fprintln(os.Stderr, "cannot inspect the test console", err)
		os.Exit(1)
	}
	if n != 1 || pid != uint32(os.Getpid()) {
		fmt.Fprintln(os.Stderr, "unexpected console membership after start", n)
		os.Exit(1)
	}
	os.Exit(0)
}
