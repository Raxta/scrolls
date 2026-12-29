package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/lockmgr"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

const (
	testHarnessToken = "harness-secret-token"
	testAgentToken   = "agent-secret-token"
)

type testEnv struct {
	t         *testing.T
	dataDir   string
	workspace string
	repo      *fsrepo.Repository
	vault     *artifacts.Vault
	db        *sqlite.DB
	indexer   *sqlite.Indexer
	events    *audit.EventBus
	svc       *app.AppService
	router    *Router
	server    *httptest.Server
}

type noopGitChecker struct{}

func (noopGitChecker) IsTracked(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

func setupTestEnv(t *testing.T, heartbeat time.Duration) *testEnv {
	t.Helper()

	ctx := context.Background()
	dataDir := t.TempDir()
	workspace := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	repo, err := fsrepo.New(dataDir)
	if err != nil {
		t.Fatalf("fsrepo.New: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	vault, err := artifacts.NewVault(dataDir, 10*1024*1024, artifacts.WithGitChecker(noopGitChecker{}))
	if err != nil {
		t.Fatalf("artifacts.NewVault: %v", err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(dataDir, fsrepo.DirIndex, "index.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	indexer, err := sqlite.NewIndexer(db, dataDir, sqlite.WithLogger(logger))
	if err != nil {
		t.Fatalf("sqlite.NewIndexer: %v", err)
	}

	auditLog, err := audit.NewLogger(ctx, dataDir, db)
	if err != nil {
		t.Fatalf("audit.NewLogger: %v", err)
	}

	events := audit.NewEventBus(64)
	t.Cleanup(events.Close)

	svc, err := app.NewService(app.Config{
		Repo:     repo,
		Vault:    vault,
		DB:       db,
		Indexer:  indexer,
		Locks:    lockmgr.New(),
		AuditLog: auditLog,
		Events:   events,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("app.NewService: %v", err)
	}

	staticFS := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><html><body>Scrolls SPA</body></html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('scrolls');")},
	}

	router, err := NewRouter(Config{
		Service:              svc,
		HarnessToken:         testHarnessToken,
		AgentToken:           testAgentToken,
		StaticFS:             staticFS,
		Logger:               logger,
		SSEHeartbeatInterval: heartbeat,
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	return &testEnv{
		t:         t,
		dataDir:   dataDir,
		workspace: workspace,
		repo:      repo,
		vault:     vault,
		db:        db,
		indexer:   indexer,
		events:    events,
		svc:       svc,
		router:    router,
		server:    server,
	}
}

func (e *testEnv) seedSampleData() (ticketRev string, collected []domain.ArtifactMeta) {
	e.t.Helper()
	ctx := context.Background()
	harness := app.Caller{Role: domain.RoleHarness, Actor: "orchestrator", RunID: "run-seed-1"}
	agent := app.Caller{Role: domain.RoleAgent, Actor: "agent-coder-1", RunID: "run-seed-2"}

	if _, err := e.svc.CreateProject(ctx, app.CreateProjectRequest{
		Caller:        harness,
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls Tracker",
		WorkspaceRoot: e.workspace,
		Body:          "Agent-first knowledge and issue tracker.",
	}); err != nil {
		e.t.Fatalf("CreateProject: %v", err)
	}

	adr, err := e.svc.CreateADR(ctx, app.CreateADRRequest{
		Caller:    harness,
		ProjectID: "scrolls",
		Title:     "Use SQLite FTS5",
		Body:      "We use modernc.org/sqlite with FTS5 for search.",
	})
	if err != nil {
		e.t.Fatalf("CreateADR: %v", err)
	}

	assignee := "agent-coder-1"
	ticket, err := e.svc.CreateTicket(ctx, app.CreateTicketRequest{
		Caller:           harness,
		ProjectID:        "scrolls",
		Title:            "Implement REST API and SSE",
		Status:           domain.TicketStatusInProgress,
		Priority:         domain.TicketPriorityHigh,
		Assignee:         &assignee,
		RequiresEvidence: true,
		Labels:           []string{"backend", "http"},
		RelatedADRs:      []string{adr.ID},
		Body:             "Expose Read-Only REST API, artifacts, and SSE stream.",
	})
	if err != nil {
		e.t.Fatalf("CreateTicket: %v", err)
	}

	if _, err := e.svc.CreateDoc(ctx, app.CreateDocRequest{
		Caller:      harness,
		ProjectID:   "scrolls",
		DocID:       "docs/api/v1/contract",
		Title:       "HTTP API Contract",
		Status:      domain.DocStatusActive,
		Tags:        []string{"api", "http"},
		RelatedADRs: []string{adr.ID},
		Body:        "Detailed HTTP API specification with nested doc slug.",
	}); err != nil {
		e.t.Fatalf("CreateDoc: %v", err)
	}

	// Create evidence files in workspace_root covering safe inline and dangerous attachment types.
	pngHeader := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D}
	writeWorkspaceFile(e.t, e.workspace, "shot.png", pngHeader)
	writeWorkspaceFile(e.t, e.workspace, "verify.py", []byte("print('ok')\n"))
	writeWorkspaceFile(e.t, e.workspace, "evil.html", []byte("<html><script>alert(1)</script></html>"))
	writeWorkspaceFile(e.t, e.workspace, "vector.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	writeWorkspaceFile(e.t, e.workspace, "bundle.zip", []byte("PK\x03\x04fakezip"))

	res, err := e.svc.CollectTicketArtifacts(ctx, app.CollectTicketArtifactsRequest{
		Caller:           agent,
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: ticket.Revision,
		Mode:             artifacts.ModeCopy,
		Items: []artifacts.CollectItem{
			{Path: "shot.png", Caption: "UI screenshot"},
			{Path: "verify.py", Caption: "Verification script"},
			{Path: "evil.html", Caption: "HTML report"},
			{Path: "vector.svg", Caption: "SVG diagram"},
			{Path: "bundle.zip", Caption: "Logs archive"},
		},
	})
	if err != nil {
		e.t.Fatalf("CollectTicketArtifacts: %v", err)
	}

	return res.Ticket.Revision, res.Artifacts
}

func writeWorkspaceFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestEntitiesSearchAuditAndHealthEndpoints(t *testing.T) {
	env := setupTestEnv(t, 0)
	env.seedSampleData()

	// 1. GET /api/v1/projects
	resp := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/projects", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var projPayload struct {
		Projects []sqlite.ProjectStats `json:"projects"`
	}
	decodeJSON(t, resp, &projPayload)
	if len(projPayload.Projects) != 1 {
		t.Fatalf("got %d projects, want 1", len(projPayload.Projects))
	}
	p := projPayload.Projects[0]
	if p.ProjectID != "scrolls" || p.TotalTickets != 1 || p.TicketCounts["in_progress"] != 1 || p.ADRCount != 1 || p.DocCount != 1 || p.ArtifactCount != 5 {
		t.Fatalf("unexpected project stats: %+v", p)
	}

	// 2. GET /api/v1/projects/{id}/entities with filters
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/projects/scrolls/entities?type=ticket&status=in_progress&priority=high&assignee=agent-coder-1&tag=backend", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var entListPayload struct {
		Entities []sqlite.EntitySummary `json:"entities"`
	}
	decodeJSON(t, resp, &entListPayload)
	if len(entListPayload.Entities) != 1 || entListPayload.Entities[0].LocalID != "SCROLLS-001" {
		t.Fatalf("unexpected filtered entities: %+v", entListPayload.Entities)
	}

	// Invalid query parameter -> 400
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/projects/scrolls/entities?limit=-5", "", nil)
	assertStatus(t, resp, http.StatusBadRequest)
	_ = resp.Body.Close()

	// 3. GET /api/v1/entities/{uid...} for ticket (with links and artifacts)
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/entities/scrolls:ticket:SCROLLS-001", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var ticketDetail sqlite.EntityDetail
	decodeJSON(t, resp, &ticketDetail)
	if ticketDetail.UID != "scrolls:ticket:SCROLLS-001" || len(ticketDetail.Artifacts) != 5 || len(ticketDetail.OutgoingLinks) == 0 {
		t.Fatalf("unexpected ticket detail: uid=%s artifacts=%d outgoing=%d", ticketDetail.UID, len(ticketDetail.Artifacts), len(ticketDetail.OutgoingLinks))
	}

	// 4. GET /api/v1/entities/{uid...} for doc with multiple slashes in UID
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/entities/scrolls:doc:docs/api/v1/contract", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var docDetail sqlite.EntityDetail
	decodeJSON(t, resp, &docDetail)
	if docDetail.UID != "scrolls:doc:docs/api/v1/contract" || docDetail.Title != "HTTP API Contract" {
		t.Fatalf("unexpected doc detail: %+v", docDetail)
	}

	// Missing entity -> 404
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/entities/scrolls:ticket:SCROLLS-999", "", nil)
	assertStatus(t, resp, http.StatusNotFound)
	_ = resp.Body.Close()

	// 5. GET /api/v1/search
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/search?q=FTS5&project=scrolls&type=adr", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var searchPayload struct {
		Results []sqlite.SearchResult `json:"results"`
	}
	decodeJSON(t, resp, &searchPayload)
	if len(searchPayload.Results) != 1 || searchPayload.Results[0].LocalID != "ADR-001" {
		t.Fatalf("unexpected search results: %+v", searchPayload.Results)
	}

	// Empty search query returns empty list
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/search", "", nil)
	assertStatus(t, resp, http.StatusOK)
	decodeJSON(t, resp, &searchPayload)
	if len(searchPayload.Results) != 0 {
		t.Fatalf("expected 0 results for empty query, got %d", len(searchPayload.Results))
	}

	// 6. GET /api/v1/audit with filters
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/audit?actor=agent-coder-1&run_id=run-seed-2&project=scrolls&order=asc", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var auditPayload struct {
		Events []domain.AuditEvent `json:"events"`
	}
	decodeJSON(t, resp, &auditPayload)
	if len(auditPayload.Events) != 1 || auditPayload.Events[0].Action != "ticket.collect_artifacts" {
		t.Fatalf("unexpected audit events: %+v", auditPayload.Events)
	}

	// 7. GET /api/v1/health (clean)
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/health", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var health healthResponse
	decodeJSON(t, resp, &health)
	if health.Status != "ok" || health.TotalProjects != 1 || health.TotalEntities != 4 || health.TotalArtifacts != 5 || len(health.ValidationErrors) != 0 {
		t.Fatalf("unexpected clean health response: %+v", health)
	}

	// Introduce a broken markdown file and reindex -> health reports degraded + validation_errors
	brokenPath := filepath.Join(env.dataDir, "projects", "scrolls", "tickets", "SCROLLS-999.md")
	if err := os.WriteFile(brokenPath, []byte("---\ntype: ticket\nid: [broken\n---\n"), 0o644); err != nil {
		t.Fatalf("write broken file: %v", err)
	}
	if _, err := env.indexer.FullReindex(context.Background()); err != nil {
		t.Fatalf("FullReindex: %v", err)
	}
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/health", "", nil)
	assertStatus(t, resp, http.StatusOK)
	decodeJSON(t, resp, &health)
	if health.Status != "degraded" || len(health.ValidationErrors) == 0 {
		t.Fatalf("expected degraded health with validation errors, got: %+v", health)
	}
}

func TestObserverTicketClosure(t *testing.T) {
	env := setupTestEnv(t, 0)
	rev, _ := env.seedSampleData()
	ticket, err := env.svc.UpdateTicketStatus(t.Context(), app.UpdateTicketStatusRequest{
		Caller:    app.Caller{Role: domain.RoleHarness, Actor: "orchestrator", RunID: "cancel"},
		ProjectID: "scrolls", TicketID: "SCROLLS-001", ExpectedRevision: rev, Status: domain.TicketStatusCanceled,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/projects/scrolls/entities?type=ticket", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var result struct {
		Entities []struct {
			UID      string    `json:"uid"`
			ClosedAt time.Time `json:"closed_at"`
		} `json:"entities"`
	}
	decodeJSON(t, resp, &result)
	if len(result.Entities) != 1 || result.Entities[0].UID != ticket.UID().String() || !result.Entities[0].ClosedAt.Equal(ticket.UpdatedAt) {
		t.Fatalf("expected ticket closed at %v, got %+v", ticket.UpdatedAt, result.Entities)
	}
}

func TestArtifactMetadataAndSecureContentServing(t *testing.T) {
	env := setupTestEnv(t, 0)
	_, collected := env.seedSampleData()

	byName := make(map[string]domain.ArtifactMeta, len(collected))
	for _, a := range collected {
		byName[a.Filename] = a
	}

	// Metadata endpoint
	pngMeta := byName["shot.png"]
	resp := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/artifacts/"+pngMeta.ArtifactID, "", nil)
	assertStatus(t, resp, http.StatusOK)
	var gotMeta domain.ArtifactMeta
	decodeJSON(t, resp, &gotMeta)
	if gotMeta.ArtifactID != pngMeta.ArtifactID || gotMeta.SHA256 != pngMeta.SHA256 {
		t.Fatalf("unexpected artifact metadata: %+v", gotMeta)
	}

	// Not found artifact
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/artifacts/art_20261225T120000Z_deadbeef", "", nil)
	assertStatus(t, resp, http.StatusNotFound)
	_ = resp.Body.Close()

	// Content security checks
	cases := []struct {
		filename       string
		query          string
		wantDispPrefix string
		wantCTPrefix   string
	}{
		{filename: "shot.png", wantDispPrefix: "inline;", wantCTPrefix: "image/png"},
		{filename: "shot.png", query: "?download=1", wantDispPrefix: "attachment;", wantCTPrefix: "image/png"},
		{filename: "verify.py", wantDispPrefix: "inline;", wantCTPrefix: "text/plain"},
		{filename: "evil.html", wantDispPrefix: "attachment;", wantCTPrefix: "text/html"},
		{filename: "vector.svg", wantDispPrefix: "attachment;", wantCTPrefix: "image/svg+xml"},
		{filename: "bundle.zip", wantDispPrefix: "attachment;", wantCTPrefix: "application/zip"},
	}

	for _, tc := range cases {
		meta := byName[tc.filename]
		url := env.server.URL + "/api/v1/artifacts/" + meta.ArtifactID + "/content" + tc.query
		resp := doRequest(t, http.MethodGet, url, "", nil)
		assertStatus(t, resp, http.StatusOK)

		if gotCSP := resp.Header.Get("Content-Security-Policy"); gotCSP != artifactCSP {
			t.Errorf("%s: CSP = %q, want %q", tc.filename, gotCSP, artifactCSP)
		}
		if gotNoSniff := resp.Header.Get("X-Content-Type-Options"); gotNoSniff != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", tc.filename, gotNoSniff)
		}
		if gotDisp := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(gotDisp, tc.wantDispPrefix) {
			t.Errorf("%s (%s): Content-Disposition = %q, want prefix %q", tc.filename, tc.query, gotDisp, tc.wantDispPrefix)
		}
		if gotCT := resp.Header.Get("Content-Type"); !strings.HasPrefix(gotCT, tc.wantCTPrefix) {
			t.Errorf("%s: Content-Type = %q, want prefix %q", tc.filename, gotCT, tc.wantCTPrefix)
		}
		if gotETag := resp.Header.Get("ETag"); gotETag != `"`+meta.SHA256+`"` {
			t.Errorf("%s: ETag = %q, want %q", tc.filename, gotETag, `"`+meta.SHA256+`"`)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}

	// Missing blob on disk returns 404
	blobAbs, err := env.svc.ResolveArtifactBlobPath(byName["bundle.zip"].BlobPath)
	if err != nil {
		t.Fatalf("ResolveArtifactBlobPath: %v", err)
	}
	if err := os.Remove(blobAbs); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/artifacts/"+byName["bundle.zip"].ArtifactID+"/content", "", nil)
	assertStatus(t, resp, http.StatusNotFound)
	_ = resp.Body.Close()
}

func TestSSEStreamEventsAndKeepAlivePing(t *testing.T) {
	env := setupTestEnv(t, 40*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.server.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/events: %v", err)
	}
	defer resp.Body.Close()

	assertStatus(t, resp, http.StatusOK)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	reader := bufio.NewReader(resp.Body)
	linesCh := make(chan string, 32)
	go func() {
		defer close(linesCh)
		for {
			line, readErr := reader.ReadString('\n')
			if line != "" {
				linesCh <- line
			}
			if readErr != nil {
				return
			}
		}
	}()

	// Wait for initial ": connected"
	waitForLine := func(match func(string) bool, desc string) string {
		for {
			select {
			case line, ok := <-linesCh:
				if !ok {
					t.Fatalf("SSE stream closed before receiving %s", desc)
				}
				if match(line) {
					return line
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	waitForLine(func(s string) bool { return strings.TrimSpace(s) == ": connected" }, "initial connected comment")

	// Publish an event on EventBus
	env.events.Publish(audit.Event{
		Type:      audit.EventEntityUpdated,
		Project:   "scrolls",
		EntityUID: "scrolls:ticket:SCROLLS-001",
		Actor:     "agent-1",
		RunID:     "run-sse",
	})

	waitForLine(func(s string) bool { return strings.TrimSpace(s) == "event: entity.updated" }, "entity.updated event header")
	dataLine := waitForLine(func(s string) bool { return strings.HasPrefix(s, "data: ") }, "entity.updated data line")
	var gotEv audit.Event
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(dataLine), "data: ")), &gotEv); err != nil {
		t.Fatalf("unmarshal SSE data: %v", err)
	}
	if gotEv.EntityUID != "scrolls:ticket:SCROLLS-001" || gotEv.Type != audit.EventEntityUpdated {
		t.Fatalf("unexpected SSE event payload: %+v", gotEv)
	}

	// Verify keep-alive ": ping" is sent
	waitForLine(func(s string) bool { return strings.TrimSpace(s) == ": ping" }, "keep-alive ping")
}

func TestAdminReindexAuthAndSSEBroadcast(t *testing.T) {
	env := setupTestEnv(t, 5*time.Second)
	env.seedSampleData()

	// 1. Missing token -> 401
	resp := doRequest(t, http.MethodPost, env.server.URL+"/admin/reindex", "", nil)
	assertStatus(t, resp, http.StatusUnauthorized)
	if resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("expected WWW-Authenticate header on 401")
	}
	_ = resp.Body.Close()

	// 2. Wrong token -> 401
	resp = doRequest(t, http.MethodPost, env.server.URL+"/admin/reindex", "wrong-token", nil)
	assertStatus(t, resp, http.StatusUnauthorized)
	_ = resp.Body.Close()

	// 3. Agent token -> 403 Forbidden
	resp = doRequest(t, http.MethodPost, env.server.URL+"/admin/reindex", testAgentToken, nil)
	assertStatus(t, resp, http.StatusForbidden)
	_ = resp.Body.Close()

	// 4. Subscribe to EventBus, add a file directly on disk, and trigger POST /admin/reindex with harness token.
	ch, unsub := env.events.Subscribe()
	defer unsub()

	now := time.Now().UTC().Truncate(time.Second)
	if _, _, err := env.repo.WriteDoc(&domain.Doc{
		ID:        "docs/manual-disk-doc",
		Project:   "scrolls",
		Title:     "Manual Disk Doc",
		Status:    domain.DocStatusActive,
		Body:      "Added directly on disk before admin reindex.",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteDoc on disk: %v", err)
	}

	resp = doRequest(t, http.MethodPost, env.server.URL+"/admin/reindex", testHarnessToken, []byte(`{"actor":"ops","run_id":"run-reindex-1"}`))
	assertStatus(t, resp, http.StatusOK)
	var reindexRes adminReindexResponse
	decodeJSON(t, resp, &reindexRes)
	if reindexRes.Status != "ok" || reindexRes.Indexed < 5 {
		t.Fatalf("unexpected admin reindex response: %+v", reindexRes)
	}

	// Verify reindex.completed event was published
	select {
	case ev := <-ch:
		if ev.Type != audit.EventReindexCompleted {
			t.Fatalf("event type = %q, want %q", ev.Type, audit.EventReindexCompleted)
		}
		if ev.Actor != "ops" || ev.RunID != "run-reindex-1" {
			t.Fatalf("unexpected event metadata: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reindex.completed SSE event")
	}

	// Verify newly indexed doc is queryable via REST API
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/entities/scrolls:doc:docs/manual-disk-doc", "", nil)
	assertStatus(t, resp, http.StatusOK)
	_ = resp.Body.Close()
}

func TestSPAHostingAndFallback(t *testing.T) {
	env := setupTestEnv(t, 0)

	// Root serves index.html
	resp := doRequest(t, http.MethodGet, env.server.URL+"/", "", nil)
	assertStatus(t, resp, http.StatusOK)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "Scrolls SPA") {
		t.Fatalf("unexpected root body: %q", string(body))
	}

	// Static asset serves file directly
	resp = doRequest(t, http.MethodGet, env.server.URL+"/assets/app.js", "", nil)
	assertStatus(t, resp, http.StatusOK)
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "console.log") {
		t.Fatalf("unexpected static asset body: %q", string(body))
	}

	// Unknown non-API path falls back to index.html for Vue Router
	resp = doRequest(t, http.MethodGet, env.server.URL+"/projects/scrolls/tickets/SCROLLS-001", "", nil)
	assertStatus(t, resp, http.StatusOK)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("SPA fallback Content-Type = %q, want text/html", ct)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "Scrolls SPA") {
		t.Fatalf("unexpected SPA fallback body: %q", string(body))
	}

	// Unknown /api/* path returns 404 JSON, NOT index.html
	resp = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/does-not-exist", "", nil)
	assertStatus(t, resp, http.StatusNotFound)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("unknown API path Content-Type = %q, want application/json", ct)
	}
	_ = resp.Body.Close()

	// Non-GET/HEAD on SPA route returns 405
	resp = doRequest(t, http.MethodPost, env.server.URL+"/projects/scrolls/tickets/SCROLLS-001", "", nil)
	assertStatus(t, resp, http.StatusMethodNotAllowed)
	_ = resp.Body.Close()
}

func doRequest(t *testing.T, method, url, bearerToken string, body []byte) *http.Response {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, url, err)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do %s %s: %v", method, url, err)
	}
	return resp
}

func assertStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want %d; body: %s", resp.StatusCode, want, string(body))
	}
}

func decodeJSON(t *testing.T, resp *http.Response, dst any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
}

func TestReadOnlyEpicEndpoints(t *testing.T) {
	env := setupTestEnv(t, 0)
	ctx := t.Context()
	caller := app.Caller{Role: domain.RoleHarness, Actor: "planner", RunID: "epics"}
	if _, err := env.svc.CreateProject(ctx, app.CreateProjectRequest{
		Caller: caller, ID: "demo", Prefix: "D", Title: "Demo", WorkspaceRoot: env.workspace,
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	epic, err := env.svc.CreateEpic(ctx, app.CreateEpicRequest{Caller: caller, ProjectID: "demo", Title: "Release", Body: "## Goal\nShip.", CreatedAt: &start})
	if err != nil {
		t.Fatal(err)
	}
	later := start.Add(time.Hour)
	if _, err := env.svc.CreateEpic(ctx, app.CreateEpicRequest{
		Caller: caller, ProjectID: "demo", Title: "Another epic", CreatedAt: &later, DependsOn: []string{epic.ID},
	}); err != nil {
		t.Fatal(err)
	}
	for i, status := range []domain.TicketStatus{domain.TicketStatusDone, domain.TicketStatusBlocked, domain.TicketStatusReady} {
		created := start.Add(time.Duration(i) * time.Hour)
		req := app.CreateTicketRequest{Caller: caller, ProjectID: "demo", Title: "Release task", Status: status, CreatedAt: &created}
		if status != domain.TicketStatusReady {
			req.EpicID = &epic.ID
		}
		if _, err := env.svc.CreateTicket(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	base := env.server.URL + "/api/v1/projects/demo"
	get := func(url string, dst any) {
		t.Helper()
		resp := doRequest(t, "GET", url, "", nil)
		assertStatus(t, resp, http.StatusOK)
		decodeJSON(t, resp, dst)
	}
	var list struct {
		Epics []sqlite.EpicSummary `json:"epics"`
	}
	get(base+"/epics", &list)
	if len(list.Epics) != 2 || list.Epics[0].UID != epic.UID().String() || list.Epics[0].Total != 2 ||
		list.Epics[0].Blocked != 1 || list.Epics[0].Progress == nil || *list.Epics[0].Progress != 0.5 ||
		list.Epics[1].Total != 0 || list.Epics[1].Progress != nil || list.Epics[1].UnfinishedDependencies != 1 {
		t.Fatalf("epic summaries: %+v", list)
	}
	contextURL := base + "/epics/EPIC-001/context"
	var first, next sqlite.EpicContext
	get(contextURL+"?limit=1", &first)
	if first.Epic.Revision != epic.Revision || first.Goal != "Ship." || first.Tickets.Total != 2 || len(first.Tickets.Items) != 1 ||
		first.Tickets.NextCursor == "" || first.BlockingTickets.Total != 1 || first.Epic.Blocked != 1 {
		t.Fatalf("first page: %+v", first)
	}
	get(contextURL+"?limit=1&tickets_cursor="+first.Tickets.NextCursor, &next)
	if next.Tickets.Total != 2 || len(next.Tickets.Items) != 1 || next.Tickets.Items[0].UID != "demo:ticket:D-002" || next.Tickets.NextCursor != "" {
		t.Fatalf("next page: %+v", next.Tickets)
	}
	var blocked sqlite.EpicContext
	get(contextURL+"?limit=1&ticket_status=blocked", &blocked)
	if blocked.Tickets.Total != 1 || len(blocked.Tickets.Items) != 1 || blocked.Tickets.Items[0].UID != "demo:ticket:D-002" ||
		blocked.Tickets.NextCursor != "" || blocked.Epic.Total != 2 || blocked.Epic.Done != 1 {
		t.Fatalf("filtered tickets: %+v, epic: %+v", blocked.Tickets, blocked.Epic)
	}
	for _, tc := range []struct {
		query   string
		count   int
		firstID string
	}{
		{"type=epic", 2, "EPIC-002"},
		{"type=ticket", 3, "D-003"},
		{"epic_id=EPIC-001&limit=1&offset=1", 1, "D-001"},
		{"epic_id=EPIC-001&status=blocked", 1, "D-002"},
		{"without_epic=true", 1, "D-003"},
		{"type=ticket&without_epic=false", 3, "D-003"},
	} {
		var result struct {
			Entities []sqlite.EntitySummary `json:"entities"`
		}
		get(base+"/entities?"+tc.query, &result)
		if len(result.Entities) != tc.count || result.Entities[0].LocalID != tc.firstID {
			t.Fatalf("entities?%s: %+v", tc.query, result)
		}
	}
	var search struct {
		Results []sqlite.SearchResult `json:"results"`
	}
	get(env.server.URL+"/api/v1/search?q=Release&project=demo&without_epic=true", &search)
	if len(search.Results) != 1 || search.Results[0].LocalID != "D-003" {
		t.Fatalf("search results: %+v", search)
	}
	for _, path := range []string{
		"/entities?without_epic=maybe", "/entities?epic_id=D-001", "/entities?epic_id=EPIC-001&without_epic=true",
		"/epics/D-001/context", "/epics/EPIC-001/context?limit=-1", "/epics/EPIC-001/context?docs_cursor=invalid",
		"/epics/EPIC-001/context?ticket_status=invalid",
	} {
		resp := doRequest(t, "GET", base+path, "", nil)
		assertStatus(t, resp, http.StatusBadRequest)
		resp.Body.Close()
	}
	resp := doRequest(t, "GET", base+"/epics/EPIC-999/context", "", nil)
	assertStatus(t, resp, http.StatusNotFound)
	resp.Body.Close()
}

func TestReadOnlyLinkEndpoints(t *testing.T) {
	env := setupTestEnv(t, 0)
	_, files := env.seedSampleData()
	caller := app.Caller{Role: domain.RoleHarness, Actor: "planner", RunID: "links"}
	ticket, err := env.svc.CreateTicket(t.Context(), app.CreateTicketRequest{Caller: caller, ProjectID: "scrolls", Title: "Links", Body: "[x](missing.md) [y](missing.md) `net/http`"})
	if err != nil {
		t.Fatal(err)
	}
	registered, err := env.svc.RegisterAliases(t.Context(), app.RegisterAliasesRequest{Caller: caller, ProjectID: "scrolls",
		Aliases: []app.AliasChange{{Raw: "old/guide.md", TargetUID: "scrolls:adr:ADR-001"}, {Raw: "old/img.png", TargetUID: files[0].UID().String()}},
		Views: []fsrepo.View{{ViewID: "pictures", Kind: "gallery", Filter: &fsrepo.ViewFilter{
			Type: domain.EntityTypeArtifact, OwnerUID: files[0].CanonicalEntityUID(), RelSourcePrefix: files[0].RelSource,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	changes := func() int {
		var count int
		if err := env.db.SQL().QueryRow("SELECT total_changes()").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := changes()
	gallery, err := env.svc.GetEntity(t.Context(), "scrolls://projects/scrolls/views/pictures")
	if err != nil || gallery.View == nil || len(gallery.View.UIDs) != 1 || gallery.View.UIDs[0] != files[0].UID().String() {
		t.Fatalf("gallery: %+v %v", gallery, err)
	}
	base := env.server.URL + "/api/v1"
	resp := doRequest(t, "GET", base+"/projects/scrolls/aliases?prefix=old/&target_uid=scrolls:adr:ADR-001", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var aliases app.ListAliasesResult
	decodeJSON(t, resp, &aliases)
	if aliases.Revision != registered.Revision || len(aliases.Aliases) != 1 || aliases.Aliases[0].Raw != "old/guide.md" {
		t.Fatalf("aliases: %+v", aliases)
	}
	resp = doRequest(t, "GET", base+"/projects/scrolls/broken-links?limit=1&severity=error&kind=markdown_link&source_uid="+ticket.UID().String(), "", nil)
	assertStatus(t, resp, http.StatusOK)
	var page app.DiagnosticPage
	decodeJSON(t, resp, &page)
	if page.Errors != 2 || page.UniqueTargets != 1 || len(page.Issues) != 1 || page.NextCursor == "" {
		t.Fatalf("diagnostics: %+v", page)
	}
	resp = doRequest(t, "GET", base+"/projects/scrolls/broken-links?severity=info&source_uid="+ticket.UID().String(), "", nil)
	assertStatus(t, resp, http.StatusOK)
	var info app.DiagnosticPage
	decodeJSON(t, resp, &info)
	if info.Info != 1 || info.Total != 1 || info.Errors != 0 || info.Warnings != 0 || len(info.Issues) != 1 || info.Issues[0].Severity != "info" {
		t.Fatalf("info filter: %+v", info)
	}
	resp = doRequest(t, "POST", base+"/resolve", "", []byte(`{"project":"scrolls","source_uid":"scrolls:ticket:SCROLLS-001","links":[{"raw":"old/img.png","kind":"workspace_path"},{"raw":"old/guide.md","kind":"workspace_path"},{"raw":"absent.md","kind":"markdown_link"}]}`))
	assertStatus(t, resp, http.StatusOK)
	var resolved app.ResolveLinksResult
	decodeJSON(t, resp, &resolved)
	if len(resolved.Results) != 3 || resolved.Results[0].TargetType != "artifact" || resolved.Results[0].TargetUID != files[0].UID().String() || resolved.Results[1].TargetUID != "scrolls:adr:ADR-001" || resolved.Results[2].Reason != "missing_target" {
		t.Fatalf("resolve: %+v", resolved)
	}
	resp = doRequest(t, "GET", base+"/projects/scrolls/entities?q=old/img.png", "", nil)
	assertStatus(t, resp, http.StatusOK)
	var matches struct {
		Entities []sqlite.EntitySummary `json:"entities"`
	}
	decodeJSON(t, resp, &matches)
	if len(matches.Entities) != 1 || matches.Entities[0].UID != files[0].UID().String() || matches.Entities[0].MatchedAlias != "old/img.png" {
		t.Fatalf("artifact match: %+v", matches)
	}
	for _, body := range []string{`{}`, `{"project":"scrolls","links":[{"raw":"x"}]}{}`, `{"project":"scrolls","aliases":[]}`} {
		resp = doRequest(t, "POST", base+"/resolve", "", []byte(body))
		assertStatus(t, resp, http.StatusBadRequest)
		resp.Body.Close()
	}
	if changes() != before {
		t.Fatal("read-only endpoints changed the index")
	}
}
