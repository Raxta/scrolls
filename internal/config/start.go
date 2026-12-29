package config

import (
	"errors"
	"flag"
	"math"
	"net"
	"strconv"
	"strings"
)

// StartOptions contains only public overrides. The installation selects
// the data directory, even if SCROLLS_DATA_DIR changes between invocations.
type StartOptions struct {
	Listen        string
	MaxArtifactMB int
	SetTokens     bool
}

func ParseStart(args []string, lookup LookupEnvFunc) (StartOptions, error) {
	var opts StartOptions
	var size string
	if lookup != nil {
		opts.Listen, _ = lookup(EnvListen)
		size, _ = lookup(EnvMaxArtifactMB)
	}
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.StringVar(&opts.Listen, "listen", opts.Listen, "HTTP listen address")
	fs.StringVar(&size, "max-artifact-mb", size, "Maximum artifact size in MiB")
	fs.BoolVar(&opts.SetTokens, "set-tokens", false, "Replace both tokens by hidden input")
	if err := parseFlags(fs, args); err != nil {
		return StartOptions{}, err
	}
	if missingFlagValue(fs) || isTokenAssignment(opts.Listen) {
		return StartOptions{}, errors.New("missing start option value")
	}
	opts.Listen = strings.TrimSpace(opts.Listen)
	if size = strings.TrimSpace(size); size != "" {
		n, err := strconv.Atoi(size)
		if err != nil || !ValidArtifactMB(n) {
			return StartOptions{}, errors.New("invalid maximum artifact size")
		}
		opts.MaxArtifactMB = n
	}
	if opts.Listen != "" {
		if _, err := net.ResolveTCPAddr("tcp", opts.Listen); err != nil {
			return StartOptions{}, errors.New("invalid listen address")
		}
	}
	return opts, nil
}

func ValidArtifactMB(n int) bool {
	return n > 0 && int64(n) <= math.MaxInt64/(1024*1024)
}
