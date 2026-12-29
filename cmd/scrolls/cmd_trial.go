package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"scrolls/internal/config"
	"scrolls/internal/managed"
	"scrolls/internal/transport/mcp"
)

// Exercise the actual release against the restored copy. Dispatch directly
// through its HTTP router so even local clients cannot read the copy.
func runTrial(ctx context.Context, logger *slog.Logger) int {
	dir, err := os.Getwd()
	if err != nil || !strings.HasPrefix(filepath.Base(dir), ".restore-") {
		return 1
	}
	id, err := managed.DataIdentity(dir)
	if err != nil {
		return 1
	}
	cfg := config.Config{Listen: "127.0.0.1:0", DataDir: dir, HarnessToken: rand.Text(), AgentToken: rand.Text(), MaxArtifactMB: config.DefaultMaxArtifactMB}
	if serve(ctx, cfg, id, logger, nil, true) != 0 {
		return 1
	}
	fmt.Println("ready")
	return 0
}

func checkTrial(ctx context.Context, mux http.Handler, cfg config.Config) int {
	get := func(path string) []byte {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
		if w.Code != 200 {
			return nil
		}
		return w.Body.Bytes()
	}
	if !bytes.Contains(get("/api/v1/health"), []byte(`"status":"ok"`)) {
		return 1
	}
	script := regexp.MustCompile(`src="(/assets/[a-zA-Z0-9._-]+\.js)"`).FindSubmatch(get("/"))
	if len(script) != 2 || len(get(string(script[1]))) == 0 {
		return 1
	}
	const init = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"scrolls-trial","version":"1"}}}`
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{mcp.PathHarness, cfg.HarnessToken, 200}, {mcp.PathAgent, cfg.AgentToken, 200},
		{mcp.PathHarness, cfg.AgentToken, 403}, {mcp.PathAgent, cfg.HarnessToken, 403},
	} {
		req := httptest.NewRequestWithContext(ctx, "POST", tc.path, strings.NewReader(init))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.want || tc.want == 200 && !bytes.Contains(w.Body.Bytes(), []byte(`"serverInfo"`)) {
			return 1
		}
	}
	return 0
}
