// Only the acceptance builder overlays this file into cmd/scrolls.
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type localSource struct{}

func init() {
	updateSource.Transport = localSource{}
	if len(os.Args) < 2 {
		return
	}
	if os.Args[1] == "_managed" && version == "v1.2.4" && os.Getenv("TEST_FAIL_FIRST_START") == "1" {
		os.Exit(86)
	}
	// A test release must not touch the user's real installation.
	if os.Getenv("SCROLLS_ACCEPTANCE_SOURCE") == "" {
		switch os.Args[1] {
		case "_managed", "_trial", "validate", "reindex", "--version":
		default:
			os.Exit(2)
		}
	}
	if os.Args[1] == "update" && os.Getenv("SCROLLS_ACCEPTANCE_INTERRUPT") == "1" {
		os.Exit(runUpdate(context.Background(), os.Args[2:], slog.Default(), interrupt{}, updateSource))
	}
}

// Simulate loss of the updater after selection but before clients can write.
type interrupt struct{}

func (interrupt) Write(b []byte) (int, error) {
	n, err := os.Stdout.Write(b)
	if strings.Contains(string(b), "Selected the installation record") {
		os.Exit(85)
	}
	return n, err
}

func (localSource) RoundTrip(req *http.Request) (*http.Response, error) {
	dir := os.Getenv("SCROLLS_ACCEPTANCE_SOURCE")
	if !filepath.IsAbs(dir) {
		return nil, errors.New("expected the offline fixture directory")
	}
	body, err := os.ReadFile(filepath.Join(dir, filepath.Base(req.URL.Path)))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
}
