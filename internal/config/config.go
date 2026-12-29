package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	DefaultListen        = "127.0.0.1:8080"
	DefaultDataDir       = "./scrolls-data"
	DefaultMaxArtifactMB = 50

	EnvListen        = "SCROLLS_LISTEN"
	EnvDataDir       = "SCROLLS_DATA_DIR"
	EnvHarnessToken  = "SCROLLS_HARNESS_TOKEN"
	EnvAgentToken    = "SCROLLS_AGENT_TOKEN"
	EnvMaxArtifactMB = "SCROLLS_MAX_ARTIFACT_MB"
)

// LookupEnvFunc matches os.LookupEnv for dependency injection in tests.
type LookupEnvFunc func(key string) (string, bool)

// ParseInstall leaves omitted options empty so a repeat can use the saved profile.
func ParseInstall(args []string, lookupEnv LookupEnvFunc) (Config, error) {
	var cfg Config
	if lookupEnv != nil {
		cfg.DataDir, _ = lookupEnv(EnvDataDir)
		cfg.Listen, _ = lookupEnv(EnvListen)
	}
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Data directory")
	fs.StringVar(&cfg.Listen, "listen", cfg.Listen, "Listen address")
	if err := parseFlags(fs, args); err != nil {
		return Config{}, err
	}
	cfg.Listen = strings.TrimSpace(cfg.Listen)
	// Portable commands trim their input. Do not silently select a different store.
	if cfg.DataDir != strings.TrimSpace(cfg.DataDir) {
		return Config{}, errors.New("data directory must not start or end with whitespace")
	}
	if missingFlagValue(fs) || isTokenAssignment(cfg.Listen) || isTokenAssignment(cfg.DataDir) {
		return Config{}, errors.New("missing install option value")
	}
	return cfg, nil
}

func missingFlagValue(fs *flag.FlagSet) bool {
	var missing bool
	fs.Visit(func(f *flag.Flag) {
		if strings.TrimSpace(f.Value.String()) == "" {
			missing = true
		}
	})
	return missing
}

// Config holds runtime configuration for Scrolls CLI commands.
type Config struct {
	Listen        string
	DataDir       string
	HarnessToken  string `json:"-"`
	AgentToken    string `json:"-"`
	MaxArtifactMB int
}

// Diagnostics may format the runtime configuration directly. Keep the
// token fields out of both text formatting and JSON.
func (c Config) String() string {
	return fmt.Sprintf("listen=%q data_dir=%q max_artifact_mb=%d", c.Listen, c.DataDir, c.MaxArtifactMB)
}

func (c Config) GoString() string { return c.String() }

// MaxArtifactBytes returns the maximum allowed artifact size in bytes.
func (c Config) MaxArtifactBytes() int64 {
	return int64(c.MaxArtifactMB) * 1024 * 1024
}

// ParseServe parses environment variables and CLI flags for `scrolls serve` and validates them.
// CLI flags take precedence over SCROLLS_* environment variables.
func ParseServe(args []string, lookupEnv LookupEnvFunc) (Config, error) {
	cfg := Config{
		Listen:        DefaultListen,
		DataDir:       DefaultDataDir,
		MaxArtifactMB: DefaultMaxArtifactMB,
	}

	if lookupEnv != nil {
		if v, ok := lookupEnv(EnvListen); ok && strings.TrimSpace(v) != "" {
			cfg.Listen = strings.TrimSpace(v)
		}
		if v, ok := lookupEnv(EnvDataDir); ok && strings.TrimSpace(v) != "" {
			cfg.DataDir = strings.TrimSpace(v)
		}
		if v, ok := lookupEnv(EnvHarnessToken); ok {
			cfg.HarnessToken = strings.TrimSpace(v)
		}
		if v, ok := lookupEnv(EnvAgentToken); ok {
			cfg.AgentToken = strings.TrimSpace(v)
		}
		if v, ok := lookupEnv(EnvMaxArtifactMB); ok && strings.TrimSpace(v) != "" {
			parsed, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return Config{}, fmt.Errorf("invalid %s: must be a positive integer", EnvMaxArtifactMB)
			}
			cfg.MaxArtifactMB = parsed
		}
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&cfg.Listen, "listen", cfg.Listen, "HTTP listen address (env: SCROLLS_LISTEN)")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Path to data directory (env: SCROLLS_DATA_DIR)")
	fs.StringVar(&cfg.HarnessToken, "harness-token", cfg.HarnessToken, "Bearer token for harness role (env: SCROLLS_HARNESS_TOKEN)")
	fs.StringVar(&cfg.AgentToken, "agent-token", cfg.AgentToken, "Bearer token for agent role (env: SCROLLS_AGENT_TOKEN)")
	fs.IntVar(&cfg.MaxArtifactMB, "max-artifact-mb", cfg.MaxArtifactMB, "Max artifact size in MB (env: SCROLLS_MAX_ARTIFACT_MB)")

	if err := parseFlags(fs, args); err != nil {
		return Config{}, err
	}

	cfg.Listen = strings.TrimSpace(cfg.Listen)
	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	cfg.HarnessToken = strings.TrimSpace(cfg.HarnessToken)
	cfg.AgentToken = strings.TrimSpace(cfg.AgentToken)

	if err := cfg.ValidateServe(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ParseDataDirCommand parses environment variables and CLI flags for data-dir commands (`reindex`, `validate`).
func ParseDataDirCommand(cmdName string, args []string, lookupEnv LookupEnvFunc) (Config, error) {
	cfg := Config{
		DataDir: DefaultDataDir,
	}

	if lookupEnv != nil {
		if v, ok := lookupEnv(EnvDataDir); ok && strings.TrimSpace(v) != "" {
			cfg.DataDir = strings.TrimSpace(v)
		}
	}

	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Path to data directory (env: SCROLLS_DATA_DIR)")

	if err := parseFlags(fs, args); err != nil {
		return Config{}, err
	}

	cfg.DataDir = strings.TrimSpace(cfg.DataDir)
	if err := cfg.ValidateDataDir(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// The flag package can include token values in errors, usage and unparsed arguments.
func parseFlags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errors.New("invalid flag or value (see scrolls --help)")
	}
	if fs.NArg() > 0 {
		return errors.New("unexpected positional arguments (see scrolls --help)")
	}
	return nil
}

// A missing string argument can make flag consume the next --token=value
// as a directory or address. Reject it before logging or accessing the path.
func isTokenAssignment(value string) bool {
	name, _, ok := strings.Cut(strings.TrimSpace(value), "=")
	if !ok || !strings.HasPrefix(name, "-") {
		return false
	}
	name = strings.TrimLeft(name, "-")
	return name == "agent-token" || name == "harness-token"
}

// ValidateServe checks all invariants required to run `scrolls serve`.
func (c Config) ValidateServe() error {
	var errs []error

	if isTokenAssignment(c.Listen) {
		errs = append(errs, errors.New("missing address before token flag (--listen)"))
	} else if strings.TrimSpace(c.Listen) == "" {
		errs = append(errs, errors.New("listen address must not be empty (--listen or SCROLLS_LISTEN)"))
	}
	if err := c.ValidateDataDir(); err != nil {
		errs = append(errs, err)
	}
	if strings.TrimSpace(c.HarnessToken) == "" {
		errs = append(errs, fmt.Errorf("%s (--harness-token) is required", EnvHarnessToken))
	}
	if strings.TrimSpace(c.AgentToken) == "" {
		errs = append(errs, fmt.Errorf("%s (--agent-token) is required", EnvAgentToken))
	}
	if strings.TrimSpace(c.HarnessToken) != "" && strings.TrimSpace(c.AgentToken) != "" &&
		strings.TrimSpace(c.HarnessToken) == strings.TrimSpace(c.AgentToken) {
		errs = append(errs, fmt.Errorf("%s and %s must not be equal", EnvHarnessToken, EnvAgentToken))
	}
	if c.MaxArtifactMB <= 0 {
		errs = append(errs, fmt.Errorf("%s (--max-artifact-mb) must be greater than 0", EnvMaxArtifactMB))
	}

	return errors.Join(errs...)
}

// ValidateDataDir checks that DataDir is configured.
func (c Config) ValidateDataDir() error {
	if isTokenAssignment(c.DataDir) {
		return errors.New("missing directory before token flag (--data-dir)")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("%s (--data-dir) must not be empty", EnvDataDir)
	}
	return nil
}
