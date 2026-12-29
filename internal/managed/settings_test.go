package managed

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
)

func settingsFixture(t *testing.T) Current {
	t.Helper()
	_, opts := fixture(t)
	if _, err := Install(t.Context(), opts); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func tokenEnv(values map[string]string) config.LookupEnvFunc {
	return func(k string) (string, bool) {
		v, ok := values[k]
		return v, ok
	}
}

func TestManagedSettings(t *testing.T) {
	c := settingsFixture(t)
	if !filepath.IsAbs(c.Profile.DataDir) || c.Profile.Listen != config.DefaultListen || c.Profile.MaxArtifactMB != config.DefaultMaxArtifactMB {
		t.Fatal("unexpected installation defaults")
	}
	path := filepath.Join(c.Root, "config", "tokens.json")
	env := tokenEnv(map[string]string{
		config.EnvDataDir: t.TempDir(), config.EnvListen: "127.0.0.1:18080", config.EnvMaxArtifactMB: "10",
		config.EnvHarnessToken: "test-env-h", config.EnvAgentToken: "test-env-a",
	})
	opts, err := config.ParseStart(nil, env)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := c.StartConfig(opts, env, nil)
	if err != nil || cfg.DataDir != c.Profile.DataDir || cfg.Listen != "127.0.0.1:18080" || cfg.MaxArtifactMB != 10 || cfg.HarnessToken != "test-env-h" {
		t.Fatal("environment overrides failed")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("saved environment tokens")
	}
	prompt := func(role string) (string, error) { return "synthetic-" + role, nil }
	override, err := config.ParseStart([]string{"--set-tokens", "--listen=127.0.0.1:19090", "--max-artifact-mb=20"}, env)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = c.StartConfig(override, env, prompt)
	if err != nil || cfg.Listen != "127.0.0.1:19090" || cfg.MaxArtifactMB != 20 || cfg.HarnessToken != "synthetic-Harness" {
		t.Fatal("explicit overrides failed")
	}
	info, err := os.Lstat(path)
	if err != nil || checkAccess(path, info, true) != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatal("token file not private")
	}
	t.Chdir(t.TempDir())
	again, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = again.StartConfig(config.StartOptions{}, nil, nil)
	if err != nil || cfg.Listen != config.DefaultListen || cfg.MaxArtifactMB != config.DefaultMaxArtifactMB || cfg.DataDir != c.Profile.DataDir ||
		cfg.HarnessToken != "synthetic-Harness" || cfg.AgentToken != "synthetic-Agent" {
		t.Fatal("saved configuration not restored")
	}
	for _, report := range []any{again, cfg, override} {
		data, err := json.Marshal(report)
		if err != nil || strings.Contains(string(data), "synthetic-") || strings.Contains(fmt.Sprintf("%+v %#v", report, report), "synthetic-") {
			t.Fatal("secret in public record")
		}
	}
	cfg, err = again.StartConfig(opts, env, nil)
	if err != nil || cfg.AgentToken != "test-env-a" {
		t.Fatal("environment did not override saved tokens")
	}
	for _, values := range []map[string]string{
		{config.EnvHarnessToken: "synthetic-only"},
		{config.EnvHarnessToken: "", config.EnvAgentToken: "synthetic-a"},
		{config.EnvHarnessToken: "synthetic-same", config.EnvAgentToken: " synthetic-same "},
	} {
		if _, err := again.StartConfig(opts, tokenEnv(values), prompt); err == nil || strings.Contains(err.Error(), "synthetic-") {
			t.Fatal("invalid environment pair was accepted or disclosed")
		}
	}
	lock, err := datalock.Acquire(c.Profile.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.StartConfig(override, env, prompt); !errors.Is(err, datalock.ErrBusy) {
		t.Fatal("allowed rotation while running")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for _, input := range []func(string) (string, error){
		func(string) (string, error) { return "synthetic-same", nil },
		func(string) (string, error) { return "", errors.New("synthetic-interrupted") },
		func(role string) (string, error) { return "synthetic-\x1b" + role, nil },
	} {
		if _, err := again.StartConfig(override, env, input); err == nil || strings.Contains(err.Error(), "synthetic-") {
			t.Fatal("failed prompt accepted or disclosed input")
		}
		if cfg, err := again.StartConfig(config.StartOptions{}, nil, nil); err != nil ||
			cfg.AgentToken != "synthetic-Agent" || cfg.HarnessToken != "synthetic-Harness" {
			t.Fatal("failed replacement changed stored tokens")
		}
	}
	rotate := func(role string) (string, error) { return "second-" + role, nil }
	if _, err := again.StartConfig(override, env, rotate); err != nil {
		t.Fatal(err)
	}
	if cfg, err := again.StartConfig(config.StartOptions{}, nil, nil); err != nil || cfg.AgentToken != "second-Agent" || cfg.HarnessToken != "second-Harness" {
		t.Fatal("replacement not saved")
	}
}

func TestRejectInvalidHeaderTokens(t *testing.T) {
	for _, invalid := range []string{"bad\x1bvalue", "bad\x7fvalue", "bad\n", "\x0bbad", "bad\x00", "bad\xff"} {
		if _, err := checkedPair(invalid, "test-agent"); err == nil {
			t.Error("invalid Harness token accepted")
		}
		if _, err := checkedPair("test-harness", invalid); err == nil {
			t.Error("invalid Agent token accepted")
		}
	}
}

func TestRejectDamagedSettings(t *testing.T) {
	c := settingsFixture(t)
	dir := filepath.Join(c.Root, "config")
	path := filepath.Join(dir, "tokens.json")
	if _, err := c.StartConfig(config.StartOptions{}, nil, nil); err == nil {
		t.Fatal("accepted missing credentials")
	}
	for _, body := range []string{
		"synthetic-invalid", `{"schema":2}`, `{"schema":1,"agent_token":"synthetic-a"}`,
		`{"schema":1,"agent_token":"synthetic-a","harness_token":"synthetic-a"}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.StartConfig(config.StartOptions{}, nil, nil); err == nil || strings.Contains(err.Error(), "synthetic-") {
			t.Fatal("corrupt tokens accepted or disclosed")
		}
	}
	if _, err := Load(); err != nil {
		t.Fatal("status settings depended on token file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A file from outside config inherits the temporary directory ACL on Windows.
	other := filepath.Join(filepath.Dir(c.Root), "external.json")
	if err := os.WriteFile(other, []byte(`{"schema":1,"agent_token":"test-a","harness_token":"test-h"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(other, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartConfig(config.StartOptions{}, nil, nil); err == nil {
		t.Fatal("accepted non-private token file")
	}
	if err := os.Rename(c.Profile.DataDir, c.Profile.DataDir+".old"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("loaded missing data directory")
	}
	if _, err := os.Lstat(c.Profile.DataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing data directory")
	}
	if err := makePrivateDir(c.Profile.DataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("accepted replacement data directory")
	}
	if err := os.Remove(c.Profile.DataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(c.Profile.DataDir+".old", c.Profile.DataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("accepted invalid profile")
	}
}
