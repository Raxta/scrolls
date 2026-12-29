// Command check runs the managed installation gate without a build toolchain.
// It receives only two signed fixture downloads and a browser.
package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"scrolls/internal/managed"
	"scrolls/internal/release"
	"scrolls/internal/storage/datalock"
)

const (
	first    = "v1.2.3"
	next     = "v1.2.4"
	platform = runtime.GOOS + "-" + runtime.GOARCH
)

var revisions = map[string]string{first: strings.Repeat("a", 40), next: strings.Repeat("b", 40)}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func require(ok bool, message string) {
	if !ok {
		panic(message)
	}
}

func must[T any](value T, err error) T {
	check(err)
	return value
}

func main() {
	// Only stdout is returned to the maintainer. Keep local diagnostic
	// paths, environment and process output out of the report.
	defer func() {
		if err := recover(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			fmt.Println("FAIL")
			os.Exit(1)
		}
	}()
	fmt.Println("Managed acceptance", platform, runtime.Version())
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	run(ctx)
	fmt.Println("PASS")
}

func stage(label string, fn func()) {
	fmt.Print(label, " ... ")
	fn()
	fmt.Println("PASS")
}

func run(ctx context.Context) {
	kit := filepath.Dir(must(os.Executable()))
	work := must(filepath.EvalSymlinks(must(os.MkdirTemp("", "scrolls-check-"))))
	defer os.RemoveAll(work)
	check(os.Setenv("LOCALAPPDATA", work))
	check(os.Setenv("HOME", work))
	root := must(managed.RootDir())
	require(strings.HasPrefix(root, work+string(filepath.Separator)), "installation is not isolated")

	bin := "scrolls"
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	downloads, source := filepath.Join(work, first), filepath.Join(work, next)
	for _, tag := range []string{first, next} {
		dir := filepath.Join(work, tag)
		check(os.Mkdir(dir, 0700))
		archive := "scrolls-" + tag + "-" + platform + ".zip"
		for _, name := range []string{archive, "SHA256SUMS", "manifest.json", "manifest.json.sig"} {
			check(os.WriteFile(filepath.Join(dir, name), must(os.ReadFile(filepath.Join(kit, tag, name))), 0600))
		}
		key := must(release.TrustedKey(tag))
		must(release.VerifyDownload(key, tag, revisions[tag], platform, dir))
		path := filepath.Join(dir, archive)
		fmt.Println(tag, revisions[tag], archive, digest(path))
		if tag == first {
			bundle := must(zip.OpenReader(path))
			check(os.CopyFS(dir, &bundle.Reader))
			check(bundle.Close())
			check(os.Chmod(filepath.Join(dir, bin), 0700))
		}
	}
	check(os.WriteFile(filepath.Join(source, "releases"), []byte(fmt.Sprintf("[{\"tag_name\":%q}]", next)), 0600))
	check(os.WriteFile(filepath.Join(source, next), []byte(fmt.Sprintf("{\"sha\":%q}", revisions[next])), 0600))

	test := trial{ctx: ctx, work: work, source: source, entry: filepath.Join(root, "bin", bin),
		harness: rand.Text(), agent: rand.Text()}
	exe := filepath.Join(downloads, bin)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		test.ctx = cleanup
		_ = test.command(exe, "stop").Run()
	}()
	stage("Reject unsigned installation", func() {
		sig := filepath.Join(downloads, "manifest.json.sig")
		original := must(os.ReadFile(sig))
		check(os.WriteFile(sig, []byte("invalid"), 0600))
		test.expect(test.command(exe, "install"), 1, "release verification failed")
		_, err := os.Stat(root)
		require(os.IsNotExist(err), "unverified installation created")
		check(os.WriteFile(sig, original, 0600))
	})
	var initial managed.Current
	stage("Install twice from ZIP", func() {
		install := func() {
			test.expect(test.command(exe, "install", "--listen", "127.0.0.1:0"), 0, "Installed "+first)
		}
		install()
		initial = must(managed.Load())
		install()
		require(must(managed.Load()).Installation.InstallID == initial.Installation.InstallID, "install was not idempotent")
		test.cli(3, "State: stopped", "status")
	})
	stage("Reject an occupied port and a second data writer", func() {
		listener := must(net.Listen("tcp4", "127.0.0.1:0"))
		defer listener.Close()
		test.cli(1, "start failed", "start", "--listen", listener.Addr().String())
		test.withLock(initial.Profile.DataDir, func() { test.cli(1, "start failed", "start") })
	})
	stage("Close launching terminal and check detached server", func() {
		test.expect(test.terminal(), 0, "State: running")
		test.running(first)
	})
	stage("Create ticket, assignment, document history and attachment over MCP", func() {
		test.seed()
		test.inspectData(false)
		test.board("Before update")
	})
	stage("Stop, restart and read persisted data", func() {
		test.cli(0, "State: stopped", "stop")
		test.cli(3, "State: stopped", "status")
		test.cli(0, "State: running", "start")
		test.running(first)
		test.inspectData(false)
	})
	before := inventory(initial.Profile.DataDir)
	stage("Reject incomplete ZIP and concurrent update", func() {
		test.cli(0, "Result: update available", "update", "--check")
		test.withLock(root, func() { test.cli(1, "cannot read a managed installation", "update") })
		path := filepath.Join(source, "scrolls-"+next+"-"+platform+".zip")
		d := must(os.ReadFile(path))
		check(os.WriteFile(path, d[:len(d)/2], 0600))
		test.cli(1, "update failed", "update")
		check(os.WriteFile(path, d, 0600))
		test.sameServer(first)
		before.compare(initial.Profile.DataDir)
	})
	stage("Recover after interruption between selection and first start", func() {
		update := test.command(test.entry, "update")
		update.Env = append(update.Env, "SCROLLS_ACCEPTANCE_INTERRUPT=1")
		test.expect(update, 85, "Selected the installation record")
		test.cli(0, "Recovered "+first, "update")
		test.sameServer(first)
		before.compare(initial.Profile.DataDir)
	})
	stage("Resume the original version on candidate startup failure", func() {
		update := test.command(test.entry, "update")
		update.Env = append(update.Env, "TEST_FAIL_FIRST_START=1")
		test.expect(update, 1, "Recovering "+first)
		test.sameServer(first)
		before.compare(initial.Profile.DataDir)
	})
	var updated managed.Current
	stage("Update and verify the snapshot, all canonical bytes, roles and board", func() {
		test.cli(0, "Updated to "+next, "update")
		updated = test.sameServer(next)
		require(updated.Profile == initial.Profile, "data selection changed")
		before.compare(updated.Profile.DataDir)
		before.snapshot(updated, updated.Installation.PreviousSnapshot, first)
		test.inspectData(false)
		test.board("After update")
	})
	stage("Write after update and reject incomplete backup", func() {
		test.addWork()
		test.inspectData(true)
		name := filepath.Join(root, "backups", updated.Installation.PreviousSnapshot, "data", "projects", "accept", "project.md")
		check(os.Rename(name, name+".missing"))
		test.cli(1, "rollback failed", "rollback")
		check(os.Rename(name+".missing", name))
		test.sameServer(next)
		test.inspectData(true)
	})
	later := inventory(updated.Profile.DataDir)
	var restored managed.Current
	stage("Roll back to a separate store and verify both snapshots, roles and board", func() {
		test.cli(0, "Rollback complete", "rollback")
		restored = test.sameServer(first)
		require(restored.Profile.DataIdentity != updated.Profile.DataIdentity, "same store after rollback")
		before.compare(restored.Profile.DataDir)
		before.snapshot(restored, updated.Installation.PreviousSnapshot, first)
		later.compare(updated.Profile.DataDir)
		later.snapshot(restored, restored.Installation.PreservedSnapshot, next)
		test.inspectData(false)
		test.board("After rollback")
	})
	stage("Remove, reinstall and reuse the verified store", func() {
		test.cli(0, "State: stopped", "stop")
		test.expect(test.command(exe, "uninstall"), 0, "Removed Scrolls")
		test.expect(test.command(exe, "status"), 5, "State: absent")
		test.expect(test.command(exe, "install", "--data-dir", restored.Profile.DataDir), 0, "Installed "+first)
		test.cli(0, "State: running", "start")
		test.running(first)
		require(must(managed.Load()).Profile.DataIdentity == restored.Profile.DataIdentity, "wrong store")
		before.compare(restored.Profile.DataDir)
		test.inspectData(false)
		test.cli(0, "State: stopped", "stop")
		test.expect(test.command(exe, "uninstall"), 0, "Removed Scrolls")
		later.snapshot(restored, restored.Installation.PreservedSnapshot, next)
	})
}

type trial struct {
	ctx                                       context.Context
	work, source, entry, harness, agent, addr string
}

func (t trial) command(exe string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(t.ctx, exe, args...)
	cmd.Dir = t.work
	cmd.Env = []string{
		"HOME=" + t.work, "LOCALAPPDATA=" + t.work, "USERPROFILE=" + t.work, "PATH=" + t.work,
		"TEMP=" + t.work, "TMP=" + t.work, "TMPDIR=" + t.work, "SHELL=/bin/sh",
		"SCROLLS_ACCEPTANCE_SOURCE=" + t.source,
		"SCROLLS_AGENT_TOKEN=" + t.agent, "SCROLLS_HARNESS_TOKEN=" + t.harness,
	}
	return cmd
}

func (t trial) expect(cmd *exec.Cmd, code int, want string) {
	cmd.Stdin = strings.NewReader("yes\n")
	data, err := cmd.CombinedOutput()
	out := string(data)
	require(!strings.Contains(out, t.harness) && !strings.Contains(out, t.agent), "token in output")
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || !strings.Contains(out, want) {
		panic(fmt.Sprintf("expected %d and %q: %v %s", code, want, err, out))
	}
}

func (t trial) cli(code int, want string, args ...string) {
	t.expect(t.command(t.entry, args...), code, want)
}

func (t trial) withLock(root string, fn func()) {
	lock := must(datalock.Acquire(root))
	defer lock.Close()
	fn()
}

func (t *trial) running(tag string) managed.Current {
	t.cli(0, tag+" (revision "+revisions[tag]+")", "--version")
	t.cli(0, "State: running", "status")
	current := must(managed.Load())
	instance := must(current.Inspect(t.ctx))
	require(instance.Tag == tag && instance.State == "running" && strings.HasPrefix(instance.Listen, "127.0.0.1:"), "unexpected instance")
	t.addr = instance.Listen
	return current
}

func (t *trial) sameServer(tag string) managed.Current {
	addr := t.addr
	current := t.running(tag)
	require(t.addr == addr, "address changed")
	return current
}
