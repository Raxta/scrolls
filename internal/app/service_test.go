package app

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/lockmgr"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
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

type testEnv struct {
	dataDir      string
	workspaceDir string
	repo         *fsrepo.Repository
	vault        *artifacts.Vault
	gitChecker   *fakeGitChecker
	db           *sqlite.DB
	indexer      *sqlite.Indexer
	locks        *lockmgr.Manager
	auditLog     *audit.Logger
	events       *audit.EventBus
	svc          *AppService
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	workspaceDir := filepath.Join(t.TempDir(), "workspace")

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

	locks := lockmgr.New()

	var clockMu sync.Mutex
	baseTime := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	nowFunc := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		baseTime = baseTime.Add(time.Second)
		return baseTime
	}

	svc, err := NewService(Config{
		Repo:     repo,
		Vault:    vault,
		DB:       db,
		Indexer:  indexer,
		Locks:    locks,
		AuditLog: auditLog,
		Events:   events,
		NowFunc:  nowFunc,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	return &testEnv{
		dataDir:      dataDir,
		workspaceDir: workspaceDir,
		repo:         repo,
		vault:        vault,
		gitChecker:   gitChecker,
		db:           db,
		indexer:      indexer,
		locks:        locks,
		auditLog:     auditLog,
		events:       events,
		svc:          svc,
	}
}

func harnessCaller() Caller {
	return Caller{
		Role:  domain.RoleHarness,
		Actor: "harness-1",
		RunID: "run_harness_1",
	}
}

func agentCaller() Caller {
	return Caller{
		Role:  domain.RoleAgent,
		Actor: "agent-coder-1",
		RunID: "run_agent_1",
	}
}

func assertDomainErrorCode(t *testing.T, err error, want domain.ErrorCode) *domain.DomainError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected DomainError %s, got nil", want)
	}
	de, ok := domain.AsDomainError(err)
	if !ok {
		t.Fatalf("expected DomainError %s, got %T: %v", want, err, err)
	}
	if de.Code != want {
		t.Fatalf("expected DomainError code %s, got %s (%s)", want, de.Code, de.Message)
	}
	return de
}

func TestFullReindexRefreshesEpicCounter(t *testing.T) {
	env := newTestEnv(t)
	project := createDefaultProject(t, env)
	// A damaged file added outside the service must still reserve its number.
	if err := env.repo.WriteFileAtomic("projects/scrolls/epics/EPIC-042.md", []byte("broken: [")); err != nil {
		t.Fatal(err)
	}
	if got := env.repo.CurrentEpicSeq(project.ID); got != 0 {
		t.Fatalf("counter before reindex = %d, want 0", got)
	}
	if _, err := env.svc.FullReindex(t.Context(), harnessCaller()); err != nil {
		t.Fatal(err)
	}
	if id, err := env.repo.NextEpicID(project.ID); err != nil || id != "EPIC-043" {
		t.Fatalf("NextEpicID after reindex = %q, %v", id, err)
	}
}

func TestProjectLifecycleAndQueries(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	sub, unsub := env.events.Subscribe()
	defer unsub()

	// Agent cannot create a project.
	_, err := env.svc.CreateProject(ctx, CreateProjectRequest{
		Caller: agentCaller(),
		ID:     "alpha",
		Prefix: "ALPHA",
		Title:  "Alpha Project",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness creates a project.
	proj, err := env.svc.CreateProject(ctx, CreateProjectRequest{
		Caller:        harnessCaller(),
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls Tracker",
		WorkspaceRoot: env.workspaceDir,
		Body:          "Agent-first local issue tracker.",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if proj.Status != domain.ProjectStatusActive {
		t.Fatalf("expected status active, got %s", proj.Status)
	}
	if proj.Revision == "" {
		t.Fatalf("expected non-empty revision")
	}

	ev := <-sub
	if ev.Type != audit.EventEntityCreated || ev.EntityUID != "scrolls:project:scrolls" {
		t.Fatalf("unexpected SSE event: %+v", ev)
	}

	// Duplicate project creation returns CONFLICT with current_revision.
	_, err = env.svc.CreateProject(ctx, CreateProjectRequest{
		Caller: harnessCaller(),
		ID:     "scrolls",
		Prefix: "SCROLLS",
		Title:  "Duplicate",
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != proj.Revision {
		t.Fatalf("expected current_revision %q, got %v", proj.Revision, de.Details["current_revision"])
	}

	// UpdateProject updates workspace_root, title, and body.
	newTitle := "Scrolls Issue Tracker"
	newWS := filepath.Join(env.workspaceDir, "repo")
	newBody := "Updated architecture overview with FTS5 search."
	updated, err := env.svc.UpdateProject(ctx, UpdateProjectRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ExpectedRevision: proj.Revision,
		Title:            &newTitle,
		WorkspaceRoot:    &newWS,
		Body:             &newBody,
	})
	if err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	if updated.Title != newTitle || updated.WorkspaceRoot != newWS || updated.Body != newBody {
		t.Fatalf("unexpected updated project: %+v", updated)
	}
	if updated.Revision == proj.Revision {
		t.Fatalf("expected revision to change after UpdateProject")
	}

	ev = <-sub
	if ev.Type != audit.EventEntityUpdated {
		t.Fatalf("expected entity.updated, got %s", ev.Type)
	}

	// Stale revision on UpdateProject returns CONFLICT.
	_, err = env.svc.UpdateProject(ctx, UpdateProjectRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ExpectedRevision: proj.Revision,
		Title:            &newTitle,
	})
	de = assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != updated.Revision {
		t.Fatalf("expected current_revision %q, got %v", updated.Revision, de.Details["current_revision"])
	}

	// Queries: Search, ListEntities, GetEntity, GetProjectContext.
	searchRes, err := env.svc.Search(ctx, sqlite.SearchOptions{Query: "FTS5", Project: "scrolls"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(searchRes) != 1 || searchRes[0].UID != "scrolls:project:scrolls" {
		t.Fatalf("unexpected search results: %+v", searchRes)
	}

	listRes, err := env.svc.ListEntities(ctx, sqlite.ListEntitiesOptions{Project: "scrolls", Type: domain.EntityTypeProject})
	if err != nil {
		t.Fatalf("ListEntities: %v", err)
	}
	if len(listRes) != 1 || listRes[0].Title != newTitle {
		t.Fatalf("unexpected ListEntities: %+v", listRes)
	}

	entityDetail, err := env.svc.GetEntity(ctx, "scrolls:project:scrolls")
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if entityDetail.Revision != updated.Revision || entityDetail.BodyMD != newBody {
		t.Fatalf("unexpected GetEntity: %+v", entityDetail)
	}

	projCtx, err := env.svc.GetProjectContext(ctx, "scrolls")
	if err != nil {
		t.Fatalf("GetProjectContext: %v", err)
	}
	if projCtx.Project.UID != "scrolls:project:scrolls" {
		t.Fatalf("unexpected GetProjectContext: %+v", projCtx)
	}

	// SetProjectStatus: active -> paused -> archived -> active.
	paused, err := env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		Status:           domain.ProjectStatusPaused,
		ExpectedRevision: updated.Revision,
	})
	if err != nil {
		t.Fatalf("SetProjectStatus(paused): %v", err)
	}
	if paused.Status != domain.ProjectStatusPaused {
		t.Fatalf("expected paused, got %s", paused.Status)
	}

	// Agent cannot create tickets in a paused project.
	_, err = env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		Title:     "Blocked while paused",
	})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)

	// Archive project: harness cannot update fields while archived, but can unarchive via SetProjectStatus.
	archived, err := env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		Status:           domain.ProjectStatusArchived,
		ExpectedRevision: paused.Revision,
	})
	if err != nil {
		t.Fatalf("SetProjectStatus(archived): %v", err)
	}

	_, err = env.svc.UpdateProject(ctx, UpdateProjectRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ExpectedRevision: archived.Revision,
		Title:            &newTitle,
	})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)

	reactivated, err := env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		Status:           domain.ProjectStatusActive,
		ExpectedRevision: archived.Revision,
	})
	if err != nil {
		t.Fatalf("SetProjectStatus(active): %v", err)
	}
	if reactivated.Status != domain.ProjectStatusActive {
		t.Fatalf("expected active, got %s", reactivated.Status)
	}

	// Audit log contains all project mutations.
	auditEvents, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: "scrolls:project:scrolls"})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(auditEvents) != 5 {
		t.Fatalf("expected 5 audit events for project, got %d", len(auditEvents))
	}
}

func TestDirtyIndexFallbackOnSQLiteFailure(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	// Close SQLite before CreateProject to simulate an index write failure after disk write.
	if err := env.db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	proj, err := env.svc.CreateProject(ctx, CreateProjectRequest{
		Caller: harnessCaller(),
		ID:     "dirtyproj",
		Prefix: "DIRTY",
		Title:  "Dirty Fallback Project",
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if proj == nil || proj.Revision == "" {
		t.Fatalf("expected saved project with revision on INDEX_DIRTY")
	}
	if de.Details["disk_saved"] != true || de.Details["new_revision"] != proj.Revision {
		t.Fatalf("unexpected INDEX_DIRTY details: %+v", de.Details)
	}
	if env.indexer.DirtyCount() == 0 {
		t.Fatalf("expected indexer dirty queue to contain failed path")
	}

	// Verify file actually exists on disk.
	onDisk, _, readErr := env.repo.ReadProject("dirtyproj")
	if readErr != nil {
		t.Fatalf("expected project.md on disk after INDEX_DIRTY: %v", readErr)
	}
	if onDisk.Revision != proj.Revision {
		t.Fatalf("disk revision mismatch: %q vs %q", onDisk.Revision, proj.Revision)
	}
}
