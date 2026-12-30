package managed

import (
	"errors"
	"net"
	"path/filepath"
	"strings"

	"scrolls/internal/config"
)

// Current is safe to inspect for status. Loading it never opens the token file.
type Current struct {
	Root          string
	Installation  Installation
	Profile       Profile
	packageBinary string
}

// Load reads the selected installation without creating or repairing anything.
func Load() (Current, error) {
	return Distribution{}.Load()
}

func (d Distribution) Load() (Current, error) {
	root, err := d.rootDir()
	if err != nil {
		return Current{}, err
	}
	return d.load(root, false)
}

func loadInstallation(root string, removing bool) (Current, error) {
	for _, sub := range []string{"", "state", "config", "bin", "versions"} {
		if err := ensurePrivateDir(filepath.Join(root, sub), false); err != nil {
			return Current{}, err
		}
	}
	var plan installPlan
	record := installedRecord
	if removing {
		record = removingRecord
	}
	if err := readRecord(filepath.Join(root, record), &plan.Installation); err != nil {
		return Current{}, err
	}
	i := plan.Installation
	if !tagPattern.MatchString(i.Tag) || !revisionPattern.MatchString(i.Revision) {
		return Current{}, errors.New("invalid installed build")
	}
	for _, sub := range []string{"", "docs"} {
		if err := ensurePrivateDir(filepath.Join(root, "versions", i.Tag, sub), false); err != nil {
			return Current{}, err
		}
	}
	if err := readRecord(filepath.Join(root, "config", "profile.json"), &plan.Profile); err != nil {
		return Current{}, errors.New("cannot read the installed profile")
	}
	p := plan.Profile
	if !validProfile(p) {
		return Current{}, errors.New("invalid installed profile")
	}
	if err := verifyInventory(root, plan, Options{Tag: i.Tag}, removing); err != nil {
		return Current{}, err
	}
	return Current{Root: root, Installation: i, Profile: p}, nil
}

func validProfile(p Profile) bool {
	_, err := net.ResolveTCPAddr("tcp", p.Listen)
	return err == nil && strings.TrimSpace(p.Listen) != "" && p.Schema == 1 && p.ProfileID != "" &&
		config.ValidArtifactMB(p.MaxArtifactMB) && filepath.IsAbs(p.DataDir)
}

// StartConfig resolves credentials only after the caller checks the running
// instance under the installation lock. Overrides last for one launch.
func (c Current) StartConfig(opts config.StartOptions, lookup config.LookupEnvFunc, prompt func(string) (string, error)) (config.Config, error) {
	cfg := config.Config{DataDir: c.Profile.DataDir, Listen: c.Profile.Listen, MaxArtifactMB: c.Profile.MaxArtifactMB}
	if opts.Listen != "" {
		cfg.Listen = opts.Listen
	}
	if opts.MaxArtifactMB != 0 {
		cfg.MaxArtifactMB = opts.MaxArtifactMB
	}
	if err := validSelection(c.Root, c.Profile, Options{}); err != nil {
		return config.Config{}, err
	}
	pair, err := c.tokens(opts.SetTokens, lookup, prompt)
	if err != nil {
		return config.Config{}, err
	}
	cfg.HarnessToken, cfg.AgentToken = pair.Harness, pair.Agent
	if err := cfg.ValidateServe(); err != nil {
		return config.Config{}, err
	}
	return cfg, nil
}
