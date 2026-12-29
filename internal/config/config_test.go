package config

import (
	"errors"
	"flag"
	"strings"
	"testing"
)

func TestParseStart(t *testing.T) {
	const marker = "synthetic-invalid"
	env := mapLookup(map[string]string{EnvMaxArtifactMB: marker, EnvListen: "bad"})
	if _, err := ParseStart([]string{"--help"}, env); !errors.Is(err, flag.ErrHelp) {
		t.Fatal("help required valid settings")
	}
	if _, err := ParseStart(nil, env); err == nil || strings.Contains(err.Error(), marker) {
		t.Fatal("bad environment was accepted or disclosed")
	}
	if _, err := ParseStart([]string{"--max-artifact-mb=3", "--listen=127.0.0.1:0"}, env); err != nil {
		t.Fatal("explicit options did not override environment")
	}
	for _, args := range [][]string{
		{"--agent-token=" + marker}, {"--harness-token", marker}, {"--data-dir", marker},
		{"--listen", "--agent-token=" + marker}, {"--listen="}, {"--listen", "bad"},
		{"--max-artifact-mb=0"}, {"--max-artifact-mb=8796093022208"}, {"--max-artifact-mb=" + marker},
	} {
		if _, err := ParseStart(args, nil); err == nil || strings.Contains(err.Error(), marker) {
			t.Fatal("invalid start options were accepted or disclosed")
		}
	}
}

func mapLookup(env map[string]string) LookupEnvFunc {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

func TestParseInstallDataPath(t *testing.T) {
	for _, path := range []string{" /store", "store ", "store\t", "   "} {
		env := mapLookup(map[string]string{EnvDataDir: path})
		if _, err := ParseInstall(nil, env); err == nil {
			t.Errorf("accepted environment path %q", path)
		}
		if _, err := ParseInstall([]string{"--data-dir", path}, nil); err == nil {
			t.Errorf("accepted flag path %q", path)
		}
		const explicit = "store with spaces"
		cfg, err := ParseInstall([]string{"--data-dir", explicit}, env)
		if err != nil || cfg.DataDir != explicit {
			t.Errorf("explicit selection changed: %q, %v", cfg.DataDir, err)
		}
	}
}

func TestParseServeDefaultsAndEnv(t *testing.T) {
	env := map[string]string{
		EnvHarnessToken: "harness-secret",
		EnvAgentToken:   "agent-secret",
	}

	cfg, err := ParseServe(nil, mapLookup(env))
	if err != nil {
		t.Fatalf("ParseServe returned unexpected error: %v", err)
	}

	if cfg.Listen != "127.0.0.1:8080" {
		t.Errorf("Listen = %q, want 127.0.0.1:8080", cfg.Listen)
	}
	if cfg.DataDir != DefaultDataDir {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, DefaultDataDir)
	}
	if cfg.HarnessToken != "harness-secret" {
		t.Errorf("HarnessToken = %q, want %q", cfg.HarnessToken, "harness-secret")
	}
	if cfg.AgentToken != "agent-secret" {
		t.Errorf("AgentToken = %q, want %q", cfg.AgentToken, "agent-secret")
	}
	if cfg.MaxArtifactMB != DefaultMaxArtifactMB {
		t.Errorf("MaxArtifactMB = %d, want %d", cfg.MaxArtifactMB, DefaultMaxArtifactMB)
	}
	if cfg.MaxArtifactBytes() != int64(DefaultMaxArtifactMB)*1024*1024 {
		t.Errorf("MaxArtifactBytes = %d, want %d", cfg.MaxArtifactBytes(), int64(DefaultMaxArtifactMB)*1024*1024)
	}
}

func TestParseServeAllEnvVars(t *testing.T) {
	env := map[string]string{
		EnvListen:        "0.0.0.0:9090",
		EnvDataDir:       "/var/lib/scrolls",
		EnvHarnessToken:  "env-harness",
		EnvAgentToken:    "env-agent",
		EnvMaxArtifactMB: "128",
	}

	cfg, err := ParseServe(nil, mapLookup(env))
	if err != nil {
		t.Fatalf("ParseServe returned unexpected error: %v", err)
	}

	if cfg.Listen != "0.0.0.0:9090" {
		t.Errorf("Listen = %q, want %q", cfg.Listen, "0.0.0.0:9090")
	}
	if cfg.DataDir != "/var/lib/scrolls" {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, "/var/lib/scrolls")
	}
	if cfg.HarnessToken != "env-harness" {
		t.Errorf("HarnessToken = %q, want %q", cfg.HarnessToken, "env-harness")
	}
	if cfg.AgentToken != "env-agent" {
		t.Errorf("AgentToken = %q, want %q", cfg.AgentToken, "env-agent")
	}
	if cfg.MaxArtifactMB != 128 {
		t.Errorf("MaxArtifactMB = %d, want 128", cfg.MaxArtifactMB)
	}
}

func TestParseServeFlagsOverrideEnv(t *testing.T) {
	env := map[string]string{
		EnvListen:        "127.0.0.1:8081",
		EnvDataDir:       "./env-data",
		EnvHarnessToken:  "env-harness",
		EnvAgentToken:    "env-agent",
		EnvMaxArtifactMB: "25",
	}

	args := []string{
		"--listen", "127.0.0.1:9999",
		"--data-dir", "./cli-data",
		"--harness-token", "cli-harness",
		"--agent-token", "cli-agent",
		"--max-artifact-mb", "100",
	}

	cfg, err := ParseServe(args, mapLookup(env))
	if err != nil {
		t.Fatalf("ParseServe returned unexpected error: %v", err)
	}

	if cfg.Listen != "127.0.0.1:9999" {
		t.Errorf("Listen = %q, want %q", cfg.Listen, "127.0.0.1:9999")
	}
	if cfg.DataDir != "./cli-data" {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, "./cli-data")
	}
	if cfg.HarnessToken != "cli-harness" {
		t.Errorf("HarnessToken = %q, want %q", cfg.HarnessToken, "cli-harness")
	}
	if cfg.AgentToken != "cli-agent" {
		t.Errorf("AgentToken = %q, want %q", cfg.AgentToken, "cli-agent")
	}
	if cfg.MaxArtifactMB != 100 {
		t.Errorf("MaxArtifactMB = %d, want 100", cfg.MaxArtifactMB)
	}
}

func TestParseServeValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		args    []string
		wantSub string
	}{
		{
			name:    "missing both tokens",
			env:     map[string]string{},
			wantSub: EnvHarnessToken,
		},
		{
			name: "missing agent token",
			env: map[string]string{
				EnvHarnessToken: "h-token",
			},
			wantSub: EnvAgentToken,
		},
		{
			name: "missing harness token",
			env: map[string]string{
				EnvAgentToken: "a-token",
			},
			wantSub: EnvHarnessToken,
		},
		{
			name:    "whitespace harness token",
			env:     map[string]string{EnvHarnessToken: " \t", EnvAgentToken: "a-token"},
			wantSub: EnvHarnessToken,
		},
		{
			name:    "empty agent token overrides env",
			env:     map[string]string{EnvHarnessToken: "h-token", EnvAgentToken: "a-token"},
			args:    []string{"--agent-token="},
			wantSub: EnvAgentToken,
		},
		{
			name:    "equal tokens after trimming",
			env:     map[string]string{EnvHarnessToken: " same-token", EnvAgentToken: "same-token\t"},
			wantSub: "must not be equal",
		},
		{
			name: "equal tokens from env",
			env: map[string]string{
				EnvHarnessToken: "same-token",
				EnvAgentToken:   "same-token",
			},
			wantSub: "must not be equal",
		},
		{
			name: "equal tokens after cli override",
			env: map[string]string{
				EnvHarnessToken: "harness-token",
				EnvAgentToken:   "agent-token",
			},
			args:    []string{"--agent-token", "harness-token"},
			wantSub: "must not be equal",
		},
		{
			name: "invalid max artifact mb in env",
			env: map[string]string{
				EnvHarnessToken:  "h-token",
				EnvAgentToken:    "a-token",
				EnvMaxArtifactMB: "not-a-number",
			},
			wantSub: EnvMaxArtifactMB,
		},
		{
			name: "non-positive max artifact mb",
			env: map[string]string{
				EnvHarnessToken: "h-token",
				EnvAgentToken:   "a-token",
			},
			args:    []string{"--max-artifact-mb", "0"},
			wantSub: "greater than 0",
		},
		{
			name: "empty listen flag",
			env: map[string]string{
				EnvHarnessToken: "h-token",
				EnvAgentToken:   "a-token",
			},
			args:    []string{"--listen", "   "},
			wantSub: "listen address",
		},
		{
			name: "empty data-dir flag",
			env: map[string]string{
				EnvHarnessToken: "h-token",
				EnvAgentToken:   "a-token",
			},
			args:    []string{"--data-dir", ""},
			wantSub: EnvDataDir,
		},
		{
			name: "unexpected positional arg",
			env: map[string]string{
				EnvHarnessToken: "h-token",
				EnvAgentToken:   "a-token",
			},
			args:    []string{"extra"},
			wantSub: "unexpected positional arguments",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseServe(tc.args, mapLookup(tc.env))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestParseDataDirCommand(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		cfg, err := ParseDataDirCommand("reindex", nil, mapLookup(nil))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.DataDir != DefaultDataDir {
			t.Errorf("DataDir = %q, want %q", cfg.DataDir, DefaultDataDir)
		}
	})

	t.Run("env overridden by flag", func(t *testing.T) {
		env := map[string]string{EnvDataDir: "./from-env"}
		cfg, err := ParseDataDirCommand("validate", []string{"--data-dir", "./from-cli"}, mapLookup(env))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.DataDir != "./from-cli" {
			t.Errorf("DataDir = %q, want %q", cfg.DataDir, "./from-cli")
		}
	})

	t.Run("empty data-dir rejected", func(t *testing.T) {
		_, err := ParseDataDirCommand("validate", []string{"--data-dir", ""}, mapLookup(nil))
		if err == nil {
			t.Fatal("expected error for empty data-dir, got nil")
		}
	})
}
