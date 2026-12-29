package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/lockmgr"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// Caller identifies the authenticated actor executing a mutating operation.
type Caller struct {
	Role  domain.Role `json:"role"`
	Actor string      `json:"actor"`
	RunID string      `json:"run_id"`
}

// Validate verifies that the caller carries an interactive role, non-empty actor, and non-empty run_id.
func (c Caller) Validate() error {
	if !c.Role.IsActorRole() {
		return domain.NewForbiddenError(c.Role, "mutate", fmt.Sprintf("role %q is not permitted to perform mutations", c.Role))
	}
	if strings.TrimSpace(c.Actor) == "" {
		return domain.NewValidationError("actor", "empty", "actor must not be empty")
	}
	if strings.TrimSpace(c.RunID) == "" {
		return domain.NewValidationError("run_id", "empty", "run_id must not be empty")
	}
	return nil
}

// Config holds the dependencies required to construct an AppService.
type Config struct {
	Repo     *fsrepo.Repository
	Vault    *artifacts.Vault
	DB       *sqlite.DB
	Indexer  *sqlite.Indexer
	Locks    *lockmgr.Manager
	AuditLog *audit.Logger
	Events   *audit.EventBus
	Logger   *slog.Logger
	NowFunc  func() time.Time
}

// AppService coordinates locking, domain policy checks, atomic Markdown/Artifact storage,
// SQLite index updates (with dirty-queue fallback), append-only audit logging, and SSE publishing.
type AppService struct {
	importKey [32]byte

	repo     *fsrepo.Repository
	vault    *artifacts.Vault
	db       *sqlite.DB
	indexer  *sqlite.Indexer
	locks    *lockmgr.Manager
	auditLog *audit.Logger
	events   *audit.EventBus
	logger   *slog.Logger
	nowFunc  func() time.Time
}

// NewService constructs a new AppService from cfg.
func NewService(cfg Config) (*AppService, error) {
	if cfg.Repo == nil {
		return nil, domain.NewValidationError("repo", "nil", "fsrepo repository must not be nil")
	}
	if cfg.Vault == nil {
		return nil, domain.NewValidationError("vault", "nil", "artifact vault must not be nil")
	}
	if cfg.DB == nil {
		return nil, domain.NewValidationError("db", "nil", "sqlite db must not be nil")
	}
	if cfg.Indexer == nil {
		return nil, domain.NewValidationError("indexer", "nil", "sqlite indexer must not be nil")
	}
	if cfg.AuditLog == nil {
		return nil, domain.NewValidationError("audit_log", "nil", "audit logger must not be nil")
	}

	locks := cfg.Locks
	if locks == nil {
		locks = lockmgr.New()
	}
	events := cfg.Events
	if events == nil {
		events = audit.NewEventBus(0)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFunc := cfg.NowFunc
	if nowFunc == nil {
		nowFunc = func() time.Time { return time.Now().UTC() }
	}

	var importKey [32]byte
	rand.Read(importKey[:])
	return &AppService{
		importKey: importKey,

		repo:     cfg.Repo,
		vault:    cfg.Vault,
		db:       cfg.DB,
		indexer:  cfg.Indexer,
		locks:    locks,
		auditLog: cfg.AuditLog,
		events:   events,
		logger:   logger,
		nowFunc:  nowFunc,
	}, nil
}

// Events returns the EventBus used for broadcasting real-time SSE events.
func (s *AppService) Events() *audit.EventBus {
	return s.events
}

// now returns the current UTC timestamp from the configured clock.
func (s *AppService) now() time.Time {
	return s.nowFunc().UTC()
}

// The caller holds the project lock until the mutation is complete.
func (s *AppService) projectForMutation(caller Caller, project string, action domain.Action) (*domain.Project, error) {
	return s.projectForWrite(caller, project, action, domain.ProjectMaintenanceOptions{})
}

func (s *AppService) projectForWrite(caller Caller, project string, action domain.Action, opts domain.ProjectMaintenanceOptions) (*domain.Project, error) {
	if err := caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(caller.Role, action); err != nil {
		return nil, err
	}
	proj, _, err := s.repo.ReadProject(project)
	if err != nil {
		return nil, err
	}
	if proj.ID != project {
		return nil, domain.NewValidationError("project_id", "id_path_mismatch", "project does not match its path")
	}
	if err := domain.CheckProjectMaintenanceAllowed(*proj, caller.Role, action, opts); err != nil {
		return nil, err
	}
	return proj, nil
}

func addMaintenanceDetails(details map[string]any, opts domain.ProjectMaintenanceOptions, uids []string) {
	slices.Sort(uids)
	details["maintenance"] = true
	details["maintenance_reason"] = opts.Reason
	details["project_revision"] = opts.ExpectedProjectRevision
	details["project_status"] = domain.ProjectStatusArchived
	details["affected_uids"] = slices.Compact(slices.DeleteFunc(uids, func(uid string) bool { return uid == "" }))
}

// checkRevision enforces optimistic locking by comparing expectedRevision against currentRevision.
func checkRevision(entityUID, expectedRevision, currentRevision string) error {
	if strings.TrimSpace(expectedRevision) == "" {
		return domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if currentRevision != expectedRevision {
		return domain.NewConflictError(entityUID, currentRevision, fmt.Sprintf("revision conflict for %s", entityUID))
	}
	return nil
}

// resolveCreateTimestamps validates optional historical created_at and updated_at overrides.
// Only RoleHarness may supply custom timestamps; RoleAgent receives FORBIDDEN.
func resolveCreateTimestamps(role domain.Role, defaultNow time.Time, createdAt, updatedAt *time.Time) (time.Time, time.Time, error) {
	if createdAt == nil && updatedAt == nil {
		utc := defaultNow.UTC()
		return utc, utc, nil
	}
	if role != domain.RoleHarness {
		return time.Time{}, time.Time{}, domain.NewForbiddenError(
			role,
			"custom_timestamps",
			"only harness may specify custom created_at or updated_at timestamps",
		)
	}
	if createdAt != nil && createdAt.IsZero() {
		return time.Time{}, time.Time{}, domain.NewValidationError("created_at", "empty", "created_at must not be zero")
	}
	if updatedAt != nil && updatedAt.IsZero() {
		return time.Time{}, time.Time{}, domain.NewValidationError("updated_at", "empty", "updated_at must not be zero")
	}

	var c, u time.Time
	switch {
	case createdAt != nil && updatedAt != nil:
		c = createdAt.UTC()
		u = updatedAt.UTC()
	case createdAt != nil:
		c = createdAt.UTC()
		u = c
	default:
		u = updatedAt.UTC()
		c = u
	}
	if u.Before(c) {
		return time.Time{}, time.Time{}, domain.NewValidationError(
			"updated_at",
			"before_created_at",
			"updated_at must not be earlier than created_at",
		)
	}
	return c, u, nil
}

// indexArtifactsOnlyOrMarkDirty persists collected artifact metadata into SQLite without modifying
// the owning entity's Markdown row (used for ADR and Doc attachments).
func (s *AppService) indexArtifactsOnlyOrMarkDirty(
	ctx context.Context,
	collected []domain.ArtifactMeta,
	manifestRel string,
	currentRevision string,
) error {
	if err := s.indexer.IndexCollected(ctx, nil, collected); err != nil {
		s.indexer.MarkDirty(manifestRel)
		s.logger.Warn("sqlite artifact upsert failed; marked manifest dirty for background retry",
			slog.String("manifest", manifestRel),
			slog.String("error", err.Error()),
		)
		return domain.NewIndexDirtyError(currentRevision, fmt.Sprintf("artifacts saved to disk, but index update failed: %v", err))
	}
	return nil
}

// buildEntityRecordFromDisk reads the freshly written file at relPath and builds its SQLite EntityRecord.
func (s *AppService) buildEntityRecordFromDisk(relPath, projectPrefix string) (sqlite.EntityRecord, error) {
	absPath, err := s.repo.ResolvePath(relPath)
	if err != nil {
		return sqlite.EntityRecord{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return sqlite.EntityRecord{}, fmt.Errorf("stat %q: %w", relPath, err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return sqlite.EntityRecord{}, fmt.Errorf("read %q: %w", relPath, err)
	}
	rec, _, err := sqlite.BuildEntityRecord(relPath, data, info.ModTime().UnixNano(), projectPrefix)
	if err != nil {
		return sqlite.EntityRecord{}, err
	}
	return rec, nil
}

// indexEntitiesOrMarkDirty persists records into SQLite in a single transaction.
// If the SQLite update fails after disk writes have already succeeded, affected paths are
// enqueued into the Indexer's dirty queue and an INDEX_DIRTY DomainError is returned.
func (s *AppService) indexEntitiesOrMarkDirty(ctx context.Context, records []sqlite.EntityRecord, dirtyPaths []string, newRevision string) error {
	if err := s.db.UpsertEntitiesTx(ctx, records); err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		s.logger.Warn("sqlite entity upsert failed; marked dirty for background retry",
			slog.String("error", err.Error()),
			slog.String("new_revision", newRevision),
		)
		return domain.NewIndexDirtyError(newRevision, fmt.Sprintf("file saved to disk, but index update failed: %v", err))
	}
	return nil
}

// indexEntityWithArtifactsOrMarkDirty persists an entity and its collected artifacts in one SQLite transaction.
// On failure, both the entity file and the artifact manifest are marked dirty and INDEX_DIRTY is returned.
func (s *AppService) indexEntityWithArtifactsOrMarkDirty(
	ctx context.Context,
	record sqlite.EntityRecord,
	collected []domain.ArtifactMeta,
	dirtyPaths []string,
	newRevision string,
) error {
	if err := s.indexer.IndexCollected(ctx, &record, collected); err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		s.logger.Warn("sqlite entity+artifacts upsert failed; marked dirty for background retry",
			slog.String("error", err.Error()),
			slog.String("new_revision", newRevision),
		)
		return domain.NewIndexDirtyError(newRevision, fmt.Sprintf("files saved to disk, but index update failed: %v", err))
	}
	return nil
}

// recordAudit logs an audit event to _audit/events.jsonl and mirrors it to SQLite.
// If mirroring to SQLite fails after the JSONL write succeeds, the audit file is marked dirty
// so background recovery replays it later.
func (s *AppService) recordAudit(ctx context.Context, ev domain.AuditEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = s.now()
	}
	if _, err := s.auditLog.Log(ctx, ev); err != nil {
		s.indexer.MarkDirty(path.Join(fsrepo.DirAudit, audit.FileEvents))
		s.logger.Warn("audit log write or sqlite mirror failed",
			slog.String("action", ev.Action),
			slog.String("entity_uid", ev.EntityUID),
			slog.String("error", err.Error()),
		)
	}
}

// publishEvent broadcasts an SSE event to subscribers if an EventBus is configured.
func (s *AppService) publishEvent(ev audit.Event) {
	if s.events == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = s.now()
	}
	s.events.Publish(ev)
}

// loadProjectDependsOnGraph loads all depends_on edges for a project from SQLite.
func (s *AppService) loadProjectDependsOnGraph(ctx context.Context, projectID string) (map[string][]string, error) {
	const q = `
SELECT l.source_uid, l.target_uid
FROM entity_links l
INNER JOIN entities e ON e.uid = l.source_uid
WHERE e.project_id = ? AND l.link_type = ?;
`
	rows, err := s.db.SQL().QueryContext(ctx, q, projectID, string(domain.LinkTypeDependsOn))
	if err != nil {
		return nil, fmt.Errorf("load depends_on graph for %q: %w", projectID, err)
	}
	defer rows.Close()

	graph := make(map[string][]string)
	for rows.Next() {
		var src, dst string
		if err := rows.Scan(&src, &dst); err != nil {
			return nil, fmt.Errorf("scan depends_on edge: %w", err)
		}
		graph[src] = append(graph[src], dst)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate depends_on graph: %w", err)
	}
	return graph, nil
}

// ensureTxHelper keeps database/sql imported cleanly if extended by sibling files.
var _ = (*sql.Tx)(nil)
