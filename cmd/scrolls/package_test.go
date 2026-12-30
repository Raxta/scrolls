package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"scrolls/internal/managed"
)

func TestPackageCommands(t *testing.T) {
	exe := testRelease(t)
	root, err := managed.RootDir()
	if err != nil {
		t.Fatal(err)
	}
	name, manager, profile := "homebrew", "brew", root+"-homebrew"
	if runtime.GOOS == "darwin" {
		profile = root + "-Homebrew"
	} else if runtime.GOOS == "windows" {
		name, manager, profile = "chocolatey", "choco", root+"-Chocolatey"
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	absent := func(paths ...string) {
		t.Helper()
		for _, path := range paths {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("expected %q to be absent, got %v", path, err)
			}
		}
	}
	command := func(code int, want string, args ...string) {
		t.Helper()
		checkCommand(t, exec.CommandContext(t.Context(), exe, args...), code, want)
	}
	write("scrolls.package", name)
	command(5, "scrolls install", "status")
	marker := filepath.Join(filepath.Dir(exe), "scrolls.package")
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "scrolls")
		if err := os.Symlink(exe, link); err != nil {
			t.Fatal(err)
		}
		exe = link
		if err := os.Symlink(filepath.Join(filepath.Dir(link), "missing"), marker); err != nil {
			t.Fatal(err)
		}
		command(1, "cannot determine installation type", "status")
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{"", "other", "../" + name, name + "\n\r\n", name + strings.Repeat(" ", 100)} {
		write(marker, invalid)
		command(1, "cannot determine installation type", "start")
	}
	write(marker, name+"\r\n")
	command(5, "scrolls start", "status")
	command(0, "absent", "stop")
	command(0, manager+" upgrade scrolls", "--help")
	for _, cmd := range []string{"install", "uninstall", "rollback", "update", "update --check"} {
		command(1, manager+" upgrade scrolls", strings.Fields(cmd)...)
	}
	absent(root, profile)
	write(marker, name+"\n")
	data := filepath.Join(profile, "data")
	command(0, "Data: "+data, "start", "--listen", "127.0.0.1:0")
	defer func() { _ = exec.Command(exe, "stop").Run() }()
	command(0, "running", "start")
	command(1, "identical running instance", "start", "--listen", "127.0.0.1:18080")
	command(0, "running", "status")
	command(0, "stopped", "stop")
	command(0, "stopped", "stop")
	command(3, "stopped", "status")
	absent(root, filepath.Join(profile, "versions"), filepath.Join(profile, "bin"))
	if err := os.Rename(data, data+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	command(1, "unknown", "status")
	command(1, "cannot load", "start")
}
