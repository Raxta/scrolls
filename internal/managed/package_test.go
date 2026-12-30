package managed

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"scrolls/internal/config"
)

func TestPackageReplacement(t *testing.T) {
	base := canonicalTemp(t)
	t.Setenv("HOME", base)
	t.Setenv("LOCALAPPDATA", base)
	d := Distribution{Manager: "brew", tag: "v0.1.0", revision: testRevision, executable: filepath.Join(base, executableName())}
	if runtime.GOOS == "windows" {
		d.Manager = "choco"
	}
	old, lock, err := d.LockInstallation(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if old.binary() != d.executable || old.Installation.InstallID != old.Profile.ProfileID {
		t.Fatal("expected a package executable and stable profile ID")
	}
	cfg, err := old.StartConfig(config.StartOptions{}, nil, func(role string) (string, error) {
		return "synthetic-" + role, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(old.runDir(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := old.controlKey(true); err != nil {
		t.Fatal(err)
	}
	child, err := old.newChild(t.Context(), cfg, "active")
	if err != nil {
		t.Fatal(err)
	}
	defer child.listener.Close()
	defer child.lock.Close()
	if err := child.Running(); err != nil {
		t.Fatal(err)
	}
	d.tag = "v0.1.1"
	next, err := d.Load()
	if err != nil || next.Profile != old.Profile {
		t.Fatalf("profile changed on replacement: %v", err)
	}
	if i, err := next.Inspect(t.Context()); err != nil || i.Tag != "v0.1.0" {
		t.Fatalf("could not identify running previous version: %v", err)
	}
	if _, err := next.Start(t.Context(), config.StartOptions{}, nil, nil); err == nil || !strings.Contains(err.Error(), "scrolls stop") {
		t.Fatalf("expected previous version refusal, got %v", err)
	}
	// Only package installations accept a previous tag.
	standalone := next
	standalone.packageBinary = ""
	if _, err := standalone.readInstance(); err == nil {
		t.Fatal("accepted a stale standalone instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- next.Stop(ctx) }()
	select {
	case <-child.StopRequested():
	case <-ctx.Done():
		t.Fatal("missing authenticated stop request")
	}
	if err := child.Finish(0); err != nil {
		t.Fatal(err)
	}
	child.lock.Close()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if i, err := next.Inspect(ctx); err != nil || i.State != "stopped" || i.Tag != d.tag {
		t.Fatalf("unexpected status: %q %q %v", i.State, i.Tag, err)
	}
	if restored, err := next.StartConfig(config.StartOptions{}, nil, nil); err != nil || restored != cfg {
		t.Fatalf("failed to keep settings and credentials: %v", err)
	}
	if err := os.Remove(filepath.Join(old.Root, "config", "profile.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.load(old.Root, true); err == nil {
		t.Fatal("silently adopted existing data without its profile")
	}
}
