package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestChromeProfile(t *testing.T) {
	for _, system := range []string{"darwin", "linux", "windows"} {
		profile := t.TempDir()
		args := chromeArgs(system, profile, "http://127.0.0.1:1234/check")
		if !slices.Contains(args, "--user-data-dir="+profile) || !slices.Contains(args, "--headless") ||
			slices.Contains(args, "--use-mock-keychain") != (system == "darwin") || slices.Contains(args, "--no-sandbox") {
			t.Errorf("unexpected Chrome flags for %s", system)
		}
	}
}

func TestChromeFailure(t *testing.T) {
	// Reuse this test executable to return real process errors without
	// requiring a browser or sending signals to an unrelated process.
	switch os.Getenv("SCROLLS_TEST_BROWSER_CHILD") {
	case "timeout":
		time.Sleep(10 * time.Second)
	case "signal":
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			_ = self.Kill()
		}
		os.Exit(1)
	case "exit":
		os.Exit(9)
	}
	cases := map[string]string{
		"timeout": "Chrome timed out",
		"exit":    "Chrome exited with a nonzero status",
		"missing": "Chrome could not run",
	}
	if runtime.GOOS != "windows" {
		cases["signal"] = "Chrome terminated by a signal"
	}
	for mode, expected := range cases {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			if mode == "timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "missing" {
				exe += ".nonexistent"
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestChromeFailure$")
			cmd.Env = append(os.Environ(), "SCROLLS_TEST_BROWSER_CHILD="+mode)
			err = cmd.Run()
			if err == nil || chromeFailure(ctx, err) != expected {
				t.Fatalf("expected %q for %v", expected, err)
			}
		})
	}
}
