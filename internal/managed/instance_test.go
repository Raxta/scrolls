package managed

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"scrolls/internal/config"
)

func TestInspectWaitsForPublication(t *testing.T) {
	c := Current{Root: t.TempDir(), Installation: Installation{InstallID: "test", Tag: "v1.0.0"}}
	if err := ensurePrivateDir(c.runDir(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.controlKey(true); err != nil {
		t.Fatal(err)
	}
	ch, err := c.newChild(t.Context(), config.Config{}, "test-child")
	if err != nil {
		t.Fatal(err)
	}
	defer ch.listener.Close()
	defer ch.lock.Close()
	// Recreate the interval after the child locks run and before its first
	// atomic publication. A lock alone cannot identify a live instance.
	if err := os.Remove(c.recordPath()); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if _, err := c.Inspect(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing record: expected deadline, got %v", err)
	}
	waitFor := func(state string, publish func() error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		type result struct {
			i   Instance
			err error
		}
		done := make(chan result, 1)
		go func() { i, err := c.Inspect(ctx); done <- result{i, err} }()
		select {
		case r := <-done:
			t.Fatalf("returned before %s: %q, %v", state, r.i.State, r.err)
		case <-time.After(200 * time.Millisecond):
		}
		if err := publish(); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil || r.i.State != state || (state == "starting" && r.i.InstanceID != "test-child") {
			t.Fatalf("wanted %s, got %q, %v", state, r.i.State, r.err)
		}
	}
	waitFor("starting", func() error { return ch.setState("starting", "") })
	// A status reader may still be decoding the previous record when
	// the child publishes its next state.
	reader, err := openRegular(c.recordPath(), true)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { _ = reader.Close() })
	if err := ch.setState("running", "127.0.0.1:12345"); err != nil {
		t.Fatal(err)
	}
	if i, err := c.Inspect(t.Context()); err != nil || i.State != "running" {
		t.Fatalf("expected running after replacement: %q, %v", i.State, err)
	}
	if err := ch.Finish(0); err != nil {
		t.Fatal(err)
	}
	// Final publication precedes OS lock release. Never report stopped
	// while the instance still owns the run directory.
	waitFor("stopped", ch.lock.Close)
}

func TestUnreadyChild(t *testing.T) {
	_, opts := fixture(t)
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	c, lock, err := LockInstallation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	lookup := func(k string) (string, bool) { return "synthetic-" + k, true }
	// The child in TestMain receives settings, owns the run lock and
	// answers probes, but never completes the readiness handshake.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Start(ctx, config.StartOptions{}, lookup, nil)
		done <- err
	}()
	var started bool
	for ctx.Err() == nil {
		if i, err := c.Inspect(ctx); err == nil && i.State == "starting" {
			started = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if err := <-done; !started || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("started=%v, error=%v", started, err)
	}
	if active, err := c.childActive(); err != nil || active {
		t.Fatal("unready child still active")
	}
	if _, err := c.Inspect(t.Context()); err == nil {
		t.Fatal("stale startup record treated as live")
	}

	cfg, err := c.StartConfig(config.StartOptions{}, lookup, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := c.newChild(t.Context(), cfg, "new-instance")
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Stopping(); err != nil {
		t.Error(err)
	}
	if i, err := c.Inspect(t.Context()); err != nil || i.State != "stopping" {
		t.Error("missing stopping status")
	}
	if err := errors.Join(ch.Finish(0), ch.lock.Close()); err != nil {
		t.Fatal(err)
	}
	if i, err := c.Inspect(t.Context()); err != nil || i.State != "stopped" {
		t.Error("missing stopped status")
	}
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() {
			for range 10 {
				if i, err := c.Inspect(t.Context()); err != nil || i.State != "stopped" {
					t.Errorf("concurrent status while stopped: %q, %v", i.State, err)
					return
				}
			}
		})
	}
	group.Wait()
}
