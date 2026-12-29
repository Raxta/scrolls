package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func testLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func mapEnv(m map[string]string) config.LookupEnvFunc {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestRunVersion(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	originalVersion, originalRevision := version, revision
	t.Cleanup(func() { version, revision = originalVersion, originalRevision })

	for _, tc := range []struct {
		name, tag, rev, want string
		code                 int
	}{
		{"development", "dev", "", "scrolls dev", 0},
		{"release", "v1.2.3", sha, "scrolls v1.2.3 (revision " + sha + ")", 0},
		{"candidate", "v1.2.3-rc.1", sha, "scrolls v1.2.3-rc.1 (revision " + sha + ")", 0},
		{"missing revision", "v1.2.3", "", "", 1},
		{"missing tag", "dev", sha, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, revision = tc.tag, tc.rev
			var logs bytes.Buffer
			if got := run(t.Context(), []string{"--version"}, nil, testLogger(&logs)); got != tc.code {
				t.Fatalf("exit code = %d, want %d, logs: %s", got, tc.code, logs.String())
			}
			if tc.code == 0 && versionLine() != tc.want {
				t.Errorf("version = %q, want %q", versionLine(), tc.want)
			}
		})
	}
}

func TestRunVersionUsage(t *testing.T) {
	logger := testLogger(new(bytes.Buffer))
	if got := run(t.Context(), []string{"--help"}, nil, logger); got != 0 {
		t.Errorf("--help returned %d, want 0", got)
	}
	if got := run(t.Context(), []string{"--version", "extra"}, nil, logger); got != 2 {
		t.Errorf("--version extra returned %d, want 2", got)
	}
}

func TestInstallUsage(t *testing.T) {
	const secret = "private-test-token"
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"--help"}, 0},
		{[]string{"-h"}, 0},
		{[]string{"--listen", "bad"}, 2},
		{[]string{"--data-dir", "--agent-token=" + secret}, 2},
		{[]string{"--harness-token", secret}, 2},
		{[]string{"unexpected"}, 2},
		{nil, 1}, // A development build is not a release.
	} {
		var logs bytes.Buffer
		env := mapEnv(map[string]string{config.EnvHarnessToken: secret})
		if code := run(t.Context(), append([]string{"install"}, tc.args...), env, testLogger(&logs)); code != tc.want || strings.Contains(logs.String(), secret) {
			t.Fatalf("install: code %d, expected %d, logs %q", code, tc.want, logs.String())
		}
	}
}

func TestRunValidationErrors(t *testing.T) {
	const marker = "synthetic-private-value"
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{
			name: "missing tokens",
			args: []string{"serve"},
			env:  map[string]string{},
		},
		{
			name: "equal tokens",
			args: []string{"serve"},
			env: map[string]string{
				config.EnvHarnessToken: marker,
				config.EnvAgentToken:   marker,
			},
		},
		{name: "missing subcommand", args: []string{"--agent-token=" + marker}},
		{name: "positional before tokens", args: []string{"serve", "extra", "--harness-token", marker}},
		{name: "malformed flag", args: []string{"serve", "---agent-token=" + marker}},
		{name: "missing directory value", args: []string{"validate", "--data-dir", "--agent-token=" + marker}},
		{name: "missing listen value", args: []string{"serve", "--listen", "-harness-token=" + marker},
			env: map[string]string{config.EnvHarnessToken: "h-test", config.EnvAgentToken: "a-test"}},
		{name: "invalid size flag", args: []string{"serve", "--max-artifact-mb", marker}},
		{name: "invalid size env", args: []string{"serve"}, env: map[string]string{config.EnvMaxArtifactMB: marker}},
		{name: "unexpected validate argument", args: []string{"validate", marker}},
		{name: "malformed reindex flag", args: []string{"reindex", "---harness-token=" + marker}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			if tc.env == nil {
				tc.env = map[string]string{}
			}
			tc.env[config.EnvDataDir] = t.TempDir()
			code := run(context.Background(), tc.args, mapEnv(tc.env), testLogger(&logBuf))
			if code == 0 {
				t.Fatalf("expected non-zero exit code, got 0")
			}
			if strings.Contains(logBuf.String(), marker) {
				t.Fatal("diagnostic included a private argument or environment value")
			}
			// Verify structured JSON logging output.
			var entry map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &entry); err != nil {
				t.Fatalf("expected valid JSON log line, got %q: %v", logBuf.String(), err)
			}
			if entry["level"] != "ERROR" {
				t.Errorf("log level = %v, want ERROR", entry["level"])
			}
		})
	}
}

func TestNetworkAccessWarning(t *testing.T) {
	for _, tc := range []struct {
		ip   string
		warn bool
	}{
		{"127.0.0.1", false}, {"127.0.0.2", false}, {"::1", false}, {"::ffff:127.0.0.1", false},
		{"0.0.0.0", true}, {"::", true}, {"192.0.2.1", true}, {"2001:db8::1", true},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			addr := &net.TCPAddr{IP: net.ParseIP(tc.ip), Port: 8080}
			var buf bytes.Buffer
			warnNetworkAccess(testLogger(&buf), addr)
			if !tc.warn {
				if buf.Len() != 0 {
					t.Errorf("unexpected warning for local listener: %s", buf.String())
				}
				return
			}
			var warning struct{ Level, Listen, Msg string }
			if err := json.Unmarshal(buf.Bytes(), &warning); err != nil {
				t.Fatal(err)
			}
			if warning.Level != "WARN" || warning.Listen != addr.String() ||
				!strings.Contains(warning.Msg, "without a token") || !strings.Contains(warning.Msg, "unencrypted") {
				t.Errorf("missing network access warning: %+v", warning)
			}
		})
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRunServeGracefulShutdown(t *testing.T) {
	var logBuf syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithCancel(context.Background())

	dataDir := t.TempDir()
	done := make(chan int, 1)
	go func() {
		code := run(ctx, []string{
			"serve",
			"--listen", "127.0.0.1:0",
			"--data-dir", dataDir,
		}, mapEnv(map[string]string{config.EnvHarnessToken: "h-secret", config.EnvAgentToken: "a-secret"}), logger)
		done <- code
	}()

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logBuf.String(), "starting scrolls server") {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timed out waiting for server startup; logs: %s", logBuf.String())
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("expected exit code 0 on graceful shutdown, got %d; logs: %s", code, logBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}

	logs := logBuf.String()
	if strings.Contains(logs, "h-secret") || strings.Contains(logs, "a-secret") {
		t.Fatal("tokens leaked into logs")
	}
	if !strings.Contains(logs, "server stopped cleanly") {
		t.Errorf("expected clean shutdown log message, got: %s", logs)
	}
}

func TestRunReindexAndValidate(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	repo, err := fsrepo.New(dataDir)
	if err != nil {
		t.Fatalf("fsrepo.New: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "demo",
		Prefix:    "DEMO",
		Title:     "Demo Project",
		Status:    domain.ProjectStatusActive,
		Body:      "Overview.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-001",
		Project:   "demo",
		Title:     "First Ticket",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityHigh,
		Body:      "Clean ticket body.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket: %v", err)
	}

	// 1. Reindex succeeds and creates _index/index.db with indexed entities.
	var reindexLogs, reindexOut bytes.Buffer
	code := runReindexWithOutput(ctx, []string{"--data-dir", dataDir}, mapEnv(nil), testLogger(&reindexLogs), &reindexOut)
	if code != 0 {
		t.Fatalf("reindex returned %d, want 0; logs: %s", code, reindexLogs.String())
	}
	if !strings.Contains(reindexOut.String(), "2 entities") {
		t.Errorf("unexpected reindex output: %q", reindexOut.String())
	}

	db, err := sqlite.Open(ctx, filepath.Join(dataDir, fsrepo.DirIndex, "index.db"))
	if err != nil {
		t.Fatalf("open reindexed db: %v", err)
	}
	if _, err := db.GetEntity(ctx, "demo:ticket:DEMO-001"); err != nil {
		_ = db.Close()
		t.Fatalf("expected DEMO-001 in reindexed db: %v", err)
	}
	_ = db.Close()

	// 2. Validate on clean data-dir returns 0.
	var valCleanLogs, valCleanOut bytes.Buffer
	code = runValidateWithOutput(ctx, []string{"--data-dir", dataDir}, mapEnv(nil), testLogger(&valCleanLogs), &valCleanOut)
	if code != 0 {
		t.Fatalf("validate clean returned %d, want 0; out: %s; logs: %s", code, valCleanOut.String(), valCleanLogs.String())
	}
	if !strings.Contains(valCleanOut.String(), "OK:") {
		t.Errorf("expected OK summary in validate output, got %q", valCleanOut.String())
	}

	// 3. Introduce invalid YAML, depends_on cycle, broken link, and missing artifact blob.
	if err := os.WriteFile(
		filepath.Join(dataDir, "projects", "demo", "tickets", "DEMO-099.md"),
		[]byte("---\ntype: ticket\nid: [broken\n---\n"),
		0o644,
	); err != nil {
		t.Fatalf("write invalid yaml: %v", err)
	}
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:          "DEMO-001",
		Project:     "demo",
		Title:       "First Ticket",
		Status:      domain.TicketStatusReady,
		Priority:    domain.TicketPriorityHigh,
		DependsOn:   []string{"DEMO-002"},
		RelatedADRs: []string{"ADR-999"},
		Body:        "Cyclic and broken.",
		CreatedAt:   baseTime,
		UpdatedAt:   baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-001: %v", err)
	}
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-002",
		Project:   "demo",
		Title:     "Second Ticket",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityMedium,
		DependsOn: []string{"DEMO-001"},
		Body:      "Back edge.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-002: %v", err)
	}

	manifestDir := filepath.Join(dataDir, artifacts.DirArtifacts, "demo", "DEMO-001")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatalf("mkdir manifest dir: %v", err)
	}
	missingArt, _ := json.Marshal(domain.ArtifactMeta{
		ArtifactID: "art_20261225T120000Z_deadbeef",
		TicketUID:  "demo:ticket:DEMO-001",
		ProjectID:  "demo",
		TicketID:   "DEMO-001",
		Filename:   "missing.png",
		RelSource:  "missing.png",
		Kind:       domain.ArtifactKindScreenshot,
		MimeType:   "image/png",
		SizeBytes:  10,
		SHA256:     "abc",
		BlobPath:   "_artifacts/demo/DEMO-001/blobs/art_20261225T120000Z_deadbeef_missing.png",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  baseTime,
	})
	if err := os.WriteFile(filepath.Join(manifestDir, artifacts.FileManifest), append(missingArt, '\n'), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	var valErrLogs, valErrOut bytes.Buffer
	code = runValidateWithOutput(ctx, []string{"--data-dir", dataDir}, mapEnv(nil), testLogger(&valErrLogs), &valErrOut)
	if code != 1 {
		t.Fatalf("validate dirty returned %d, want 1; out: %s", code, valErrOut.String())
	}
	reportText := valErrOut.String()
	for _, want := range []string{"FAILED:", "[entity]", "[artifact]", "[dependency_cycle]", "[broken_link]"} {
		if !strings.Contains(reportText, want) {
			t.Errorf("expected %q in validate report, got:\n%s", want, reportText)
		}
	}

	// 4. Non-existent data-dir returns exit code 1 for both commands.
	missingDir := filepath.Join(dataDir, "does-not-exist")
	for _, cmd := range []string{"reindex", "validate"} {
		var logBuf bytes.Buffer
		if got := run(ctx, []string{cmd, "--data-dir", missingDir}, mapEnv(nil), testLogger(&logBuf)); got != 1 {
			t.Errorf("%s on missing data-dir returned %d, want 1", cmd, got)
		}
	}
}
