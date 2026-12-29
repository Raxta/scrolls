package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/managed"
	"scrolls/internal/transport/mcp"
)

func TestManagedRoleRestart(t *testing.T) {
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := managed.DataIdentity(data)
	if err != nil {
		t.Fatal(err)
	}
	current := managed.Current{Root: t.TempDir(), Profile: managed.Profile{
		DataDir: data, DataIdentity: id, Listen: "127.0.0.1:0", MaxArtifactMB: 10,
	}}
	const h, a = "synthetic-harness", "synthetic-agent"
	env := mapEnv(map[string]string{config.EnvHarnessToken: h, config.EnvAgentToken: a, config.EnvDataDir: t.TempDir()})
	for range 2 {
		t.Chdir(t.TempDir())
		cfg, err := current.StartConfig(config.StartOptions{}, env, nil)
		if err != nil || cfg.DataDir != data {
			t.Fatal("managed configuration changed")
		}
		checkManagedRoles(t, cfg, id)
	}
}

func checkManagedRoles(t *testing.T, cfg config.Config, id string) {
	t.Helper()
	var log syncBuffer
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan int, 1)
	go func() {
		done <- serveConfigured(ctx, cfg, id, slog.New(slog.NewJSONHandler(&log, nil)), nil)
	}()
	defer func() {
		cancel()
		if code := <-done; code != 0 || strings.Contains(log.String(), "synthetic-") {
			t.Error("server failed or disclosed a token in logs")
		}
	}()
	var addr string
	for addr == "" {
		select {
		case <-ctx.Done():
			t.Fatal("startup timed out")
		case <-time.After(10 * time.Millisecond):
		}
		for _, line := range strings.Split(log.String(), "\n") {
			var event struct{ Msg, Listen string }
			if json.Unmarshal([]byte(line), &event) == nil && event.Msg == "starting scrolls server" {
				addr = event.Listen
			}
		}
	}
	checkRoleAccess(t, ctx, addr, cfg.HarnessToken, cfg.AgentToken)
}

func checkRoleAccess(t *testing.T, ctx context.Context, addr, harness, agent string) {
	t.Helper()
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{mcp.PathHarness, harness, 200},
		{mcp.PathAgent, agent, 200},
		{mcp.PathAgent, harness, 403},
		{mcp.PathHarness, agent, 403},
		{mcp.PathHarness, "", 401},
		{mcp.PathAgent, "", 401},
	} {
		const init = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`
		req, err := http.NewRequestWithContext(ctx, "POST", "http://"+addr+tc.path, strings.NewReader(init))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || strings.Contains(string(body), "synthetic-") || resp.StatusCode != tc.want ||
			(tc.want == 200 && !strings.Contains(string(body), "serverInfo")) {
			t.Fatalf("%s initialization failed, HTTP %d, expected %d", tc.path, resp.StatusCode, tc.want)
		}
	}
}
