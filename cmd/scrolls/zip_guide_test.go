package main

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"scrolls/internal/config"
	"scrolls/internal/managed"
)

// Use the real guide bytes, a disposable signing key and the same offline
// release transport as the interruption tests. Exercise the host shell.
func TestZIPGuide(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	source := buildCandidate(t)
	candidateKey := os.Getenv("SCROLLS_TEST_PUBLIC")
	dir := filepath.Dir(testRelease(t))
	for _, name := range []string{"docs/first-run.md", "docs/first-run.ru.md", "LICENSE", "THIRD_PARTY_NOTICES.txt"} {
		data, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	signTestRelease(t, dir)
	initialKey := os.Getenv("SCROLLS_TEST_PUBLIC")
	downloads := t.TempDir()
	archive := "scrolls-v1.2.3-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip"
	for _, name := range []string{archive, "manifest.json", "manifest.json.sig", "SHA256SUMS"} {
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(downloads, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(downloads)
	bundle, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	// Only extract our own fixture, next to the four authenticated downloads.
	if err := os.CopyFS(downloads, &bundle.Reader); err != nil {
		t.Fatal(err)
	}
	exe, lang, startCommand := "./scrolls", "sh", `"$app" start`
	if runtime.GOOS == "windows" {
		exe, lang, startCommand = "./scrolls.exe", "powershell", "& $app start"
	} else if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for _, name := range []string{"docs/first-run.md", "docs/first-run.ru.md"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		guide, _, ok := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n## 1.")
		if !ok {
			t.Fatal("missing portable demo in " + name)
		}
		for _, command := range []string{"install", "start", "status", "stop", "update", "rollback", "uninstall"} {
			out, err := exec.CommandContext(t.Context(), exe, command, "--help").CombinedOutput()
			if err != nil {
				t.Fatal(err)
			}
			usage, _, _ := strings.Cut(string(out), "\n")
			if !strings.HasPrefix(usage, "Usage: scrolls "+command) || !strings.Contains(guide, "\n"+strings.TrimPrefix(usage, "Usage: ")+"\n") {
				t.Fatalf("%s must match %s", name, usage)
			}
		}
		snippets := regexp.MustCompile("(?m)^```"+lang+"\n([\\s\\S]*?)\n```$").FindAllStringSubmatch(guide, -1)
		if len(snippets) != 7 {
			t.Fatalf("%s has %d managed examples for %s", name, len(snippets), lang)
		}
		for i, s := range snippets {
			if len(blocks) <= i {
				blocks = append(blocks, s[1])
			} else if blocks[i] != s[1] {
				t.Fatalf("translations differ at %s example %d", lang, i+1)
			}
		}
	}
	install, adopt, start, check, update, rollback, remove := blocks[0], blocks[1], blocks[2], blocks[3], blocks[4], blocks[5], blocks[6]
	// Reuse the documented path assignment in each fresh shell.
	setup, _, ok := strings.Cut(start, startCommand)
	if !ok {
		t.Fatal("missing installed start command")
	}
	run := func(script, input, want string) {
		t.Helper()
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(t.Context(), "pwsh.exe", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'\n$PSNativeCommandUseErrorActionPreference=$true\n$data=$env:SCROLLS_TEST_DATA\n"+script)
		} else {
			cmd = exec.CommandContext(t.Context(), "sh", "-ec", "data=$SCROLLS_TEST_DATA\n"+script)
		}
		cmd.Stdin = strings.NewReader(input)
		checkCommand(t, cmd, 0, want)
	}
	t.Setenv(config.EnvListen, "127.0.0.1:0")
	t.Setenv("SCROLLS_TEST_SOURCE", source)
	t.Setenv("SCROLLS_TEST_DATA", "")
	run(install, "", "Installed v1.2.3")
	defer func() { _ = exec.Command(exe, "stop").Run() }()
	run(start, "", "State: running")
	t.Setenv("SCROLLS_TEST_PUBLIC", candidateKey)
	run(setup+check, "", "Result: update available")
	run(setup+update, "yes\n", "Updated to v1.2.4")
	run(setup+rollback, "yes\n", "Rollback complete")
	c, err := managed.Load()
	if err != nil {
		t.Fatal(err)
	}
	run(setup+remove, "yes\n", "Removed Scrolls")
	t.Setenv("SCROLLS_TEST_PUBLIC", initialKey)
	t.Setenv("SCROLLS_TEST_DATA", c.Profile.DataDir)
	run(adopt, "yes\n", "Installed v1.2.3")
	after, err := managed.Load()
	if err != nil || after.Profile.DataIdentity != c.Profile.DataIdentity {
		t.Fatalf("wrong retained store: %v", err)
	}
	run(start, "", "State: running")
	run(setup+remove, "yes\n", "Removed Scrolls")
}
