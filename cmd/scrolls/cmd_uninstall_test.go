package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"scrolls/internal/managed"
)

func TestUninstallCLI(t *testing.T) {
	exe := testRelease(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	runCommand := func(bin, input string, code int, want string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdin = strings.NewReader(input)
		checkCommand(t, cmd, code, want)
	}
	runCommand(exe, "", 0, "Usage:", "uninstall", "--help")
	runCommand(exe, "", 2, "invalid uninstall", "uninstall", "--force")
	runCommand(exe, "", 0, "absent", "uninstall")
	runCommand(exe, "", 0, "Installed", "install", "--listen", "127.0.0.1:0")
	c, err := managed.Load()
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(c.Root, "bin", filepath.Base(exe))
	runCommand(entry, "", 0, "running", "start")
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		if err := exec.CommandContext(cleanup, exe, "stop").Run(); err != nil {
			t.Error(err)
		}
	}()
	runCommand(exe, "yes\n", 1, "scrolls stop", "uninstall")
	runCommand(entry, "", 0, "running", "status")
	runCommand(entry, "", 0, "stopped", "stop")
	runCommand(exe, "no\n", 1, "Keep data:", "uninstall")
	runCommand(entry, "", 3, "stopped", "status")
	if runtime.GOOS == "windows" {
		runCommand(entry, "yes\n", 1, "Windows locks", "uninstall")
		runCommand(entry, "", 3, "stopped", "status")
		entry = exe
	}
	runCommand(entry, "yes\n", 0, "Removed Scrolls", "uninstall")
	runCommand(exe, "", 0, "absent", "uninstall")
	runCommand(exe, "", 5, "absent", "status")
	for _, name := range []string{"state/install.json", "state/uninstalling.json", "run/control.key", "run/instance.json"} {
		if _, err := os.Lstat(filepath.Join(c.Root, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", name, err)
		}
	}
	runCommand(exe, "yes\n", 1, "--data-dir", "install")
	runCommand(exe, "no\n", 1, "canceled", "install", "--data-dir", c.Profile.DataDir)
	runCommand(exe, "yes\n", 0, "Installed", "install", "--data-dir", c.Profile.DataDir)
	again, err := managed.Load()
	if err != nil || again.Profile != c.Profile || again.Installation.InstallID == c.Installation.InstallID {
		t.Fatal("reinstall did not preserve the profile under a new installation")
	}
	runCommand(exe, "", 0, "running", "start")
	runCommand(exe, "", 0, "stopped", "stop")
}
