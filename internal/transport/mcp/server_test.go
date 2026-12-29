package mcp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/lockmgr"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

const (
	testHarnessToken = "harness-secret-token-001"
	testAgentToken   = "agent-secret-token-002"
)

type fakeGitChecker struct {
	mu      sync.Mutex
	tracked map[string]bool
}

func (f *fakeGitChecker) IsTracked(_ context.Context, _ string, relPath string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tracked[filepath.ToSlash(relPath)], nil
}

type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(clone)
}

type mcpTestEnv struct {
	workspaceDir string
	gitChecker   *fakeGitChecker
	svc          *app.AppService
	mcpSrv       *Server
	httpSrv      *httptest.Server
}

func newMCPTestEnv(t *testing.T) *mcpTestEnv {
	t.Helper()

	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	workspaceDir := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}

	repo, err := fsrepo.New(dataDir)
	if err != nil {
		t.Fatalf("fsrepo.New: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	gitChecker := &fakeGitChecker{tracked: make(map[string]bool)}
	vault, err := artifacts.NewVault(dataDir, 10*1024*1024, artifacts.WithGitChecker(gitChecker))
	if err != nil {
		t.Fatalf("artifacts.NewVault: %v", err)
	}

	dbPath := filepath.Join(repo.IndexDir(), "index.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	indexer, err := sqlite.NewIndexer(db, dataDir)
	if err != nil {
		t.Fatalf("sqlite.NewIndexer: %v", err)
	}

	auditLog, err := audit.NewLogger(ctx, dataDir, db)
	if err != nil {
		t.Fatalf("audit.NewLogger: %v", err)
	}

	events := audit.NewEventBus(64)
	t.Cleanup(events.Close)

	var clockMu sync.Mutex
	baseTime := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		baseTime = baseTime.Add(time.Second)
		return baseTime
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	svc, err := app.NewService(app.Config{
		Repo:     repo,
		Vault:    vault,
		DB:       db,
		Indexer:  indexer,
		Locks:    lockmgr.New(),
		AuditLog: auditLog,
		Events:   events,
		Logger:   logger,
		NowFunc:  nowFunc,
	})
	if err != nil {
		t.Fatalf("app.NewService: %v", err)
	}

	mcpSrv, err := NewServer(Config{
		Service:      svc,
		HarnessToken: testHarnessToken,
		AgentToken:   testAgentToken,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("mcp.NewServer: %v", err)
	}

	mux := http.NewServeMux()
	mcpSrv.RegisterRoutes(mux)

	httpSrv := httptest.NewServer(mux)
	t.Cleanup(httpSrv.Close)

	return &mcpTestEnv{
		workspaceDir: workspaceDir,
		gitChecker:   gitChecker,
		svc:          svc,
		mcpSrv:       mcpSrv,
		httpSrv:      httpSrv,
	}
}

func (e *mcpTestEnv) connectClient(t *testing.T, endpointPath, token string) *sdkmcp.ClientSession {
	t.Helper()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "test-mcp-client",
		Version: "0.1.0",
	}, nil)

	httpClient := &http.Client{
		Transport: &bearerRoundTripper{
			base:  e.httpSrv.Client().Transport,
			token: token,
		},
	}
	transport := &sdkmcp.StreamableClientTransport{
		Endpoint:             e.httpSrv.URL + endpointPath,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}

	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect MCP client to %s: %v", endpointPath, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callToolJSON[T any](t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) T {
	t.Helper()

	res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%s) returned tool error: %s", name, extractTextContent(t, res))
	}
	raw := extractTextContent(t, res)
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("CallTool(%s) unmarshal %q: %v", name, raw, err)
	}
	return out
}

func callToolExpectDomainError(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any, expectedCode domain.ErrorCode) domain.DomainError {
	t.Helper()

	res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) unexpected protocol error: %v", name, err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(%s) expected isError=true with %s, got success: %s", name, expectedCode, extractTextContent(t, res))
	}
	raw := extractTextContent(t, res)
	var de domain.DomainError
	if err := json.Unmarshal([]byte(raw), &de); err != nil {
		t.Fatalf("CallTool(%s) error content is not valid DomainError JSON %q: %v", name, raw, err)
	}
	if de.Code != expectedCode {
		t.Fatalf("CallTool(%s) expected error code %q, got %q (message=%q, details=%v)", name, expectedCode, de.Code, de.Message, de.Details)
	}
	return de
}

func extractTextContent(t *testing.T, res *sdkmcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("empty CallToolResult content")
	}
	tc, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestNewServerValidation(t *testing.T) {
	env := newMCPTestEnv(t)

	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "nil service",
			cfg:  Config{HarnessToken: "a", AgentToken: "b"},
		},
		{
			name: "empty harness token",
			cfg:  Config{Service: env.svc, HarnessToken: "", AgentToken: "b"},
		},
		{
			name: "empty agent token",
			cfg:  Config{Service: env.svc, HarnessToken: "a", AgentToken: ""},
		},
		{
			name: "equal tokens",
			cfg:  Config{Service: env.svc, HarnessToken: "same", AgentToken: "same"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewServer(tc.cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestBearerAuthMiddleware(t *testing.T) {
	env := newMCPTestEnv(t)

	// Verify test server is listening on loopback (127.0.0.1) so auth is exercised on localhost too.
	if !strings.Contains(env.httpSrv.URL, "127.0.0.1") && !strings.Contains(env.httpSrv.URL, "[::1]") {
		t.Fatalf("expected loopback httptest server URL, got %s", env.httpSrv.URL)
	}

	cases := []struct {
		name       string
		path       string
		authHeader string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "harness missing header",
			path:       PathHarness,
			authHeader: "",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "UNAUTHORIZED",
		},
		{
			name:       "agent missing header",
			path:       PathAgent,
			authHeader: "",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "UNAUTHORIZED",
		},
		{
			name:       "harness non-bearer scheme",
			path:       PathHarness,
			authHeader: "Basic dXNlcjpwYXNz",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "UNAUTHORIZED",
		},
		{
			name:       "harness empty bearer token",
			path:       PathHarness,
			authHeader: "Bearer   ",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "UNAUTHORIZED",
		},
		{
			name:       "harness unknown token",
			path:       PathHarness,
			authHeader: "Bearer wrong-token",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "UNAUTHORIZED",
		},
		{
			name:       "agent token against harness endpoint",
			path:       PathHarness,
			authHeader: "Bearer " + testAgentToken,
			wantStatus: http.StatusForbidden,
			wantCode:   string(domain.ErrCodeForbidden),
		},
		{
			name:       "harness token against agent endpoint",
			path:       PathAgent,
			authHeader: "Bearer " + testHarnessToken,
			wantStatus: http.StatusForbidden,
			wantCode:   string(domain.ErrCodeForbidden),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, env.httpSrv.URL+tc.path, strings.NewReader(`{}`))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}

			resp, err := env.httpSrv.Client().Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("expected HTTP %d, got %d (body=%s)", tc.wantStatus, resp.StatusCode, string(body))
			}

			if tc.wantStatus == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") == "" {
				t.Fatalf("expected WWW-Authenticate header on 401")
			}

			var body authErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("decode auth error JSON: %v", err)
			}
			if body.Code != tc.wantCode {
				t.Fatalf("expected error code %q, got %q", tc.wantCode, body.Code)
			}
		})
	}
}

func TestToolsListIsolation(t *testing.T) {
	env := newMCPTestEnv(t)

	harnessSession := env.connectClient(t, PathHarness, testHarnessToken)
	agentSession := env.connectClient(t, PathAgent, testAgentToken)

	harnessToolsRes, err := harnessSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("harness ListTools: %v", err)
	}
	agentToolsRes, err := agentSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("agent ListTools: %v", err)
	}

	harnessNames := make([]string, 0, len(harnessToolsRes.Tools))
	for _, tool := range harnessToolsRes.Tools {
		harnessNames = append(harnessNames, tool.Name)
	}
	agentNames := make([]string, 0, len(agentToolsRes.Tools))
	for _, tool := range agentToolsRes.Tools {
		agentNames = append(agentNames, tool.Name)
	}

	expectedHarness := []string{
		"stage_doc_batch",
		"stage_doc_restore",
		"get_doc_batch",
		"preview_doc_batch",
		"diff_doc_batch",
		"publish_doc_batch",
		"get_doc_publication",
		"cancel_doc_batch",
		"list_doc_versions",
		"get_doc_version",
		"diff_doc_versions",
		"get_epic_context",
		"create_epic",
		"update_epic",
		"update_epic_status",
		"search",
		"list_entities",
		"list_aliases",
		"resolve_links",
		"list_broken_links",
		"get_entity",
		"get_project_context",
		"validate_project",
		"list_entity_artifacts",
		"create_project",
		"update_project",
		"set_project_status",
		"create_ticket",
		"update_ticket_status",
		"append_ticket_worklog",
		"link_ticket_commits",
		"list_ticket_commits",
		"record_ticket_verification",
		"update_ticket_fields",
		"update_ticket_body",
		"collect_ticket_artifacts",
		"collect_entity_artifacts",
		"list_ticket_artifacts",
		"create_adr",
		"update_proposed_adr",
		"accept_adr",
		"reject_adr",
		"supersede_adr",
		"link_adr_supersede",
		"create_doc",
		"update_doc_section",
		"append_doc",
		"replace_doc_body",
		"set_doc_status",
		"register_aliases",
		"reindex_links",
		"import_batch",
		"collect_artifacts_batch",
		"rebind_artifacts",
		"retire_docs",
		"get_retired_doc",
		"rollback_retired_docs",
	}

	expectedAgent := []string{
		"list_doc_versions",
		"get_doc_version",
		"diff_doc_versions",
		"get_epic_context",
		"search",
		"list_entities",
		"list_aliases",
		"resolve_links",
		"list_broken_links",
		"get_entity",
		"get_project_context",
		"validate_project",
		"list_entity_artifacts",
		"create_ticket",
		"update_ticket_status",
		"append_ticket_worklog",
		"link_ticket_commits",
		"list_ticket_commits",
		"record_ticket_verification",
		"collect_ticket_artifacts",
		"collect_entity_artifacts",
		"list_ticket_artifacts",
		"create_adr",
		"update_proposed_adr",
		"create_doc",
		"update_doc_section",
		"append_doc",
		"replace_doc_body",
	}

	privilegedOnly := []string{
		"stage_doc_batch",
		"stage_doc_restore",
		"get_doc_batch",
		"preview_doc_batch",
		"diff_doc_batch",
		"publish_doc_batch",
		"get_doc_publication",
		"cancel_doc_batch",
		"create_epic",
		"update_epic",
		"update_epic_status",
		"create_project",
		"update_project",
		"set_project_status",
		"update_ticket_fields",
		"update_ticket_body",
		"accept_adr",
		"reject_adr",
		"supersede_adr",
		"link_adr_supersede",
		"set_doc_status",
		"register_aliases",
		"reindex_links",
		"import_batch",
		"collect_artifacts_batch",
		"rebind_artifacts",
		"retire_docs",
		"get_retired_doc",
		"rollback_retired_docs",
	}

	slices.Sort(harnessNames)
	slices.Sort(expectedHarness)
	if !slices.Equal(harnessNames, expectedHarness) {
		t.Fatalf("harness tools mismatch:\ngot  (%d): %v\nwant (%d): %v", len(harnessNames), harnessNames, len(expectedHarness), expectedHarness)
	}

	slices.Sort(agentNames)
	slices.Sort(expectedAgent)
	if !slices.Equal(agentNames, expectedAgent) {
		t.Fatalf("agent tools mismatch:\ngot  (%d): %v\nwant (%d): %v", len(agentNames), agentNames, len(expectedAgent), expectedAgent)
	}

	for _, forbiddenTool := range privilegedOnly {
		if slices.Contains(agentNames, forbiddenTool) {
			t.Fatalf("privileged tool %q must not appear in /mcp/agent tools/list", forbiddenTool)
		}
	}

	for _, list := range []*sdkmcp.ListToolsResult{harnessToolsRes, agentToolsRes} {
		for _, tool := range list.Tools {
			switch tool.Name {
			case "create_ticket", "update_ticket_fields", "update_epic", "update_epic_status", "search", "list_entities":
			default:
				continue
			}
			data, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			var schema jsonschema.Schema
			if err := json.Unmarshal(data, &schema); err != nil {
				t.Fatal(err)
			}
			id := schema.Properties["epic_id"]
			switch tool.Name {
			case "create_ticket", "update_ticket_fields":
				if list == agentToolsRes {
					if id != nil {
						t.Fatal("agent create_ticket advertises epic_id")
					}
				} else if id == nil || !slices.Contains(id.Types, "string") || !slices.Contains(id.Types, "null") || slices.Contains(schema.Required, "epic_id") {
					t.Fatalf("%s needs an optional nullable epic_id: %s", tool.Name, data)
				}
			case "update_epic", "update_epic_status":
				if id == nil || !slices.Contains(schema.Required, "expected_revision") {
					t.Fatalf("missing epic edit parameters: %s", data)
				}
			case "search", "list_entities":
				if id == nil || schema.Properties["without_epic"] == nil {
					t.Fatalf("missing epic filters: %s", data)
				}
			}
		}
	}

	// Attempting to call a harness-only tool directly on /mcp/agent must fail.
	_, err = agentSession.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name: "create_project",
		Arguments: map[string]any{
			"actor":  "agent-1",
			"run_id": "run-1",
			"id":     "hack",
			"prefix": "HACK",
			"title":  "Unauthorized",
		},
	})
	if err == nil {
		t.Fatalf("expected protocol error when agent calls unregistered tool create_project")
	}
}

func epicClients(t *testing.T) (*sdkmcp.ClientSession, *sdkmcp.ClientSession) {
	t.Helper()
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)
	callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor": "planner", "run_id": "seed", "id": "demo", "prefix": "D", "title": "Demo", "workspace_root": env.workspaceDir,
	})
	return harness, agent
}

func TestAgentEpicPermissions(t *testing.T) {
	harness, agent := epicClients(t)
	args := map[string]any{"actor": "agent", "run_id": "r01", "project": "demo", "title": "Draft"}
	for _, name := range []string{"create_epic", "update_epic", "update_epic_status", "update_ticket_fields", "assign_tickets_epic"} {
		de := callToolExpectDomainError(t, agent, name, args, domain.ErrCodeForbidden)
		if de.Details["reason"] != "role_not_allowed" {
			t.Fatalf("%s: %+v", name, de)
		}
	}
	for _, value := range []any{nil, "EPIC-001", "demo:epic:EPIC-001", 1} {
		args["epic_id"] = value
		callToolExpectDomainError(t, agent, "create_ticket", args, domain.ErrCodeForbidden)
	}
	delete(args, "epic_id")
	args["fields"] = map[string]any{"epic_id": nil}
	callToolExpectDomainError(t, agent, "create_ticket", args, domain.ErrCodeForbidden)
	delete(args, "fields")
	args["body"] = "Notes on epic_id"
	draft := callToolJSON[domain.Ticket](t, agent, "create_ticket", args)
	if draft.ID != "D-001" || draft.EpicID != nil || draft.Status != domain.TicketStatusBacklog {
		t.Fatalf("unexpected draft after rejected calls: %+v", draft)
	}
	args["ticket_id"], args["expected_revision"], args["epic_id"] = draft.ID, draft.Revision, nil
	for _, name := range []string{"update_ticket_fields", "update_ticket_status", "append_ticket_worklog", "collect_ticket_artifacts", "collect_entity_artifacts"} {
		callToolExpectDomainError(t, agent, name, args, domain.ErrCodeForbidden)
	}
	callToolExpectDomainError(t, agent, "import_batch", map[string]any{"tickets": []map[string]any{{"epic_id": nil}}}, domain.ErrCodeForbidden)
	card := callToolJSON[sqlite.EntityDetail](t, harness, "get_entity", map[string]any{"uid": draft.UID().String()})
	if card.Revision != draft.Revision || card.Epic != nil {
		t.Fatalf("agent changed the draft: %+v", card)
	}
	project := callToolJSON[sqlite.ProjectContext](t, agent, "get_project_context", map[string]any{"project": "demo"})
	if project.UnassignedEpicTicketCount != 1 || len(project.OpenTickets) != 1 {
		t.Fatalf("unexpected project after rejected calls: %+v", project)
	}
}

func TestEpicWritesAndMembership(t *testing.T) {
	harness, _ := epicClients(t)
	type reply struct {
		UID string `json:"uid"`
		domain.Epic
	}
	write := func(name string, args map[string]any, status domain.EpicStatus) reply {
		t.Helper()
		args["actor"], args["run_id"], args["project"], args["dry_run"] = "planner", "edit", "demo", true
		if name != "create_epic" {
			rev := args["expected_revision"]
			delete(args, "expected_revision")
			callToolExpectDomainError(t, harness, name, args, domain.ErrCodeValidationError)
			args["expected_revision"] = "stale"
			conflict := callToolExpectDomainError(t, harness, name, args, domain.ErrCodeConflict)
			blockers, ok := conflict.Details["blocking_uids"].([]any)
			if !ok || len(blockers) != 0 || conflict.Details["reason"] != "conflict" || conflict.Details["current_revision"] != rev {
				t.Fatalf("%s conflict: %+v", name, conflict)
			}
			args["expected_revision"] = rev
		}
		preview := callToolJSON[struct {
			DryRun    bool  `json:"dry_run"`
			Persisted bool  `json:"persisted"`
			Result    reply `json:"result"`
		}](t, harness, name, args)
		if !preview.DryRun || preview.Persisted || preview.Result.Revision == "" || preview.Result.Status != status {
			t.Fatalf("%s preview: %+v", name, preview)
		}
		args["dry_run"] = false
		saved := callToolJSON[reply](t, harness, name, args)
		if saved.UID != "demo:epic:EPIC-001" || saved.UID != preview.Result.UID || saved.Status != status || saved.Revision == "" || saved.Revision == args["expected_revision"] {
			t.Fatalf("%s result: %+v", name, saved)
		}
		return saved
	}
	epic := write("create_epic", map[string]any{"title": "Delivery"}, domain.EpicStatusPlanned)
	epic = write("update_epic", map[string]any{
		"epic_id": epic.ID, "expected_revision": epic.Revision, "body": "## Goal\nShip.\n\n## Criteria\nDelivered.",
	}, domain.EpicStatusPlanned)
	epic = write("update_epic_status", map[string]any{
		"epic_id": epic.ID, "expected_revision": epic.Revision, "status": "active",
	}, domain.EpicStatusActive)
	args := map[string]any{"actor": "planner", "run_id": "assign", "project": "demo", "title": "Package", "epic_id": epic.UID}
	ticket := callToolJSON[domain.Ticket](t, harness, "create_ticket", args)
	if ticket.EpicID == nil || *ticket.EpicID != epic.ID {
		t.Fatalf("create_ticket: %+v", ticket)
	}
	de := callToolExpectDomainError(t, harness, "update_epic_status", map[string]any{
		"actor": "planner", "run_id": "close", "project": "demo", "epic_id": epic.ID, "expected_revision": epic.Revision, "status": "done",
	}, domain.ErrCodePreconditionFailed)
	blockers, _ := de.Details["blocking_uids"].([]any)
	if de.Details["reason"] != "done_ticket_required" || len(blockers) != 1 || blockers[0] != ticket.UID().String() {
		t.Fatalf("missing blockers: %+v", de)
	}
	delete(args, "epic_id")
	args["ticket_id"], args["expected_revision"], args["title"] = ticket.ID, ticket.Revision, "Pack"
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_fields", args)
	if ticket.EpicID == nil || *ticket.EpicID != epic.ID || ticket.Title != "Pack" {
		t.Fatalf("omission changed membership: %+v", ticket)
	}
	delete(args, "title")
	args["expected_revision"], args["epic_id"] = ticket.Revision, nil
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_fields", args)
	if ticket.EpicID != nil {
		t.Fatalf("null did not clear membership: %+v", ticket)
	}
	args["expected_revision"], args["epic_id"] = ticket.Revision, epic.ID
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_fields", args)
	if ticket.EpicID == nil || *ticket.EpicID != epic.ID {
		t.Fatalf("assign by local ID: %+v", ticket)
	}
}

func TestEpicReadsAndFilters(t *testing.T) {
	harness, agent := epicClients(t)
	epic := callToolJSON[domain.Epic](t, harness, "create_epic", map[string]any{
		"actor": "planner", "run_id": "seed", "project": "demo", "title": "Shipping",
		"body": "## Goal\nShip.\n\n## Criteria\nDelivered.",
	})
	epic = callToolJSON[domain.Epic](t, harness, "update_epic_status", map[string]any{
		"actor": "planner", "run_id": "seed", "project": "demo", "epic_id": epic.ID,
		"expected_revision": epic.Revision, "status": "active",
	})
	uid := epic.UID().String()
	const uri = "scrolls://projects/demo/epics/EPIC-001"
	for _, id := range []any{epic.ID, uid, nil} {
		callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
			"actor": "planner", "run_id": "seed", "project": "demo", "title": "Shipping task", "epic_id": id,
		})
	}
	callToolJSON[app.RegisterAliasesResult](t, harness, "register_aliases", map[string]any{
		"actor": "planner", "run_id": "seed", "project": "demo", "expected_revision": "",
		"aliases": []app.AliasChange{
			{Raw: "old/a.md", TargetUID: uid}, {Raw: "old/b.md", TargetUID: uid},
			{Raw: "old/task.md", TargetUID: "demo:ticket:D-001"},
		},
	})
	for role, session := range map[string]*sdkmcp.ClientSession{"agent": agent, "harness": harness} {
		t.Run(role, func(t *testing.T) {
			project := callToolJSON[sqlite.ProjectContext](t, session, "get_project_context", map[string]any{"project": "demo"})
			if len(project.ActiveEpics) != 1 || project.ActiveEpics[0].UID != uid || project.ActiveEpics[0].Total != 2 || project.UnassignedEpicTicketCount != 1 {
				t.Fatalf("project: %+v", project)
			}
			templates, err := session.ListResourceTemplates(t.Context(), nil)
			if err != nil || !slices.ContainsFunc(templates.ResourceTemplates, func(tpl *sdkmcp.ResourceTemplate) bool {
				return tpl.URITemplate == "scrolls://projects/{project}/epics/{id}"
			}) {
				t.Fatalf("missing epic template: %v", err)
			}
			resource, err := session.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: uri})
			if err != nil || len(resource.Contents) != 1 {
				t.Fatalf("epic resource: %+v %v", resource, err)
			}
			var detail sqlite.EntityDetail
			if err := json.Unmarshal([]byte(resource.Contents[0].Text), &detail); err != nil {
				t.Fatal(err)
			}
			for _, card := range []sqlite.EntityDetail{
				detail,
				callToolJSON[sqlite.EntityDetail](t, session, "get_entity", map[string]any{"uid": uid}),
				callToolJSON[sqlite.EntityDetail](t, session, "get_entity", map[string]any{"project": "demo", "uid": "old/a.md"}),
			} {
				if card.UID != uid || card.CanonicalURI != uri || card.Revision != epic.Revision || len(card.Aliases) != 2 ||
					card.Aliases[0].Raw != "old/a.md" || len(card.IncomingLinks) != 2 || card.IncomingLinks[0].LinkType != domain.LinkTypeBelongsToEpic {
					t.Fatalf("epic detail: %+v", card)
				}
			}
			args := map[string]any{"project": "demo", "epic_id": epic.ID, "limit": 1}
			first := callToolJSON[sqlite.EpicContext](t, session, "get_epic_context", args)
			if first.Epic.Revision != epic.Revision || first.Goal != "Ship." || first.Tickets.Total != 2 ||
				len(first.Tickets.Items) != 1 || first.Tickets.NextCursor == "" || first.Aliases.Total != 2 ||
				first.Aliases.NextCursor == "" || first.IncomingLinks.Total != 2 || first.IncomingLinks.NextCursor == "" {
				t.Fatalf("first page: %+v", first)
			}
			args["cursors"] = sqlite.EpicCursors{Tickets: first.Tickets.NextCursor, Aliases: first.Aliases.NextCursor, IncomingLinks: first.IncomingLinks.NextCursor}
			next := callToolJSON[sqlite.EpicContext](t, session, "get_epic_context", args)
			if len(next.Tickets.Items) != 1 || next.Tickets.Items[0].UID != "demo:ticket:D-002" || next.Tickets.NextCursor != "" ||
				len(next.IncomingLinks.Items) != 1 || next.IncomingLinks.Items[0].SourceUID != "demo:ticket:D-002" ||
				len(next.Aliases.Items) != 1 || next.Aliases.Items[0].Raw != "old/b.md" ||
				len(next.BlockingTickets.Items) != 1 || next.BlockingTickets.Items[0].UID != "demo:ticket:D-001" {
				t.Fatalf("independent cursors: %+v", next)
			}
			args["cursors"] = sqlite.EpicCursors{Tickets: "invalid"}
			callToolExpectDomainError(t, session, "get_epic_context", args, domain.ErrCodeValidationError)

			for tool, key := range map[string]string{"search": "results", "list_entities": "entities"} {
				for _, tc := range []struct {
					args map[string]any
					want []string
				}{
					{map[string]any{"type": "epic"}, []string{uid}},
					{map[string]any{"epic_id": epic.ID}, []string{"demo:ticket:D-001", "demo:ticket:D-002"}},
					{map[string]any{"without_epic": true}, []string{"demo:ticket:D-003"}},
					{map[string]any{"type": "ticket", "query": "old/task.md", "epic_id": epic.ID}, []string{"demo:ticket:D-001"}},
					{map[string]any{"query": "old/task.md", "without_epic": true}, nil},
				} {
					tc.args["project"] = "demo"
					if tool == "search" && tc.args["query"] == nil {
						tc.args["query"] = "Shipping"
					}
					out := callToolJSON[map[string][]sqlite.EntitySummary](t, session, tool, tc.args)
					var got []string
					for _, item := range out[key] {
						got = append(got, item.UID)
					}
					slices.Sort(got)
					if !slices.Equal(got, tc.want) {
						t.Fatalf("%s %v: got %v, want %v", tool, tc.args, got, tc.want)
					}
				}
				callToolExpectDomainError(t, session, tool, map[string]any{"query": "Shipping", "epic_id": epic.ID, "without_epic": true}, domain.ErrCodeValidationError)
			}
		})
	}
}

func TestValidationAndDomainErrors(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)

	// Missing actor -> VALIDATION_ERROR in structured JSON with isError=true.
	callToolExpectDomainError(t, harness, "create_project", map[string]any{
		"run_id": "run-1",
		"id":     "demo",
		"prefix": "DEMO",
		"title":  "Demo",
	}, domain.ErrCodeValidationError)

	// Missing run_id -> VALIDATION_ERROR.
	callToolExpectDomainError(t, harness, "create_project", map[string]any{
		"actor":  "harness-1",
		"id":     "demo",
		"prefix": "DEMO",
		"title":  "Demo",
	}, domain.ErrCodeValidationError)

	// Create valid project.
	proj := callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor":          "harness-1",
		"run_id":         "run-1",
		"id":             "demo",
		"prefix":         "DEMO",
		"title":          "Demo Project",
		"workspace_root": env.workspaceDir,
		"body":           "Overview",
	})

	// Missing expected_revision on mutation -> VALIDATION_ERROR.
	callToolExpectDomainError(t, harness, "update_project", map[string]any{
		"actor":   "harness-1",
		"run_id":  "run-1",
		"project": "demo",
		"title":   "New Title",
	}, domain.ErrCodeValidationError)

	// Stale expected_revision -> CONFLICT with current_revision.
	conflictErr := callToolExpectDomainError(t, harness, "update_project", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-1",
		"project":           "demo",
		"expected_revision": "stale-rev",
		"title":             "New Title",
	}, domain.ErrCodeConflict)
	if conflictErr.Details["current_revision"] != proj.Revision {
		t.Fatalf("expected current_revision=%q, got %v", proj.Revision, conflictErr.Details["current_revision"])
	}

	// Agent cannot create ticket directly in "done" -> FORBIDDEN.
	callToolExpectDomainError(t, agent, "create_ticket", map[string]any{
		"actor":   "agent-1",
		"run_id":  "run-a1",
		"project": "demo",
		"title":   "Sneaky ticket",
		"status":  "done",
	}, domain.ErrCodeForbidden)

	// Create dependency ticket and dependent ticket.
	t1 := callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
		"actor":   "harness-1",
		"run_id":  "run-1",
		"project": "demo",
		"title":   "Base task",
		"status":  "ready",
	})
	t2 := callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-1",
		"project":           "demo",
		"title":             "Dependent task",
		"status":            "ready",
		"requires_evidence": true,
		"depends_on":        []string{t1.ID},
	})

	// Agent cannot take t2 while t1 is not done -> PRECONDITION_FAILED.
	callToolExpectDomainError(t, agent, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "demo",
		"ticket_id":         t2.ID,
		"status":            "in_progress",
		"expected_revision": t2.Revision,
	}, domain.ErrCodePreconditionFailed)

	// Agent takes t1, tries to move to review without Worklog -> PRECONDITION_FAILED.
	t1 = callToolJSON[domain.Ticket](t, agent, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "demo",
		"ticket_id":         t1.ID,
		"status":            "in_progress",
		"expected_revision": t1.Revision,
	})
	callToolExpectDomainError(t, agent, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "demo",
		"ticket_id":         t1.ID,
		"status":            "review",
		"expected_revision": t1.Revision,
	}, domain.ErrCodePreconditionFailed)

	// Accepted ADR is immutable -> IMMUTABLE_ENTITY.
	adr := callToolJSON[domain.ADR](t, agent, "create_adr", map[string]any{
		"actor":   "agent-1",
		"run_id":  "run-a1",
		"project": "demo",
		"title":   "Use Go",
		"body":    "## Context\nFast.",
	})
	adr = callToolJSON[domain.ADR](t, harness, "accept_adr", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-1",
		"project":           "demo",
		"adr_id":            adr.ID,
		"expected_revision": adr.Revision,
	})
	callToolExpectDomainError(t, agent, "update_proposed_adr", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "demo",
		"adr_id":            adr.ID,
		"expected_revision": adr.Revision,
		"title":             "Mutate accepted ADR",
	}, domain.ErrCodeImmutableEntity)
}

func TestFullWorkflowAndResources(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)

	// 1. Project lifecycle.
	proj := callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor":          "harness-1",
		"run_id":         "run-h1",
		"id":             "scrolls",
		"prefix":         "SCROLLS",
		"title":          "Scrolls Tracker",
		"workspace_root": env.workspaceDir,
		"body":           "Agent-first tracker.",
	})
	proj = callToolJSON[domain.Project](t, harness, "update_project", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           proj.ID,
		"expected_revision": proj.Revision,
		"title":             "Scrolls Knowledge & Issue Tracker",
	})

	// 2. ADR lifecycle: create -> update_proposed -> accept -> supersede.
	adr1 := callToolJSON[domain.ADR](t, agent, "create_adr", map[string]any{
		"actor":   "agent-1",
		"run_id":  "run-a1",
		"project": "scrolls",
		"title":   "Initial Storage",
		"body":    "## Context\nDraft",
	})
	adr1 = callToolJSON[domain.ADR](t, agent, "update_proposed_adr", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "scrolls",
		"adr_id":            adr1.ID,
		"expected_revision": adr1.Revision,
		"body":              "## Context\nRefined storage decision.",
	})
	adr1 = callToolJSON[domain.ADR](t, harness, "accept_adr", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"adr_id":            adr1.ID,
		"expected_revision": adr1.Revision,
	})
	supRes := callToolJSON[app.SupersedeADRResult](t, harness, "supersede_adr", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"old_adr_id":        adr1.ID,
		"expected_revision": adr1.Revision,
		"title":             "Updated Storage v2",
		"body":              "## Decision\nUse SQLite WAL + FTS5.",
	})
	if supRes.NewADR.ID != "ADR-002" || supRes.OldADR.Status != domain.ADRStatusSuperseded {
		t.Fatalf("unexpected supersede result: %+v", supRes)
	}

	// 3. Docs lifecycle: create (nested + flat) -> replace_body -> update_doc_section -> append_doc -> set_doc_status.
	docArch := callToolJSON[domain.Doc](t, agent, "create_doc", map[string]any{
		"actor":        "agent-1",
		"run_id":       "run-a1",
		"project":      "scrolls",
		"doc_id":       "docs/architecture",
		"title":        "Architecture",
		"tags":         []string{"architecture", "mcp"},
		"related_adrs": []string{supRes.NewADR.ID},
		"body":         "## Overview\nInitial draft.",
	})
	docArch = callToolJSON[domain.Doc](t, agent, "replace_doc_body", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "scrolls",
		"doc_id":            docArch.ID,
		"expected_revision": docArch.Revision,
		"body":              "## Overview\nReplaced overview.\n\n## Transport\nHTTP MCP.",
	})
	docArch = callToolJSON[domain.Doc](t, agent, "update_doc_section", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "scrolls",
		"doc_id":            docArch.ID,
		"expected_revision": docArch.Revision,
		"heading":           "Transport",
		"content":           "Streamable HTTP MCP with Bearer auth.",
	})
	docArch = callToolJSON[domain.Doc](t, agent, "append_doc", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a1",
		"project":           "scrolls",
		"doc_id":            docArch.ID,
		"expected_revision": docArch.Revision,
		"content":           "## Security\nConstant-time Bearer comparison.",
	})
	docArch = callToolJSON[domain.Doc](t, harness, "set_doc_status", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"doc_id":            docArch.ID,
		"expected_revision": docArch.Revision,
		"status":            "active",
	})
	if docArch.Status != domain.DocStatusActive {
		t.Fatalf("expected doc status active, got %s", docArch.Status)
	}

	// Nested doc slug for resource template test.
	_ = callToolJSON[domain.Doc](t, harness, "create_doc", map[string]any{
		"actor":   "harness-1",
		"run_id":  "run-h1",
		"project": "scrolls",
		"doc_id":  "docs/api/contract",
		"title":   "API Contract",
		"status":  "active",
		"body":    "## Endpoints\n/mcp/harness and /mcp/agent",
	})

	// 4. Ticket & artifact lifecycle.
	ticket := callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"title":             "Implement MCP Server",
		"status":            "ready",
		"priority":          "critical",
		"requires_evidence": true,
		"related_adrs":      []string{supRes.NewADR.ID},
		"body":              "## Description\nBuild MCP transport.",
	})
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_fields", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"expected_revision": ticket.Revision,
		"labels":            []string{"backend", "mcp"},
	})
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_body", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h1",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"expected_revision": ticket.Revision,
		"body":              "## Description\nBuild Streamable HTTP MCP transport.",
	})

	// Agent picks up ticket, writes Worklog, collects untracked evidence, moves to review.
	ticket = callToolJSON[domain.Ticket](t, agent, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a2",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"status":            "in_progress",
		"expected_revision": ticket.Revision,
	})
	ticket = callToolJSON[domain.Ticket](t, agent, "append_ticket_worklog", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a2",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"body":              "Implemented /mcp/harness and /mcp/agent endpoints.",
		"expected_revision": ticket.Revision,
	})

	// Create an untracked log file in workspace_root and collect it with mode="move".
	evidencePath := filepath.Join(env.workspaceDir, "mcp_test.log")
	if err := os.WriteFile(evidencePath, []byte("PASS: all MCP tests green\n"), 0o644); err != nil {
		t.Fatalf("write evidence file: %v", err)
	}
	collectRes := callToolJSON[app.CollectTicketArtifactsResult](t, agent, "collect_ticket_artifacts", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a2",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"expected_revision": ticket.Revision,
		"mode":              "move",
		"items": []map[string]any{
			{
				"path":    "mcp_test.log",
				"caption": "MCP test execution log",
				"kind":    "log",
			},
		},
	})
	if len(collectRes.Artifacts) != 1 {
		t.Fatalf("expected 1 collected artifact, got %d", len(collectRes.Artifacts))
	}
	if _, err := os.Stat(evidencePath); !os.IsNotExist(err) {
		t.Fatalf("expected moved file to be removed from workspace_root")
	}

	listArts := callToolJSON[struct {
		Artifacts []domain.ArtifactMeta `json:"artifacts"`
	}](t, agent, "list_ticket_artifacts", map[string]any{
		"project":   "scrolls",
		"ticket_id": ticket.ID,
	})
	if len(listArts.Artifacts) != 1 {
		t.Fatalf("expected 1 listed artifact, got %d", len(listArts.Artifacts))
	}

	ticket = callToolJSON[domain.Ticket](t, agent, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-a2",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"status":            "review",
		"expected_revision": collectRes.Ticket.Revision,
	})
	ticket = callToolJSON[domain.Ticket](t, harness, "update_ticket_status", map[string]any{
		"actor":             "harness-1",
		"run_id":            "run-h2",
		"project":           "scrolls",
		"ticket_id":         ticket.ID,
		"status":            "done",
		"expected_revision": ticket.Revision,
	})
	if ticket.Status != domain.TicketStatusDone {
		t.Fatalf("expected ticket status done, got %s", ticket.Status)
	}

	// 5. Read tools: search, list_entities, get_entity, get_project_context.
	searchRes := callToolJSON[struct {
		Results []sqlite.SearchResult `json:"results"`
	}](t, agent, "search", map[string]any{
		"query":   "Streamable",
		"project": "scrolls",
	})
	if len(searchRes.Results) == 0 {
		t.Fatalf("expected search results for 'Streamable'")
	}

	listRes := callToolJSON[struct {
		Entities []sqlite.EntitySummary `json:"entities"`
	}](t, agent, "list_entities", map[string]any{
		"project": "scrolls",
		"type":    "ticket",
	})
	if len(listRes.Entities) != 1 {
		t.Fatalf("expected 1 ticket from list_entities, got %d", len(listRes.Entities))
	}

	entityRes := callToolJSON[sqlite.EntityDetail](t, agent, "get_entity", map[string]any{
		"uid": "scrolls:ticket:SCROLLS-001",
	})
	if entityRes.UID != "scrolls:ticket:SCROLLS-001" || len(entityRes.Artifacts) != 1 {
		t.Fatalf("unexpected get_entity result: %+v", entityRes)
	}

	projCtx := callToolJSON[sqlite.ProjectContext](t, agent, "get_project_context", map[string]any{
		"project": "scrolls",
	})
	if projCtx.Project.LocalID != "scrolls" {
		t.Fatalf("unexpected project context: %+v", projCtx.Project)
	}

	// 6. MCP Resource Templates and ReadResource via standard MCP client.
	tplRes, err := agent.ListResourceTemplates(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListResourceTemplates: %v", err)
	}
	if len(tplRes.ResourceTemplates) != 7 {
		t.Fatalf("expected 7 resource templates, got %d", len(tplRes.ResourceTemplates))
	}

	resourceCases := []struct {
		uri     string
		wantUID string
	}{
		{
			uri:     "scrolls://projects/scrolls",
			wantUID: "scrolls:project:scrolls",
		},
		{
			uri:     "scrolls://projects/scrolls/tickets/SCROLLS-001",
			wantUID: "scrolls:ticket:SCROLLS-001",
		},
		{
			uri:     "scrolls://projects/scrolls/adr/ADR-002",
			wantUID: "scrolls:adr:ADR-002",
		},
		{
			uri:     "scrolls://projects/scrolls/docs/architecture",
			wantUID: "scrolls:doc:docs/architecture",
		},
		{
			uri:     "scrolls://projects/scrolls/docs/api/contract",
			wantUID: "scrolls:doc:docs/api/contract",
		},
	}

	for _, rc := range resourceCases {
		t.Run("resource_"+rc.wantUID, func(t *testing.T) {
			readRes, err := agent.ReadResource(context.Background(), &sdkmcp.ReadResourceParams{
				URI: rc.uri,
			})
			if err != nil {
				t.Fatalf("ReadResource(%s): %v", rc.uri, err)
			}
			if len(readRes.Contents) != 1 {
				t.Fatalf("ReadResource(%s): expected 1 content item, got %d", rc.uri, len(readRes.Contents))
			}
			var detail sqlite.EntityDetail
			if err := json.Unmarshal([]byte(readRes.Contents[0].Text), &detail); err != nil {
				t.Fatalf("ReadResource(%s) unmarshal: %v", rc.uri, err)
			}
			if detail.UID != rc.wantUID {
				t.Fatalf("ReadResource(%s): expected UID %q, got %q", rc.uri, rc.wantUID, detail.UID)
			}
		})
	}

	file := collectRes.Artifacts[0]
	for _, session := range []*sdkmcp.ClientSession{agent, harness} {
		result, err := session.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: "scrolls://projects/scrolls/artifacts/" + file.ArtifactID})
		if err != nil || len(result.Contents) != 1 {
			t.Fatalf("artifact resource: %+v %v", result, err)
		}
		raw := result.Contents[0].Text
		var detail sqlite.EntityDetail
		if err := json.Unmarshal([]byte(raw), &detail); err != nil || strings.Contains(raw, "blob_path") || strings.Contains(raw, "_artifacts/") ||
			detail.ArtifactFields == nil || detail.OwnerUID != ticket.UID().String() || detail.RelSource != "mcp_test.log" || detail.MimeType != file.MimeType ||
			detail.SizeBytes != file.SizeBytes || detail.SHA256 != file.SHA256 || detail.ContentURL != "/api/v1/artifacts/"+file.ArtifactID+"/content" {
			t.Fatalf("artifact: %s %v", raw, err)
		}
		got := callToolJSON[sqlite.EntityDetail](t, session, "get_entity", map[string]any{"uid": file.UID().String()})
		if got.ArtifactFields == nil || got.UID != file.UID().String() || got.OwnerUID != detail.OwnerUID {
			t.Fatalf("get_entity: %+v", got)
		}
	}

	// Non-existent resource must return an error.
	if _, err := agent.ReadResource(context.Background(), &sdkmcp.ReadResourceParams{
		URI: "scrolls://projects/scrolls/tickets/SCROLLS-999",
	}); err == nil {
		t.Fatalf("expected error reading non-existent resource")
	}
}

func TestMigrationToolsEndToEnd(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)

	type typedDryRunEnvelope[T any] struct {
		DryRun    bool `json:"dry_run"`
		Persisted bool `json:"persisted"`
		Result    T    `json:"result"`
	}

	// 0. DryRun create_project returns explicit {dry_run: true, persisted: false, result: ...} and does NOT create project.
	dryProj := callToolJSON[typedDryRunEnvelope[domain.Project]](t, harness, "create_project", map[string]any{
		"actor":          "migrator",
		"run_id":         "mig-001",
		"id":             "app",
		"prefix":         "APP",
		"title":          "Migrated Local Project",
		"workspace_root": env.workspaceDir,
		"created_at":     "2023-01-15T10:00:00Z",
		"dry_run":        true,
	})
	if !dryProj.DryRun || dryProj.Persisted || dryProj.Result.ID != "app" {
		t.Fatalf("expected explicit dry_run=true persisted=false envelope for create_project, got %+v", dryProj)
	}
	callToolExpectDomainError(t, agent, "get_project_context", map[string]any{"project": "app"}, domain.ErrCodeNotFound)

	_ = callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor":          "migrator",
		"run_id":         "mig-001",
		"id":             "app",
		"prefix":         "APP",
		"title":          "Migrated Local Project",
		"workspace_root": env.workspaceDir,
		"created_at":     "2023-01-15T10:00:00Z",
	})

	// 1. DryRun batch import followed by real batch import and idempotent retry.
	batchArgs := map[string]any{
		"actor":   "migrator",
		"run_id":  "mig-001",
		"project": "app",
		"dry_run": true,
		"adrs": []map[string]any{
			{
				"external_source": "legacy",
				"external_id":     "OLD-ADR-2",
				"title":           "Storage v2",
				"status":          "accepted",
				"supersedes":      "OLD-ADR-1",
				"created_at":      "2024-05-01T12:00:00Z",
			},
			{
				"external_source": "legacy",
				"external_id":     "OLD-ADR-1",
				"title":           "Storage v1",
				"status":          "accepted",
				"created_at":      "2023-05-01T12:00:00Z",
			},
		},
		"docs": []map[string]any{
			{
				"doc_id":          "docs/legacy-design",
				"external_source": "legacy",
				"external_id":     "DOC-DESIGN",
				"title":           "Legacy Design",
				"status":          "deprecated",
				"related_adrs":    []string{"OLD-ADR-2"},
				"body":            "## Overview\nHistorical design.",
				"created_at":      "2023-06-01T00:00:00Z",
			},
		},
		"tickets": []map[string]any{
			{
				"external_source": "legacy",
				"external_id":     "EXT-001",
				"title":           "First launch and local profile",
				"status":          "done",
				"priority":        "high",
				"labels":          []string{"client", "imported"},
				"related_adrs":    []string{"OLD-ADR-2"},
				"created_at":      "2023-07-01T09:00:00Z",
				"updated_at":      "2023-07-03T18:00:00Z",
				"worklog": []map[string]any{
					{
						"timestamp": "2023-07-02T15:00:00Z",
						"actor":     "orig-dev",
						"body":      "Completed profile bootstrap.",
					},
				},
			},
			{
				"external_source": "legacy",
				"external_id":     "UI-042",
				"title":           "Abandoned UI prototype",
				"status":          "canceled",
				"depends_on":      []string{"EXT-001"},
				"created_at":      "2023-08-01T09:00:00Z",
			},
		},
	}

	dryRes := callToolJSON[typedDryRunEnvelope[app.ImportBatchResult]](t, harness, "import_batch", batchArgs)
	if !dryRes.DryRun || dryRes.Persisted || !dryRes.Result.DryRun || dryRes.Result.CreatedCount != 5 {
		t.Fatalf("expected dry_run=true persisted=false batch CreatedCount=5, got %+v", dryRes)
	}

	batchArgs["dry_run"] = false
	commitRes := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", batchArgs)
	if commitRes.CreatedCount != 5 || commitRes.ExistingCount != 0 {
		t.Fatalf("expected commit CreatedCount=5 ExistingCount=0, got %+v", commitRes)
	}

	// Idempotent retry of import_batch returns ExistingCount=5, CreatedCount=0.
	retryRes := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", batchArgs)
	if retryRes.ExistingCount != 5 || retryRes.CreatedCount != 0 {
		t.Fatalf("expected retry ExistingCount=5 CreatedCount=0, got %+v", retryRes)
	}

	// 2. Retroactive link_adr_supersede between two independently created ADRs.
	a3 := callToolJSON[domain.ADR](t, harness, "create_adr", map[string]any{
		"actor":   "migrator",
		"run_id":  "mig-001",
		"project": "app",
		"title":   "Independent ADR A",
		"status":  "accepted",
	})
	a4 := callToolJSON[domain.ADR](t, harness, "create_adr", map[string]any{
		"actor":   "migrator",
		"run_id":  "mig-001",
		"project": "app",
		"title":   "Independent ADR B",
		"status":  "accepted",
	})
	linked := callToolJSON[app.SupersedeADRResult](t, harness, "link_adr_supersede", map[string]any{
		"actor":                 "migrator",
		"run_id":                "mig-001",
		"project":               "app",
		"old_adr_id":            a3.ID,
		"expected_old_revision": a3.Revision,
		"new_adr_id":            a4.ID,
		"expected_new_revision": a4.Revision,
	})
	if linked.OldADR.Status != domain.ADRStatusSuperseded || *linked.NewADR.Supersedes != a3.ID {
		t.Fatalf("unexpected link_adr_supersede result: %+v", linked)
	}

	// 3. Attach historical illustration to an already-accepted ADR via harness (agent is blocked).
	diagramPath := filepath.Join(env.workspaceDir, "adr-diagram.png")
	if err := os.WriteFile(diagramPath, []byte("\x89PNG\r\n\x1a\ndiagram"), 0o644); err != nil {
		t.Fatalf("write diagram: %v", err)
	}
	a4UID := "app:adr:" + a4.ID
	callToolExpectDomainError(t, agent, "collect_entity_artifacts", map[string]any{
		"actor":      "agent-1",
		"run_id":     "run-a1",
		"entity_uid": a4UID,
		"mode":       "copy",
		"items":      []map[string]any{{"path": "adr-diagram.png", "caption": "Diagram"}},
	}, domain.ErrCodeImmutableEntity)

	artRes := callToolJSON[app.CollectEntityArtifactsResult](t, harness, "collect_entity_artifacts", map[string]any{
		"actor":      "migrator",
		"run_id":     "mig-001",
		"entity_uid": a4UID,
		"mode":       "copy",
		"items":      []map[string]any{{"path": "adr-diagram.png", "caption": "Historical ADR diagram"}},
	})
	if len(artRes.Artifacts) != 1 {
		t.Fatalf("expected 1 attached ADR artifact, got %+v", artRes)
	}

	listArts := callToolJSON[struct {
		Artifacts []domain.ArtifactMeta `json:"artifacts"`
	}](t, agent, "list_entity_artifacts", map[string]any{"uid": a4UID})
	if len(listArts.Artifacts) != 1 || listArts.Artifacts[0].ArtifactID != artRes.Artifacts[0].ArtifactID {
		t.Fatalf("unexpected list_entity_artifacts response: %+v", listArts)
	}

	// 4. Filter list_entities by external_id and verify validate_project over MCP.
	filtered := callToolJSON[struct {
		Entities []sqlite.EntitySummary `json:"entities"`
	}](t, agent, "list_entities", map[string]any{
		"project":         "app",
		"external_source": "legacy",
		"external_id":     "EXT-001",
	})
	if len(filtered.Entities) != 1 || filtered.Entities[0].LocalID != "APP-001" {
		t.Fatalf("expected APP-001 for external_id EXT-001, got %+v", filtered.Entities)
	}

	valReport := callToolJSON[app.ProjectValidationReport](t, agent, "validate_project", map[string]any{
		"project": "app",
	})
	if !valReport.Valid || !valReport.RescannedDisk || len(valReport.Issues) != 0 {
		t.Fatalf("expected valid project report from validate_project MCP tool, got %+v", valReport)
	}
}

func TestAliasToolsAndViewResources(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)
	caller := app.Caller{Role: domain.RoleHarness, Actor: "planner", RunID: "record"}
	if _, err := env.svc.CreateProject(t.Context(), app.CreateProjectRequest{Caller: caller, ID: "demo", Prefix: "D", Title: "Demo", WorkspaceRoot: env.workspaceDir}); err != nil {
		t.Fatal(err)
	}
	adr, err := env.svc.CreateADR(t.Context(), app.CreateADRRequest{Caller: caller, ProjectID: "demo", Title: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := env.svc.CreateTicket(t.Context(), app.CreateTicketRequest{Caller: caller, ProjectID: "demo", Title: "Source", Body: "[manual](guide.md) [missing](not-yet.md) `net/http` `docs/future/`"})
	if err != nil {
		t.Fatal(err)
	}
	const uri = "scrolls://projects/demo/views/decisions"
	request := map[string]any{
		"actor": "planner", "run_id": "changes", "project": "demo", "dry_run": true,
		"aliases": []map[string]any{{"raw": "guide.md", "target_uid": adr.UID().String()}, {"raw": "contents.md", "view_uri": uri}},
		"views":   []map[string]any{{"view_id": "decisions", "kind": "registry", "filter": map[string]string{"type": "adr"}}},
	}
	callToolExpectDomainError(t, harness, "register_aliases", request, domain.ErrCodeValidationError)
	request["expected_revision"] = ""
	preview := callToolJSON[struct {
		DryRun    bool                      `json:"dry_run"`
		Persisted bool                      `json:"persisted"`
		Result    app.RegisterAliasesResult `json:"result"`
	}](t, harness, "register_aliases", request)
	if !preview.DryRun || preview.Persisted || len(preview.Result.IncomingLinks) != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	request["dry_run"] = false
	registered := callToolJSON[app.RegisterAliasesResult](t, harness, "register_aliases", request)
	if registered.Revision == "" || registered.Revision != preview.Result.Revision {
		t.Fatalf("revision: %+v", registered)
	}
	counts := callToolJSON[app.ReindexLinksResult](t, harness, "reindex_links", map[string]any{"actor": "planner", "run_id": "rebuild", "project": "demo"})
	if counts.Before != counts.After || counts.After.Errors != 1 || counts.After.Warnings != 1 || counts.After.Info != 1 {
		t.Fatalf("counts: %+v", counts)
	}
	for _, session := range []*sdkmcp.ClientSession{agent, harness} {
		listing := callToolJSON[app.ListAliasesResult](t, session, "list_aliases", map[string]any{"project": "demo", "target_uid": adr.UID().String()})
		if len(listing.Aliases) != 1 || listing.Revision != registered.Revision {
			t.Fatal(listing)
		}
		got := callToolJSON[app.ResolveLinksResult](t, session, "resolve_links", map[string]any{"project": "demo", "source_uid": ticket.UID().String(), "links": []map[string]string{{"raw": "guide.md"}, {"raw": "contents.md"}, {"raw": "not-yet.md"}}})
		if len(got.Results) != 3 || got.Results[0].TargetUID != adr.UID().String() || got.Results[1].CanonicalURI != uri || got.Results[2].Reason != "missing_target" {
			t.Fatal(got)
		}
		detail := callToolJSON[sqlite.EntityDetail](t, session, "get_entity", map[string]any{"project": "demo", "uid": "guide.md"})
		if detail.UID != adr.UID().String() {
			t.Fatal(detail)
		}
		list := callToolJSON[struct {
			Entities []sqlite.EntitySummary `json:"entities"`
		}](t, session, "list_entities", map[string]any{"project": "demo", "query": "guide.md"})
		if len(list.Entities) != 1 || list.Entities[0].MatchedAlias != "guide.md" {
			t.Fatal(list)
		}
		page := callToolJSON[app.DiagnosticPage](t, session, "list_broken_links", map[string]any{"project": "demo", "severity": "error", "reason": "missing_target"})
		if page.Total != 1 || page.Issues[0].SourceUID != ticket.UID().String() {
			t.Fatal(page)
		}
		info := callToolJSON[app.DiagnosticPage](t, session, "list_broken_links", map[string]any{"project": "demo", "severity": "info"})
		if info.Total != 1 || info.Info != 1 || info.Issues[0].RawText != "`net/http`" || info.Issues[0].Broken {
			t.Fatal(info)
		}
		validation := callToolJSON[app.ProjectValidationReport](t, session, "validate_project", map[string]any{"project": "demo", "check_links": false})
		if !validation.Valid || len(validation.SkippedChecks) != 1 {
			t.Fatal(validation)
		}
		contents, err := session.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: uri})
		if err != nil || len(contents.Contents) != 1 {
			t.Fatalf("view resource: %+v %v", contents, err)
		}
		var view sqlite.ViewDetail
		if err := json.Unmarshal([]byte(contents.Contents[0].Text), &view); err != nil || !slices.Equal(view.UIDs, []string{adr.UID().String()}) {
			t.Fatalf("members: %+v %v", view, err)
		}
	}
}

func TestRetirementTools(t *testing.T) {
	env := newMCPTestEnv(t)
	h := env.connectClient(t, PathHarness, testHarnessToken)
	a := env.connectClient(t, PathAgent, testAgentToken)
	for _, name := range []string{"rebind_artifacts", "retire_docs", "get_retired_doc", "rollback_retired_docs"} {
		callToolExpectDomainError(t, a, name, map[string]any{}, domain.ErrCodeForbidden)
	}
	p := callToolJSON[domain.Project](t, h, "create_project", map[string]any{"actor": "h", "run_id": "setup", "id": "demo", "prefix": "DEMO", "title": "Demo", "workspace_root": env.workspaceDir})
	batch := callToolJSON[app.ImportBatchResult](t, h, "import_batch", map[string]any{
		"actor": "h", "run_id": "import", "project": p.ID, "docs": []map[string]any{{"doc_id": "docs/old", "title": "Old", "tags": []string{"reference"}, "external_source": "repo", "external_id": "navigation/old"}},
		"tickets": []map[string]any{{"title": "Target"}},
	})
	doc := batch.Docs[0]
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "item.txt"), []byte("file"), 0644); err != nil {
		t.Fatal(err)
	}
	files := callToolJSON[app.CollectEntityArtifactsResult](t, h, "collect_entity_artifacts", map[string]any{"actor": "h", "run_id": "file", "entity_uid": doc.UID().String(), "expected_revision": doc.Revision, "mode": "copy", "items": []map[string]any{{"path": "item.txt"}}})
	id := files.Artifacts[0].ArtifactID
	move := map[string]any{"actor": "h", "run_id": "move", "project": p.ID, "owner_uid": doc.UID().String(), "new_owner_uid": p.UID().String(), "expected_revision": doc.Revision, "expected_owner_revision": p.Revision, "artifact_ids": []string{id}, "dry_run": true}
	check := callToolJSON[struct {
		Result app.OperationResult `json:"result"`
	}](t, h, "rebind_artifacts", move)
	move["dry_run"] = false
	moved := callToolJSON[app.OperationResult](t, h, "rebind_artifacts", move)
	if moved.State != "applied" || moved.OperationID != check.Result.OperationID {
		t.Fatal(moved)
	}
	listing := callToolJSON[struct {
		Artifacts []domain.ArtifactMeta `json:"artifacts"`
	}](t, a, "list_entity_artifacts", map[string]any{"uid": p.UID().String()})
	if len(listing.Artifacts) != 1 || listing.Artifacts[0].ArtifactID != id {
		t.Fatal(listing)
	}
	args := map[string]any{"actor": "h", "run_id": "retire", "project": p.ID, "dry_run": true, "docs": []map[string]any{{"doc_uid": doc.UID().String(), "expected_revision": doc.Revision, "target_uid": batch.Tickets[0].UID().String()}}}
	plan := callToolJSON[struct {
		Result app.RetireDocsResult `json:"result"`
	}](t, h, "retire_docs", args)
	if plan.Result.Partial || plan.Result.PlanChecksum == "" {
		t.Fatal(plan)
	}
	args["dry_run"] = false
	callToolExpectDomainError(t, h, "retire_docs", args, domain.ErrCodeValidationError)
	args["expected_aliases_revision"] = plan.Result.AliasesRevision
	args["expected_plan_checksum"] = plan.Result.PlanChecksum
	result := callToolJSON[app.RetireDocsResult](t, h, "retire_docs", args)
	if result.State != "applied" {
		t.Fatal(result)
	}
	resource, err := a.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: plan.Result.Docs[0].OldURI})
	if err != nil || len(resource.Contents) != 1 {
		t.Fatalf("resource: %v %v", resource, err)
	}
	var target sqlite.EntityDetail
	if err = json.Unmarshal([]byte(resource.Contents[0].Text), &target); err != nil || target.UID != batch.Tickets[0].UID().String() {
		t.Fatalf("target: %+v %v", target, err)
	}
	args = map[string]any{"actor": "h", "run_id": "undo", "operation_id": result.OperationID}
	restored := callToolJSON[app.RollbackRetiredDocsResult](t, h, "rollback_retired_docs", args)
	if restored.State != "rolled_back" || restored.Documents[doc.UID().String()] != doc.Revision {
		t.Fatal(restored)
	}
}

func TestCollectArtifactsBatch(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)
	project := callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor": "migrator", "run_id": "setup", "id": "demo", "prefix": "DEMO", "title": "Demo", "workspace_root": env.workspaceDir,
	})
	file := filepath.Join(env.workspaceDir, "source.txt")
	if err := os.WriteFile(file, []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.gitChecker.tracked["source.txt"] = true
	large := filepath.Join(env.workspaceDir, "large.bin")
	if err := os.WriteFile(large, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, 10*1024*1024+1); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{
		"actor": "migrator", "run_id": "evidence", "project": project.ID, "dry_run": true,
		"groups": []map[string]any{{
			"entity_uid": project.UID().String(), "expected_revision": project.Revision,
			"items": []map[string]any{
				{"path": "source.txt"}, {"path": "source.txt", "sha256": strings.Repeat("b", 64)},
				{"path": "large.bin"}, {"path": "missing"}, {"path": "ignored", "exclude_reason": "generated"},
			},
		}},
	}
	callToolExpectDomainError(t, agent, "collect_artifacts_batch", args, domain.ErrCodeForbidden)
	preview := callToolJSON[struct {
		DryRun    bool                            `json:"dry_run"`
		Persisted bool                            `json:"persisted"`
		Result    app.CollectArtifactsBatchResult `json:"result"`
	}](t, harness, "collect_artifacts_batch", args)
	if !preview.DryRun || preview.Persisted || preview.Result.PlannedCount != 1 || preview.Result.CopiedCount != 0 {
		t.Fatalf("preview: %+v", preview)
	}
	args["dry_run"] = false
	out := callToolJSON[app.CollectArtifactsBatchResult](t, harness, "collect_artifacts_batch", args)
	if out.Complete || out.Mode != "copy" || out.CopiedCount != 1 || out.SkippedCount != 1 || out.RunID != "evidence" {
		t.Fatalf("report: %+v", out)
	}
	for i, want := range []string{"copied", "hash_mismatch", "size_exceeded", "missing_file", "skipped_excluded"} {
		if item := out.Groups[0].Items[i]; item.Result != want || item.EntityUID != project.UID().String() || item.Path == "" {
			t.Fatalf("want %s: %+v", want, item)
		}
	}
	if size := out.Groups[0].Items[2].SizeBytes; size == nil || *size != 10*1024*1024+1 {
		t.Fatalf("size: %v", size)
	}
	args["mode"] = "move"
	blocked := callToolJSON[app.CollectArtifactsBatchResult](t, harness, "collect_artifacts_batch", args)
	if f := blocked.Groups[0].Items[0]; f.Result != "tracked_git_file_cannot_be_moved" || f.Error == nil || f.Error.Code != domain.ErrCodePreconditionFailed {
		t.Fatalf("move: %+v", f)
	}
	if raw, err := os.ReadFile(file); err != nil || string(raw) != "text" {
		t.Fatalf("source: %q, %v", raw, err)
	}
}

func TestImportBatchEpicAndAliases(t *testing.T) {
	env := newMCPTestEnv(t)
	harness := env.connectClient(t, PathHarness, testHarnessToken)
	agent := env.connectClient(t, PathAgent, testAgentToken)
	callToolJSON[domain.Project](t, harness, "create_project", map[string]any{"actor": "migration-test", "run_id": "setup", "id": "demo", "prefix": "DEMO", "title": "Demo", "workspace_root": env.workspaceDir})
	args := map[string]any{
		"project": "demo", "actor": "migration-test", "run_id": "demo-import-01", "dry_run": true,
		"epics":   []map[string]any{{"ref": "mobile", "external_source": "legacy", "external_id": "mobile-a1", "title": "Demo A1", "status": "planned", "related_adr_refs": []string{"decision"}}},
		"adrs":    []map[string]any{{"ref": "decision", "external_source": "legacy", "external_id": "android-decision", "source_path": "docs/decisions/android-client.md", "aliases": []string{"docs/decisions/android-client"}, "title": "Android"}},
		"tickets": []map[string]any{{"ref": "link-device", "external_source": "legacy", "external_id": "AND-001", "source_path": "docs/tickets/android/AND-001.md", "epic_ref": "mobile", "title": "Link device", "body": "See [decision](../../decisions/android-client.md)."}},
	}
	callToolExpectDomainError(t, agent, "import_batch", args, domain.ErrCodeForbidden)
	preview := callToolJSON[struct {
		DryRun    bool                  `json:"dry_run"`
		Persisted bool                  `json:"persisted"`
		Result    app.ImportBatchResult `json:"result"`
	}](t, harness, "import_batch", args)
	if !preview.DryRun || preview.Persisted || preview.Result.CreatedCount != 3 || preview.Result.LinkSummary.Resolved != 3 || preview.Result.LinkSummary.Unresolved != 0 || preview.Result.PlanID == "" {
		t.Fatalf("preview: %+v", preview)
	}
	args["dry_run"] = false
	args["plan_id"] = preview.Result.PlanID
	saved := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", args)
	if saved.Epics[0].RelatedADRs[0] != saved.IDMap["decision"] || *saved.Tickets[0].EpicID != saved.IDMap["mobile"] || !saved.Mappings[0].StatusDefaulted || saved.AliasesRevision == "" {
		t.Fatalf("saved: %+v", saved)
	}
	retry := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", args)
	if retry.ExistingCount != 3 || retry.CreatedCount != 0 {
		t.Fatalf("retry: %+v", retry)
	}
	uid := saved.Tickets[0].UID().String()
	extra := map[string]any{"project": "demo", "actor": "migration-test", "run_id": "extra", "expected_aliases_revision": saved.AliasesRevision,
		"bindings":    []map[string]any{{"uid": uid, "expected_revision": saved.Tickets[0].Revision, "aliases": []string{"archive/pair"}}},
		"assignments": []map[string]any{{"ticket_uid": uid, "expected_revision": saved.Tickets[0].Revision, "epic_id": nil}},
	}
	updated := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", extra)
	if updated.Tickets[0].EpicID != nil || updated.AliasesRevision == saved.AliasesRevision {
		t.Fatalf("binding: %+v", updated)
	}
	receipt := callToolJSON[app.ImportBatchResult](t, harness, "import_batch", map[string]any{"project": "demo", "actor": "migration-test", "run_id": "extra", "lookup_run": true})
	if receipt.Mappings[0].UID != uid || receipt.Mappings[0].Revision != updated.Tickets[0].Revision {
		t.Fatalf("receipt: %+v", receipt)
	}
}
