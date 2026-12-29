package e2e

import (
	"bytes"
	"net/http"
	"net/http/httputil"
	"testing"
)

func TestLocalAccessDiagnostics(t *testing.T) {
	s := startStand(t, t.TempDir())
	const unknown = "unrecognized-synthetic-value"
	for _, tc := range []struct {
		method, path, token string
		status              int
	}{
		{"POST", "/mcp/harness", e2eAgentToken, 403},
		{"POST", "/mcp/agent", e2eHarnessToken, 403},
		{"POST", "/mcp/agent", unknown, 401},
		{"POST", "/admin/reindex", unknown, 401},
		{"POST", "/admin/reindex", e2eAgentToken, 403},
		{"POST", "/admin/reindex", e2eHarnessToken, 200},
		{"GET", "/api/v1/health", "", 200},
		{"GET", "/api/v1/audit", "", 200},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, s.server.URL+tc.path, nil)
		check(t, err)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := s.server.Client().Do(req)
		check(t, err)
		raw, err := httputil.DumpResponse(resp, true)
		resp.Body.Close()
		check(t, err)
		if resp.StatusCode != tc.status {
			t.Errorf("%s %s: got HTTP %d, want %d", tc.method, tc.path, resp.StatusCode, tc.status)
		}
		for _, value := range []string{unknown, e2eHarnessToken, e2eAgentToken} {
			if bytes.Contains(raw, []byte(value)) {
				t.Errorf("%s %s: response disclosed a token", tc.method, tc.path)
			}
		}
	}
}
