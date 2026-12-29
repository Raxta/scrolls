package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

const (
	defaultDirtyRetryInterval = 2 * time.Second
	auditReplayBatchSize      = 500
	maxParseWorkers           = 16
)

// IndexerOption customizes Indexer behavior.
type IndexerOption func(*Indexer)

// WithLogger sets the structured logger used by Indexer and its background worker.
func WithLogger(logger *slog.Logger) IndexerOption {
	return func(idx *Indexer) {
		if logger != nil {
			idx.logger = logger
		}
	}
}

// WithDirtyRetryInterval configures how often the dirty worker retries failed paths.
func WithDirtyRetryInterval(d time.Duration) IndexerOption {
	return func(idx *Indexer) {
		if d > 0 {
			idx.dirtyRetryInterval = d
		}
	}
}

// WithNowFunc overrides the clock used for detected_at timestamps (primarily for testing).
func WithNowFunc(fn func() time.Time) IndexerOption {
	return func(idx *Indexer) {
		if fn != nil {
			idx.nowFunc = fn
		}
	}
}

// SyncResult summarizes the outcome of SyncOnStartup or FullReindex.
type SyncResult struct {
	Indexed             int           `json:"indexed"`
	SkippedUnchanged    int           `json:"skipped_unchanged"`
	Deleted             int           `json:"deleted"`
	ArtifactsIndexed    int           `json:"artifacts_indexed"`
	AuditEventsReplayed int           `json:"audit_events_replayed"`
	ValidationErrors    int           `json:"validation_errors"`
	Duration            time.Duration `json:"duration"`
}

// ValidationIssue describes a single validation problem found by Indexer.Validate.
type ValidationIssue struct {
	PathHint     string   `json:"path_hint,omitempty"`
	SourceUID    string   `json:"source_uid,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	CanonicalURI string   `json:"canonical_uri,omitempty"`
	ResolvedBy   string   `json:"resolved_by,omitempty"`
	Broken       bool     `json:"broken,omitempty"`
	LookupKey    string   `json:"-"`
	Ordinal      int      `json:"ordinal,omitempty"`
	Category     string   `json:"category"`
	FilePath     string   `json:"file_path,omitempty"`
	UID          string   `json:"uid,omitempty"`
	VersionID    string   `json:"version_id,omitempty"`
	Code         string   `json:"error_code"`
	Message      string   `json:"message"`
	Severity     string   `json:"severity"`
	TargetUID    string   `json:"target_uid,omitempty"`
	LinkType     string   `json:"link_type,omitempty"`
	LinkKind     string   `json:"link_kind,omitempty"`
	Section      string   `json:"section,omitempty"`
	WorklogIndex int      `json:"worklog_idx"`
	Line         int      `json:"line,omitempty"`
	Column       int      `json:"col,omitempty"`
	RawText      string   `json:"raw_text,omitempty"`
	Fragment     string   `json:"fragment,omitempty"`
	Candidates   []string `json:"candidates,omitempty"`
	Cycle        []string `json:"cycle,omitempty"`
}

// ValidationReport aggregates index counts and all detected validation issues.
type ValidationReport struct {
	TotalEntities    int               `json:"total_entities"`
	TotalArtifacts   int               `json:"total_artifacts"`
	TotalAuditEvents int               `json:"total_audit_events"`
	Issues           []ValidationIssue `json:"issues"`
}

// Valid ignores optional path hints. Existing issues without severity are errors.
func (r *ValidationReport) Valid() bool {
	if r == nil {
		return false
	}
	for _, issue := range r.Issues {
		if issue.Severity != "warning" && issue.Severity != "info" {
			return false
		}
	}
	return true
}

// Indexer synchronizes the on-disk Scrolls data directory (projects/**/*.md,
// _artifacts/*/*/manifest.jsonl, _audit/events.jsonl) with the SQLite index
// and manages background recovery for dirty file paths.
type Indexer struct {
	db         *DB
	dataDirAbs string
	vault      *artifacts.Vault
	repo       *fsrepo.Repository
	logger     *slog.Logger

	dirtyRetryInterval time.Duration
	nowFunc            func() time.Time
	readFile           func(string) ([]byte, error)

	syncMu sync.RWMutex

	dirtyMu  sync.Mutex
	dirty    map[string]uint64
	dirtySeq uint64
	dirtyCh  chan struct{}

	workerMu     sync.Mutex
	workerCancel context.CancelFunc
	workerWG     sync.WaitGroup
}

// NewIndexer constructs an Indexer bound to db and dataDir.
func NewIndexer(db *DB, dataDir string, opts ...IndexerOption) (*Indexer, error) {
	if db == nil {
		return nil, domain.NewValidationError("db", "nil", "sqlite database must not be nil")
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, domain.NewValidationError("data_dir", "empty", "data_dir must not be empty")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute data_dir %q: %w", dataDir, err)
	}
	abs = filepath.Clean(abs)

	vault, err := artifacts.NewVault(abs, 0)
	if err != nil {
		return nil, err
	}

	repo, err := fsrepo.New(abs)
	if err != nil {
		return nil, err
	}
	idx := &Indexer{
		repo:               repo,
		db:                 db,
		dataDirAbs:         abs,
		vault:              vault,
		logger:             slog.Default(),
		dirtyRetryInterval: defaultDirtyRetryInterval,
		nowFunc:            func() time.Time { return time.Now().UTC() },
		readFile:           os.ReadFile,
		dirty:              make(map[string]uint64),
		dirtyCh:            make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(idx)
		}
	}
	return idx, nil
}

// SyncOnStartup performs incremental reconciliation between disk and SQLite.
// Files whose mtime_ns matches the stored value are not re-read from disk;
// new and modified files are reindexed, and files removed from disk are deleted from SQLite.
func (idx *Indexer) SyncOnStartup(ctx context.Context) (SyncResult, error) {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	if err := idx.repo.RecoverOperations(); err != nil {
		return SyncResult{}, err
	}

	start := time.Now()
	now := idx.nowFunc().UTC()

	existingMtimes, err := idx.loadExistingIndexState(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	diskFiles, err := idx.discoverMarkdownFiles(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	seenPaths := make(map[string]struct{}, len(diskFiles))
	var toParse []diskMDFile
	var skipped int
	for _, df := range diskFiles {
		seenPaths[df.relPath] = struct{}{}
		if prevMtime, ok := existingMtimes[df.relPath]; ok && prevMtime == df.mtimeNs {
			skipped++
			continue
		}
		toParse = append(toParse, df)
	}

	// Detect files removed from disk.
	var toDeletePaths []string
	for fp := range existingMtimes {
		if _, ok := seenPaths[fp]; !ok {
			toDeletePaths = append(toDeletePaths, fp)
		}
	}
	sort.Strings(toDeletePaths)

	// Short IDs are resolved after all targets are indexed, independent of parse order.
	toUpsert, valErrors, invalidPaths, err := idx.parseFilesParallel(ctx, toParse, existingMtimes, now)
	if err != nil {
		return SyncResult{}, err
	}
	registries, err := idx.scanAliases(ctx, now, valErrors)
	if err != nil {
		return SyncResult{}, err
	}
	objects, artifactErrs, err := idx.scanAllArtifacts(ctx, now)
	if err != nil {
		return SyncResult{}, err
	}
	for fp, ve := range artifactErrs {
		valErrors[fp] = ve
	}

	// Resolve links only after installing every target in the same transaction.
	allDeletePaths := append(toDeletePaths, invalidPaths...)
	err = idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		if err := deleteEntitiesByFilePathsInTx(ctx, tx, allDeletePaths); err != nil {
			return err
		}
		if err := putEntitiesInTx(ctx, tx, toUpsert); err != nil {
			return err
		}
		return replaceGraphInTx(ctx, tx, registries, objects, valErrors, now)
	})
	if err != nil {
		return SyncResult{}, err
	}

	// Incrementally replay _audit/events.jsonl into audit_events.
	replayed, auditErrs, err := idx.replayAuditEvents(ctx, now)
	if err != nil {
		return SyncResult{}, err
	}
	if len(auditErrs) > 0 {
		for _, ve := range auditErrs {
			valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
			if upsertErr := idx.db.UpsertValidationError(ctx, valErrors[ve.FilePath]); upsertErr != nil {
				return SyncResult{}, upsertErr
			}
		}
	}

	return SyncResult{
		Indexed:             len(toUpsert),
		SkippedUnchanged:    skipped,
		Deleted:             len(toDeletePaths),
		ArtifactsIndexed:    len(objects.valid),
		AuditEventsReplayed: replayed,
		ValidationErrors:    len(valErrors),
		Duration:            time.Since(start),
	}, nil
}

// FullReindex completely rebuilds entities, tags, links, FTS5, ticket_artifacts,
// validation_errors, and audit_events from disk.
func (idx *Indexer) FullReindex(ctx context.Context) (SyncResult, error) {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	// In-memory scans are read-only previews and must never replay a journal.
	if idx.db.Path() != ":memory:" {
		if err := idx.repo.RecoverOperations(); err != nil {
			return SyncResult{}, err
		}
	}
	res, err := idx.fullReindex(ctx)
	if err == nil && idx.db.Path() != ":memory:" {
		// Recovery and the full rebuild above covered every pending batch.
		idx.dirtyMu.Lock()
		for file := range idx.dirty {
			if strings.HasSuffix(file, "/"+fsrepo.DirDocVersions+"/pending.json") {
				delete(idx.dirty, file)
			}
		}
		idx.dirtyMu.Unlock()
	}
	return res, err
}

// BeginDocRead keeps multi-query reads and disk scans on one side of a
// publication. Acquire project locks first, if needed. Never nest read locks.
func (idx *Indexer) BeginDocRead() (func(), error) {
	idx.syncMu.RLock()
	if err := idx.CheckDocIndex(); err != nil {
		idx.syncMu.RUnlock()
		return nil, err
	}
	return idx.syncMu.RUnlock, nil
}

// A pending operation is retried as a unit. Cross-project links can change,
// so a stale index cannot serve even a query scoped to another project.
func (idx *Indexer) CheckDocIndex() error {
	idx.dirtyMu.Lock()
	defer idx.dirtyMu.Unlock()
	for file := range idx.dirty {
		if strings.HasSuffix(file, "/"+fsrepo.DirDocVersions+"/pending.json") {
			return domain.NewPreconditionFailedError("index_pending", nil, "document recovery or indexing is pending")
		}
	}
	return nil
}

// Publication updates the changed rows in the working graph. A dirty source,
// alias or attachment could still refer to a removed target in that graph.
func (idx *Indexer) CheckPublicationGraph() error {
	idx.dirtyMu.Lock()
	defer idx.dirtyMu.Unlock()
	for file := range idx.dirty {
		if file != path.Join(fsrepo.DirAudit, "events.jsonl") {
			return domain.NewPreconditionFailedError("index_pending", nil, "wait for pending link sources and targets to be indexed before publishing")
		}
	}
	return nil
}

// ApplyDocWrite keeps journal recovery and scans out of a pending write.
func (idx *Indexer) ApplyDocWrite(persist func() error) error {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	return persist()
}

// ApplyRetirement keeps the dirty worker and administrative rebuilds out of
// the interval between replacing the first manifest and switching aliases.
func (idx *Indexer) ApplyRetirement(ctx context.Context, persist func() error) error {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()
	if err := persist(); err != nil {
		return err
	}
	_, err := idx.fullReindex(ctx)
	return err
}

func (idx *Indexer) fullReindex(ctx context.Context) (SyncResult, error) {
	start := time.Now()
	now := idx.nowFunc().UTC()

	diskFiles, err := idx.discoverMarkdownFiles(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	records, valErrors, _, err := idx.parseFilesParallel(ctx, diskFiles, nil, now)
	if err != nil {
		return SyncResult{}, err
	}
	registries, err := idx.scanAliases(ctx, now, valErrors)
	if err != nil {
		return SyncResult{}, err
	}
	objects, artifactErrs, err := idx.scanAllArtifacts(ctx, now)
	if err != nil {
		return SyncResult{}, err
	}
	for fp, ve := range artifactErrs {
		valErrors[fp] = ve
	}

	// Rebuild the derived index in a single transaction.
	err = idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		clearStmts := []string{
			`DELETE FROM entities_fts;`,
			`DELETE FROM entity_tags;`,
			`DELETE FROM entity_links;`,
			`DELETE FROM entities;`,
			`DELETE FROM validation_errors;`,
			`DELETE FROM audit_events;`,
		}
		for _, stmt := range clearStmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("clear table (%s): %w", stmt, err)
			}
		}

		if err := bulkInsertEntitiesInTx(ctx, tx, records); err != nil {
			return err
		}
		return replaceGraphInTx(ctx, tx, registries, objects, valErrors, now)
	})
	if err != nil {
		return SyncResult{}, err
	}

	// Replay all audit events from _audit/events.jsonl.
	replayed, auditErrs, err := idx.replayAuditEvents(ctx, now)
	if err != nil {
		return SyncResult{}, err
	}
	if len(auditErrs) > 0 {
		for _, ve := range auditErrs {
			valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
			if upsertErr := idx.db.UpsertValidationError(ctx, valErrors[ve.FilePath]); upsertErr != nil {
				return SyncResult{}, upsertErr
			}
		}
	}

	return SyncResult{
		Indexed:             len(records),
		SkippedUnchanged:    0,
		Deleted:             0,
		ArtifactsIndexed:    len(objects.valid),
		AuditEventsReplayed: replayed,
		ValidationErrors:    len(valErrors),
		Duration:            time.Since(start),
	}, nil
}

// MarkDirty enqueues a relative file path for asynchronous background reindexing
// and wakes up the dirty worker if running.
func (idx *Indexer) MarkDirty(relPath string) {
	norm := normalizeRelPath(relPath)
	if norm == "" {
		return
	}

	idx.dirtyMu.Lock()
	idx.dirtySeq++
	idx.dirty[norm] = idx.dirtySeq
	idx.dirtyMu.Unlock()

	select {
	case idx.dirtyCh <- struct{}{}:
	default:
	}
}

// DirtyCount returns the number of file paths currently queued for reindexing.
func (idx *Indexer) DirtyCount() int {
	idx.dirtyMu.Lock()
	defer idx.dirtyMu.Unlock()
	return len(idx.dirty)
}

// CheckEpicIndex prevents decisions based on stale membership or dependencies
// while a previous disk write is waiting for index recovery.
func (idx *Indexer) CheckEpicIndex(project string) error {
	idx.dirtyMu.Lock()
	defer idx.dirtyMu.Unlock()
	for file := range idx.dirty {
		spec, err := parseEntityPath(file)
		if err == nil && spec.project == project && (spec.entityType == domain.EntityTypeEpic || spec.entityType == domain.EntityTypeTicket) {
			return domain.NewPreconditionFailedError("index_pending", nil, "ticket or epic indexing is pending")
		}
	}
	return nil
}

// StartDirtyWorker launches the background dirty-file recovery goroutine.
// Calling StartDirtyWorker when already running is a no-op.
// Call StopDirtyWorker or cancel ctx to stop it cleanly.
func (idx *Indexer) StartDirtyWorker(ctx context.Context) {
	idx.workerMu.Lock()
	defer idx.workerMu.Unlock()

	if idx.workerCancel != nil {
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	idx.workerCancel = cancel
	idx.workerWG.Add(1)

	go func() {
		defer idx.workerWG.Done()
		idx.runDirtyLoop(workerCtx)
	}()
}

// StopDirtyWorker stops the background dirty worker and waits for it to exit.
func (idx *Indexer) StopDirtyWorker() {
	idx.workerMu.Lock()
	cancel := idx.workerCancel
	idx.workerCancel = nil
	idx.workerMu.Unlock()

	if cancel != nil {
		cancel()
	}
	idx.workerWG.Wait()
}

func (idx *Indexer) runDirtyLoop(ctx context.Context) {
	ticker := time.NewTicker(idx.dirtyRetryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-idx.dirtyCh:
			if err := idx.ProcessDirty(ctx); err != nil && ctx.Err() == nil {
				idx.logger.Warn("dirty reindex batch failed, will retry", slog.String("error", err.Error()))
			}
		case <-ticker.C:
			if idx.DirtyCount() > 0 {
				if err := idx.ProcessDirty(ctx); err != nil && ctx.Err() == nil {
					idx.logger.Warn("dirty retry tick failed", slog.String("error", err.Error()))
				}
			}
		}
	}
}

// ProcessDirty processes all currently queued dirty paths once.
// Successfully reindexed paths are removed from the queue; paths that fail with
// transient errors remain queued for subsequent retries.
func (idx *Indexer) ProcessDirty(ctx context.Context) error {
	idx.dirtyMu.Lock()
	if len(idx.dirty) == 0 {
		idx.dirtyMu.Unlock()
		return nil
	}
	snapshot := make(map[string]uint64, len(idx.dirty))
	paths := make([]string, 0, len(idx.dirty))
	for p, gen := range idx.dirty {
		snapshot[p] = gen
		paths = append(paths, p)
	}
	idx.dirtyMu.Unlock()

	sort.Strings(paths)

	var errs []error
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := idx.ReindexFile(ctx, p); err != nil {
			errs = append(errs, fmt.Errorf("reindex dirty path %q: %w", p, err))
			continue
		}

		// Remove from dirty map only if it wasn't re-marked concurrently while processing.
		idx.dirtyMu.Lock()
		if curGen, ok := idx.dirty[p]; ok && curGen == snapshot[p] {
			delete(idx.dirty, p)
		}
		idx.dirtyMu.Unlock()
	}

	return errors.Join(errs...)
}

// ReindexFile reconciles a single relative file path under --data-dir with SQLite.
// Supports entity Markdown files, project alias registries, artifact manifests
// (_artifacts/*/*/manifest.jsonl), and the audit log (_audit/events.jsonl).
func (idx *Indexer) ReindexFile(ctx context.Context, relPath string) error {
	idx.syncMu.Lock()
	defer idx.syncMu.Unlock()

	norm := normalizeRelPath(relPath)
	if norm == "" {
		return domain.NewValidationError("file_path", "empty", "file path must not be empty")
	}

	now := idx.nowFunc().UTC()

	// Audit log file.
	if norm == path.Join(fsrepo.DirAudit, "events.jsonl") {
		_, auditErrs, err := idx.replayAuditEvents(ctx, now)
		if err != nil {
			return err
		}
		if len(auditErrs) == 0 {
			return idx.db.DeleteValidationError(ctx, norm)
		}
		for _, ve := range auditErrs {
			if err := idx.db.UpsertValidationError(ctx, ve); err != nil {
				return err
			}
		}
		return nil
	}

	// Artifact manifest file.
	if strings.HasPrefix(norm, artifacts.DirArtifacts+"/") && path.Base(norm) == artifacts.FileManifest {
		return idx.reindexArtifactManifest(ctx, norm, now)
	}

	parts := strings.Split(norm, "/")
	if len(parts) >= 3 && parts[0] == fsrepo.DirProjects {
		if parts[2] == fsrepo.DirDocVersions {
			if norm == fsrepo.PendingDocPath(parts[1]) && idx.db.Path() != ":memory:" {
				if err := idx.repo.RecoverDocChanges(parts[1]); err != nil {
					return err
				}
				_, err := idx.fullReindex(ctx)
				return err
			}
			return nil
		}
		if parts[2] == "_retired" {
			if len(parts) == 5 && parts[4] == "operation.json" {
				if err := idx.repo.RecoverOperations(); err != nil {
					return err
				}
				_, err := idx.fullReindex(ctx)
				return err
			}
			return nil
		}
		if len(parts) == 3 && parts[2] == "aliases.yaml" {
			if err := domain.ValidateProjectSlug(parts[1]); err != nil {
				return err
			}
			return idx.reindexAliases(ctx, parts[1], norm, now)
		}
	}

	// Entity markdown file under projects/.
	if strings.HasPrefix(norm, fsrepo.DirProjects+"/") && strings.HasSuffix(norm, ".md") {
		return idx.reindexMarkdownFile(ctx, norm, now)
	}

	return nil
}

func (idx *Indexer) reindexMarkdownFile(ctx context.Context, relPath string, now time.Time) error {
	absPath := filepath.Join(idx.dataDirAbs, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if errors.Is(err, os.ErrNotExist) {
		return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
			if err := deleteEntitiesByFilePathsInTx(ctx, tx, []string{relPath}); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors WHERE file_path = ?;`, relPath); err != nil {
				return fmt.Errorf("delete validation error %q: %w", relPath, err)
			}
			if err := resolveLinksInTx(ctx, tx); err != nil {
				return err
			}
			return refreshADRSymmetryErrorsInTx(ctx, tx, now)
		})
	}
	if err != nil {
		return fmt.Errorf("stat %q: %w", relPath, err)
	}

	df := diskMDFile{
		relPath: relPath,
		absPath: absPath,
		mtimeNs: info.ModTime().UnixNano(),
	}

	rec, vErr, ioErr := idx.parseEntityFile(df)
	if ioErr != nil {
		return ioErr
	}

	return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		if vErr != nil {
			vErr.DetectedAt = now
			if err := deleteEntitiesByFilePathsInTx(ctx, tx, []string{relPath}); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO validation_errors (file_path, error_code, message, detected_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_path) DO UPDATE SET
	error_code = excluded.error_code,
	message = excluded.message,
	detected_at = excluded.detected_at;
`, vErr.FilePath, vErr.ErrorCode, vErr.Message, formatTime(vErr.DetectedAt)); err != nil {
				return fmt.Errorf("upsert validation error %q: %w", relPath, err)
			}
			if err := resolveLinksInTx(ctx, tx); err != nil {
				return err
			}
			return refreshADRSymmetryErrorsInTx(ctx, tx, now)
		}

		if err := UpsertEntitiesInTx(ctx, tx, []EntityRecord{rec}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors WHERE file_path = ?;`, relPath); err != nil {
			return fmt.Errorf("clear validation error %q: %w", relPath, err)
		}
		return refreshADRSymmetryErrorsInTx(ctx, tx, now)
	})
}

func (idx *Indexer) reindexArtifactManifest(ctx context.Context, relManifestPath string, now time.Time) error {
	objects, artifactErrs, err := idx.scanAllArtifacts(ctx, now)
	if err != nil {
		return err
	}

	return idx.db.WithTx(ctx, func(tx *sql.Tx) error {
		if err := replaceArtifactsInTx(ctx, tx, objects); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors WHERE file_path LIKE ?;`, artifacts.DirArtifacts+"/%"); err != nil {
			return fmt.Errorf("clear artifact validation errors: %w", err)
		}
		for _, ve := range artifactErrs {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO validation_errors (file_path, error_code, message, detected_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_path) DO UPDATE SET
	error_code = excluded.error_code,
	message = excluded.message,
	detected_at = excluded.detected_at;
`, ve.FilePath, ve.ErrorCode, ve.Message, formatTime(ve.DetectedAt)); err != nil {
				return fmt.Errorf("upsert artifact validation error %q: %w", ve.FilePath, err)
			}
		}
		return resolveLinksInTx(ctx, tx)
	})
}

// Validate inspects the indexed state in SQLite for:
//   - all recorded validation_errors (invalid YAML, ID/path mismatches, missing artifact blobs,
//     asymmetric ADR supersedes/superseded_by, corrupt JSONL manifests/audit),
//   - cycles in depends_on links (via domain.ValidateDependenciesDAG),
//   - all internal link occurrences and alias targets.
//
// Call FullReindex or SyncOnStartup before Validate to ensure SQLite reflects disk.
func (idx *Indexer) Validate(ctx context.Context) (*ValidationReport, error) {
	return idx.validate(ctx, "")
}

func (idx *Indexer) validate(ctx context.Context, historyProject string) (*ValidationReport, error) {
	stats, err := idx.db.GetHealthStats(ctx)
	if err != nil {
		return nil, err
	}

	report := &ValidationReport{
		TotalEntities:    stats.TotalEntities,
		TotalArtifacts:   stats.TotalArtifacts,
		TotalAuditEvents: stats.TotalAuditEvents,
		Issues:           make([]ValidationIssue, 0, len(stats.ValidationErrors)),
	}

	// 1. Include all recorded validation_errors.
	for _, ve := range stats.ValidationErrors {
		code := ve.ErrorCode
		if code == "missing_artifact_blob" {
			code = "missing_blob"
		}
		report.Issues = append(report.Issues, ValidationIssue{
			Category: categorizeValidationError(ve),
			FilePath: ve.FilePath,
			Code:     code,
			Message:  ve.Message,
		})
	}

	// 2. Check depends_on DAG for cycles.
	depGraph, err := idx.loadDependsOnGraph(ctx)
	if err != nil {
		return nil, err
	}
	for {
		cycleErr := domain.ValidateDependenciesDAG(depGraph)
		if cycleErr == nil {
			break
		}
		derr, ok := domain.AsDomainError(cycleErr)
		if !ok {
			return nil, cycleErr
		}
		cycle, _ := derr.Details["cycle"].([]string)
		if len(cycle) < 2 {
			return nil, cycleErr
		}
		report.Issues = append(report.Issues, ValidationIssue{
			Category: "dependency_cycle",
			Code:     "dependency_cycle",
			Message:  cycleErr.Error(),
			Cycle:    cycle,
		})
		// The domain check returns one cycle. Remove its closing edge from
		// this snapshot so it cannot hide cycles in other projects.
		src, dst := cycle[len(cycle)-2], cycle[len(cycle)-1]
		depGraph[src] = slices.DeleteFunc(depGraph[src], func(uid string) bool { return uid == dst })
	}

	// 3. Check each occurrence, including broken fragments on existing entities.
	brokenLinks, err := idx.findBrokenLinks(ctx)
	if err != nil {
		return nil, err
	}
	report.Issues = append(report.Issues, brokenLinks...)

	// 4. Check duplicate (project_id, type, external_source, external_id) across entities.
	dupExternal, err := idx.findDuplicateExternalRefs(ctx)
	if err != nil {
		return nil, err
	}
	report.Issues = append(report.Issues, dupExternal...)
	// Snapshots are deliberately absent from SQLite. Check their current bytes on disk.
	err = idx.repo.CheckDocVersions(ctx, historyProject, func(uid, versionID, rel string, err error) {
		code, message := classifyValidationError(err)
		report.Issues = append(report.Issues, ValidationIssue{
			Category: "doc_history", FilePath: rel, UID: uid, VersionID: versionID, Code: code, Message: message,
		})
	})
	if err != nil {
		return nil, err
	}
	for i := range report.Issues {
		if report.Issues[i].Severity == "" {
			report.Issues[i].Severity = "error"
		}
		if report.Issues[i].Section != "worklog" {
			report.Issues[i].WorklogIndex = -1
		}
	}

	// Sort issues deterministically for stable CLI output and tests.
	sort.SliceStable(report.Issues, func(i, j int) bool {
		a, b := report.Issues[i], report.Issues[j]
		if a.Severity != b.Severity {
			return a.Severity == "error" || b.Severity == "info"
		}
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		if a.FilePath != b.FilePath {
			return a.FilePath < b.FilePath
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.SourceUID != "" && b.SourceUID != "" {
			return a.Ordinal < b.Ordinal
		}
		return a.Message < b.Message
	})

	return report, nil
}

// ValidateProject runs Validate and scopes entity/artifact/audit counters and validation issues
// to a specific projectID (or returns the full workspace report when projectID is empty).
func (idx *Indexer) ValidateProject(ctx context.Context, projectID string) (*ValidationReport, error) {
	projectID = strings.TrimSpace(projectID)
	full, err := idx.validate(ctx, projectID)
	if err != nil || projectID == "" {
		return full, err
	}

	scoped := &ValidationReport{
		Issues: make([]ValidationIssue, 0),
	}
	if err := idx.db.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities WHERE project_id = ?;`, projectID).Scan(&scoped.TotalEntities); err != nil {
		return nil, fmt.Errorf("count project entities %q: %w", projectID, err)
	}
	if err := idx.db.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM ticket_artifacts WHERE project_id = ?;`, projectID).Scan(&scoped.TotalArtifacts); err != nil {
		return nil, fmt.Errorf("count project artifacts %q: %w", projectID, err)
	}
	if err := idx.db.sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events WHERE entity_uid LIKE ? OR entity_uid = ?;`, projectID+":%", projectID).Scan(&scoped.TotalAuditEvents); err != nil {
		return nil, fmt.Errorf("count project audit events %q: %w", projectID, err)
	}

	projMDPrefix := fsrepo.DirProjects + "/" + projectID + "/"
	artPrefix := artifacts.DirArtifacts + "/" + projectID + "/"
	uidPrefix := projectID + ":"

	for _, iss := range full.Issues {
		switch {
		case strings.HasPrefix(iss.UID, uidPrefix):
			scoped.Issues = append(scoped.Issues, iss)
		case strings.HasPrefix(iss.FilePath, projMDPrefix) || strings.HasPrefix(iss.FilePath, artPrefix):
			scoped.Issues = append(scoped.Issues, iss)
		case slices.ContainsFunc(iss.Cycle, func(uid string) bool { return strings.HasPrefix(uid, uidPrefix) }):
			scoped.Issues = append(scoped.Issues, iss)
		}
	}
	return scoped, nil
}

// BuildEntityRecord parses raw Markdown bytes for an entity at relPath, validates that
// its declared type, project, and id match relPath, and builds a normalized EntityRecord
// with frontmatter JSON, tags, headings and unresolved links. The prefix argument
// is retained for callers. External IDs need not share the local ticket prefix.
func BuildEntityRecord(relPath string, data []byte, mtimeNs int64, _ string) (EntityRecord, string, error) {
	normPath := normalizeRelPath(relPath)
	spec, err := parseEntityPath(normPath)
	if err != nil {
		return EntityRecord{}, "", err
	}

	var parsed any
	switch spec.entityType {
	case domain.EntityTypeProject:
		parsed, err = markdown.ParseProject(data)
	case domain.EntityTypeTicket:
		parsed, err = markdown.ParseTicket(data)
	case domain.EntityTypeEpic:
		parsed, err = markdown.ParseEpic(data)
	case domain.EntityTypeADR:
		parsed, err = markdown.ParseADR(data)
	case domain.EntityTypeDoc:
		parsed, err = markdown.ParseDoc(data)
	default:
		return EntityRecord{}, "", domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unsupported entity type %q", spec.entityType))
	}
	if err != nil {
		// Normalize type_mismatch into id_path_mismatch so path/type conflicts are reported consistently.
		if derr, ok := domain.AsDomainError(err); ok && derr.Details["reason"] == "type_mismatch" {
			return EntityRecord{}, "", domain.NewValidationError("type", "id_path_mismatch", derr.Message)
		}
		return EntityRecord{}, "", err
	}

	fm, body, err := markdown.SplitFrontmatter(data)
	if err != nil {
		return EntityRecord{}, "", err
	}
	var (
		rec        EntityRecord
		prefix     string
		sourcePath *string
	)

	switch e := parsed.(type) {
	case *domain.Project:
		if e.ID != spec.localID || e.ID != spec.project {
			return EntityRecord{}, "", domain.NewValidationError(
				"id",
				"id_path_mismatch",
				fmt.Sprintf("project file %q has id %q, expected %q", normPath, e.ID, spec.localID),
			)
		}
		prefix = e.Prefix
		fmJSON, err := marshalFrontmatterJSON(map[string]any{
			"type":           string(domain.EntityTypeProject),
			"id":             e.ID,
			"prefix":         e.Prefix,
			"title":          e.Title,
			"status":         string(e.Status),
			"workspace_root": e.WorkspaceRoot,
			"created_at":     e.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at":     e.UpdatedAt.UTC().Format(time.RFC3339),
		})
		if err != nil {
			return EntityRecord{}, "", err
		}
		uid := e.UID().String()
		rec = EntityRecord{
			UID:             uid,
			ProjectID:       e.ID,
			Type:            domain.EntityTypeProject,
			LocalID:         e.ID,
			Title:           e.Title,
			Status:          string(e.Status),
			FilePath:        normPath,
			Revision:        e.Revision,
			MtimeNs:         mtimeNs,
			FrontmatterJSON: fmJSON,
			BodyMD:          e.Body,
			CreatedAt:       e.CreatedAt,
			UpdatedAt:       e.UpdatedAt,
		}

	case *domain.Ticket:
		sourcePath = e.SourcePath
		if e.Project != spec.project || e.ID != spec.localID {
			return EntityRecord{}, "", domain.NewValidationError(
				"id",
				"id_path_mismatch",
				fmt.Sprintf("ticket file %q has project=%q id=%q, expected project=%q id=%q", normPath, e.Project, e.ID, spec.project, spec.localID),
			)
		}
		fmMap := map[string]any{
			"type":              string(domain.EntityTypeTicket),
			"id":                e.ID,
			"project":           e.Project,
			"title":             e.Title,
			"status":            string(e.Status),
			"priority":          string(e.Priority),
			"assignee":          e.Assignee,
			"requires_evidence": e.RequiresEvidence,
			"labels":            e.Labels,
			"depends_on":        e.DependsOn,
			"related_adrs":      e.RelatedADRs,
			"created_at":        e.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at":        e.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if e.EpicID != nil {
			fmMap["epic_id"] = *e.EpicID
		}
		if len(e.Commits) > 0 {
			fmMap["commits"] = e.Commits
			fmMap["verification"] = e.VerificationSummary()
		}
		if len(e.Verifications) > 0 {
			fmMap["verifications"] = e.Verifications
		}
		var extSrc, extID string
		if e.ExternalSource != nil && e.ExternalID != nil {
			extSrc = *e.ExternalSource
			extID = *e.ExternalID
			fmMap["external_source"] = extSrc
			fmMap["external_id"] = extID
		}
		if e.SourcePath != nil {
			fmMap["source_path"] = *e.SourcePath
		}
		fmJSON, err := marshalFrontmatterJSON(fmMap)
		if err != nil {
			return EntityRecord{}, "", err
		}
		uid := e.UID().String()
		assignee := ""
		if e.Assignee != nil {
			assignee = *e.Assignee
		}
		rec = EntityRecord{
			UID:              uid,
			ProjectID:        e.Project,
			Type:             domain.EntityTypeTicket,
			LocalID:          e.ID,
			Title:            e.Title,
			Status:           string(e.Status),
			Priority:         string(e.Priority),
			Assignee:         assignee,
			RequiresEvidence: e.RequiresEvidence,
			ExternalSource:   extSrc,
			ExternalID:       extID,
			FilePath:         normPath,
			Revision:         e.Revision,
			MtimeNs:          mtimeNs,
			FrontmatterJSON:  fmJSON,
			// Reassembling the Worklog would change original line numbers and spacing.
			BodyMD:    body,
			CreatedAt: e.CreatedAt,
			UpdatedAt: e.UpdatedAt,
			Tags:      e.Labels,
		}

	case *domain.Epic:
		sourcePath = e.SourcePath
		if e.Project != spec.project || e.ID != spec.localID {
			return EntityRecord{}, "", domain.NewValidationError("id", "id_path_mismatch",
				fmt.Sprintf("epic file %q has project=%q id=%q, expected project=%q id=%q", normPath, e.Project, e.ID, spec.project, spec.localID))
		}
		rec = EntityRecord{
			UID: e.UID().String(), ProjectID: e.Project, Type: domain.EntityTypeEpic, LocalID: e.ID,
			Title: e.Title, Status: string(e.Status), FilePath: normPath, Revision: e.Revision,
			MtimeNs: mtimeNs, BodyMD: e.Body, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
		}
		fields := map[string]any{
			"type": rec.Type, "id": e.ID, "project": e.Project, "title": e.Title, "status": e.Status,
			"depends_on": e.DependsOn, "related_docs": e.RelatedDocs, "related_adrs": e.RelatedADRs,
			"created_at": e.CreatedAt, "updated_at": e.UpdatedAt,
		}
		if e.ExternalSource != nil && e.ExternalID != nil {
			rec.ExternalSource, rec.ExternalID = *e.ExternalSource, *e.ExternalID
			fields["external_source"], fields["external_id"] = rec.ExternalSource, rec.ExternalID
		}
		if sourcePath != nil {
			fields["source_path"] = *sourcePath
		}
		rec.FrontmatterJSON, err = marshalFrontmatterJSON(fields)
		if err != nil {
			return EntityRecord{}, "", err
		}

	case *domain.ADR:
		sourcePath = e.SourcePath
		if e.Project != spec.project || e.ID != spec.localID {
			return EntityRecord{}, "", domain.NewValidationError(
				"id",
				"id_path_mismatch",
				fmt.Sprintf("ADR file %q has project=%q id=%q, expected project=%q id=%q", normPath, e.Project, e.ID, spec.project, spec.localID),
			)
		}
		fmMap := map[string]any{
			"type":          string(domain.EntityTypeADR),
			"id":            e.ID,
			"project":       e.Project,
			"title":         e.Title,
			"status":        string(e.Status),
			"supersedes":    e.Supersedes,
			"superseded_by": e.SupersededBy,
			"created_at":    e.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at":    e.UpdatedAt.UTC().Format(time.RFC3339),
		}
		var extSrc, extID string
		if e.ExternalSource != nil && e.ExternalID != nil {
			extSrc = *e.ExternalSource
			extID = *e.ExternalID
			fmMap["external_source"] = extSrc
			fmMap["external_id"] = extID
		}
		if e.SourcePath != nil {
			fmMap["source_path"] = *e.SourcePath
		}
		fmJSON, err := marshalFrontmatterJSON(fmMap)
		if err != nil {
			return EntityRecord{}, "", err
		}
		uid := e.UID().String()
		rec = EntityRecord{
			UID:             uid,
			ProjectID:       e.Project,
			Type:            domain.EntityTypeADR,
			LocalID:         e.ID,
			Title:           e.Title,
			Status:          string(e.Status),
			ExternalSource:  extSrc,
			ExternalID:      extID,
			FilePath:        normPath,
			Revision:        e.Revision,
			MtimeNs:         mtimeNs,
			FrontmatterJSON: fmJSON,
			BodyMD:          e.Body,
			CreatedAt:       e.CreatedAt,
			UpdatedAt:       e.UpdatedAt,
		}

	case *domain.Doc:
		sourcePath = e.SourcePath
		if e.Project != spec.project || e.ID != spec.localID {
			return EntityRecord{}, "", domain.NewValidationError(
				"id",
				"id_path_mismatch",
				fmt.Sprintf("doc file %q has project=%q id=%q, expected project=%q id=%q", normPath, e.Project, e.ID, spec.project, spec.localID),
			)
		}
		fmMap := map[string]any{
			"type":         string(domain.EntityTypeDoc),
			"id":           e.ID,
			"project":      e.Project,
			"title":        e.Title,
			"status":       string(e.Status),
			"tags":         e.Tags,
			"related_adrs": e.RelatedADRs,
			"created_at":   e.CreatedAt.UTC().Format(time.RFC3339),
			"updated_at":   e.UpdatedAt.UTC().Format(time.RFC3339),
		}
		var extSrc, extID string
		if e.ExternalSource != nil && e.ExternalID != nil {
			extSrc = *e.ExternalSource
			extID = *e.ExternalID
			fmMap["external_source"] = extSrc
			fmMap["external_id"] = extID
		}
		if e.SourcePath != nil {
			fmMap["source_path"] = *e.SourcePath
		}
		fmJSON, err := marshalFrontmatterJSON(fmMap)
		if err != nil {
			return EntityRecord{}, "", err
		}
		uid := e.UID().String()
		rec = EntityRecord{
			UID:             uid,
			ProjectID:       e.Project,
			Type:            domain.EntityTypeDoc,
			LocalID:         e.ID,
			Title:           e.Title,
			Status:          string(e.Status),
			ExternalSource:  extSrc,
			ExternalID:      extID,
			FilePath:        normPath,
			Revision:        e.Revision,
			MtimeNs:         mtimeNs,
			FrontmatterJSON: fmJSON,
			BodyMD:          e.Body,
			CreatedAt:       e.CreatedAt,
			UpdatedAt:       e.UpdatedAt,
			Tags:            e.Tags,
		}

	default:
		return EntityRecord{}, "", domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unsupported entity type %q", spec.entityType))
	}

	if err := rec.prepareLinks(fm, sourcePath); err != nil {
		return EntityRecord{}, "", err
	}
	return rec, prefix, nil
}

type diskMDFile struct {
	relPath string
	absPath string
	mtimeNs int64
}

type entityPathSpec struct {
	project    string
	entityType domain.EntityType
	localID    string
}

func (idx *Indexer) discoverMarkdownFiles(ctx context.Context) ([]diskMDFile, error) {
	projectsRoot := filepath.Join(idx.dataDirAbs, fsrepo.DirProjects)
	if _, err := os.Stat(projectsRoot); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat projects dir %q: %w", projectsRoot, err)
	}

	var files []diskMDFile
	err := filepath.WalkDir(projectsRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if (d.Name() == "_retired" || d.Name() == fsrepo.DirDocVersions) && filepath.Dir(filepath.Dir(p)) == projectsRoot {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("stat %q: %w", p, err)
		}
		rel, err := filepath.Rel(idx.dataDirAbs, p)
		if err != nil {
			return fmt.Errorf("rel path %q: %w", p, err)
		}
		files = append(files, diskMDFile{
			relPath: filepath.ToSlash(rel),
			absPath: p,
			mtimeNs: info.ModTime().UnixNano(),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk projects dir: %w", err)
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].relPath < files[j].relPath
	})
	return files, nil
}

func (idx *Indexer) parseEntityFile(df diskMDFile) (EntityRecord, *ValidationErrorRecord, error) {
	data, err := idx.readFile(df.absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return EntityRecord{}, nil, nil
		}
		return EntityRecord{}, nil, fmt.Errorf("read %q: %w", df.relPath, err)
	}

	rec, _, err := BuildEntityRecord(df.relPath, data, df.mtimeNs, "")
	if err != nil {
		code, msg := classifyValidationError(err)
		return EntityRecord{}, &ValidationErrorRecord{
			FilePath:  df.relPath,
			ErrorCode: code,
			Message:   msg,
		}, nil
	}
	return rec, nil, nil
}

func (idx *Indexer) parseFilesParallel(
	ctx context.Context,
	files []diskMDFile,
	existingMtimes map[string]int64,
	now time.Time,
) ([]EntityRecord, map[string]ValidationErrorRecord, []string, error) {
	if len(files) == 0 {
		return nil, make(map[string]ValidationErrorRecord), nil, nil
	}

	type parseOutcome struct {
		rec     EntityRecord
		hasRec  bool
		valErr  *ValidationErrorRecord
		invalid bool
		relPath string
		ioErr   error
	}

	outcomes := make([]parseOutcome, len(files))
	workers := runtime.GOMAXPROCS(0)
	if workers > maxParseWorkers {
		workers = maxParseWorkers
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(files) {
		workers = len(files)
	}

	jobs := make(chan int, len(files))
	for i := range files {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				df := files[i]
				rec, vErr, ioErr := idx.parseEntityFile(df)
				if ioErr != nil {
					outcomes[i] = parseOutcome{ioErr: ioErr}
					continue
				}
				if vErr != nil {
					vErr.DetectedAt = now
					_, existed := existingMtimes[df.relPath]
					outcomes[i] = parseOutcome{
						valErr:  vErr,
						invalid: existed,
						relPath: df.relPath,
					}
					continue
				}
				if rec.UID != "" {
					outcomes[i] = parseOutcome{
						rec:    rec,
						hasRec: true,
					}
				}
			}
		}()
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}

	records := make([]EntityRecord, 0, len(files))
	valErrors := make(map[string]ValidationErrorRecord)
	var invalidPaths []string

	for _, out := range outcomes {
		if out.ioErr != nil {
			return nil, nil, nil, out.ioErr
		}
		if out.valErr != nil {
			valErrors[out.valErr.FilePath] = *out.valErr
			if out.invalid {
				invalidPaths = append(invalidPaths, out.relPath)
			}
			continue
		}
		if out.hasRec {
			records = append(records, out.rec)
		}
	}

	return records, valErrors, invalidPaths, nil
}

func (idx *Indexer) scanAllArtifacts(ctx context.Context, now time.Time) (*artifactScan, map[string]ValidationErrorRecord, error) {
	objects := &artifactScan{}
	artifactsRoot := filepath.Join(idx.dataDirAbs, artifacts.DirArtifacts)
	if _, err := os.Stat(artifactsRoot); errors.Is(err, os.ErrNotExist) {
		return objects, nil, nil
	} else if err != nil {
		return nil, nil, fmt.Errorf("stat artifacts dir %q: %w", artifactsRoot, err)
	}

	var manifestPaths []string
	err := filepath.WalkDir(artifactsRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == artifacts.FileManifest {
			manifestPaths = append(manifestPaths, p)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("walk artifacts dir: %w", err)
	}
	sort.Strings(manifestPaths)

	valErrors := make(map[string]ValidationErrorRecord)
	seen := make(map[string]domain.ArtifactMeta)
	conflicts := make(map[string]bool)

	for _, absManifest := range manifestPaths {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		relManifest, err := filepath.Rel(idx.dataDirAbs, absManifest)
		if err != nil {
			return nil, nil, fmt.Errorf("rel manifest path %q: %w", absManifest, err)
		}
		relManifestSlash := filepath.ToSlash(relManifest)

		f, err := os.Open(absManifest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, nil, fmt.Errorf("open manifest %q: %w", relManifestSlash, err)
		}

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var meta domain.ArtifactMeta
			if err := json.Unmarshal([]byte(line), &meta); err != nil {
				ve := ValidationErrorRecord{
					FilePath:   relManifestSlash,
					ErrorCode:  "invalid_manifest_jsonl",
					Message:    fmt.Sprintf("line %d: invalid JSON: %v", lineNo, err),
					DetectedAt: now,
				}
				valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
				continue
			}

			ownerUID := strings.TrimSpace(meta.CanonicalEntityUID())
			if strings.TrimSpace(meta.ArtifactID) == "" || ownerUID == "" || strings.TrimSpace(meta.BlobPath) == "" {
				ve := ValidationErrorRecord{
					FilePath:   relManifestSlash,
					ErrorCode:  "invalid_manifest_entry",
					Message:    fmt.Sprintf("line %d: artifact_id, ticket_uid, and blob_path are required", lineNo),
					DetectedAt: now,
				}
				valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
				continue
			}
			meta.EntityUID = ownerUID
			meta.TicketUID = ownerUID

			owner, ownerErr := domain.ParseEntityUID(ownerUID)
			expected, manifestErr := artifacts.EntityManifestRelPath(owner)
			if ownerErr != nil || manifestErr != nil || expected != relManifestSlash || owner.Project != meta.ProjectID || domain.ValidateArtifactID(meta.ArtifactID) != nil {
				ve := ValidationErrorRecord{FilePath: relManifestSlash, ErrorCode: "invalid_manifest_entry",
					Message: fmt.Sprintf("line %d: invalid artifact ID or owner for this manifest", lineNo), DetectedAt: now}
				valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
				continue
			}
			key := meta.UID().String()
			if previous, ok := seen[key]; ok {
				// No manifest ordering establishes ownership of a colliding ID.
				if !conflicts[key] {
					objects.reject(previous, "artifact_id_conflict")
					conflicts[key] = true
				}
				objects.reject(meta, "artifact_id_conflict")
				ve := ValidationErrorRecord{FilePath: relManifestSlash, ErrorCode: "artifact_id_conflict",
					Message: fmt.Sprintf("line %d: duplicate artifact %s", lineNo, key), DetectedAt: now}
				valErrors[ve.FilePath] = mergeValidationError(valErrors[ve.FilePath], ve)
				continue
			}
			seen[key] = meta
			if reason := idx.checkBlob(meta, objects); reason != "" {
				objects.reject(meta, reason)
				fp, code := meta.BlobPath, reason
				if reason == "missing_blob" {
					code = "missing_artifact_blob"
				}
				if reason == "invalid_path" {
					fp = relManifestSlash
				}
				ve := ValidationErrorRecord{FilePath: fp, ErrorCode: code,
					Message: fmt.Sprintf("artifact %s (manifest %s line %d): %s", key, relManifestSlash, lineNo, reason), DetectedAt: now}
				valErrors[fp] = mergeValidationError(valErrors[fp], ve)
				continue
			}
			objects.valid = append(objects.valid, meta)
		}
		scanErr := scanner.Err()
		_ = f.Close()
		if scanErr != nil {
			return nil, nil, fmt.Errorf("scan manifest %q: %w", relManifestSlash, scanErr)
		}
	}

	if len(conflicts) > 0 {
		kept := objects.valid[:0]
		for _, meta := range objects.valid {
			if !conflicts[meta.UID().String()] {
				kept = append(kept, meta)
			}
		}
		objects.valid = kept
	}
	return objects, valErrors, nil
}

// A failed SQLite mirror can leave a gap below MAX(id). Only the contiguous
// prefix is safe to skip. Keep IDs after the first gap for duplicate checks.
func (idx *Indexer) indexedAuditIDs(ctx context.Context, seen map[int64]struct{}) (int64, error) {
	rows, err := idx.db.sqlDB.QueryContext(ctx, "SELECT id FROM audit_events ORDER BY id")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var prefix int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		if id == prefix+1 {
			prefix = id
		} else {
			seen[id] = struct{}{}
		}
	}
	return prefix, rows.Err()
}

func (idx *Indexer) replayAuditEvents(ctx context.Context, now time.Time) (int, []ValidationErrorRecord, error) {
	relAuditPath := path.Join(fsrepo.DirAudit, "events.jsonl")
	absAuditPath := filepath.Join(idx.dataDirAbs, filepath.FromSlash(relAuditPath))

	f, err := os.Open(absAuditPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("open audit log %q: %w", relAuditPath, err)
	}
	defer f.Close()

	seen := make(map[int64]struct{})
	prefix, err := idx.indexedAuditIDs(ctx, seen)
	if err != nil {
		return 0, nil, err
	}

	reader := bufio.NewReader(f)
	batch := make([]domain.AuditEvent, 0, auditReplayBatchSize)
	var (
		replayed  int
		lineNum   int
		auditErrs []ValidationErrorRecord
	)

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := idx.db.InsertAuditEventsTx(ctx, batch); err != nil {
			return fmt.Errorf("insert audit replay batch: %w", err)
		}
		replayed += len(batch)
		batch = batch[:0]
		return nil
	}

	for {
		raw, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return replayed, auditErrs, fmt.Errorf("read audit log %q: %w", relAuditPath, readErr)
		}

		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			lineNum++
			var ev domain.AuditEvent
			if err := json.Unmarshal(trimmed, &ev); err != nil {
				auditErrs = append(auditErrs, ValidationErrorRecord{
					FilePath:   relAuditPath,
					ErrorCode:  "invalid_audit_jsonl",
					Message:    fmt.Sprintf("line %d: invalid JSON: %v", lineNum, err),
					DetectedAt: now,
				})
			} else {
				skip := false
				if ev.ID > 0 {
					if ev.ID <= prefix {
						skip = true
					} else if _, dup := seen[ev.ID]; dup {
						skip = true
					} else {
						seen[ev.ID] = struct{}{}
					}
				}
				if !skip {
					batch = append(batch, ev)
					if len(batch) >= auditReplayBatchSize {
						if err := flush(); err != nil {
							return replayed, auditErrs, err
						}
					}
				}
			}
		}

		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	if err := flush(); err != nil {
		return replayed, auditErrs, err
	}
	return replayed, auditErrs, nil
}

func (idx *Indexer) loadExistingIndexState(ctx context.Context) (map[string]int64, error) {
	rows, err := idx.db.sqlDB.QueryContext(ctx, `SELECT file_path, mtime_ns FROM entities;`)
	if err != nil {
		return nil, fmt.Errorf("query existing index state: %w", err)
	}
	defer rows.Close()
	mtimes := make(map[string]int64)
	for rows.Next() {
		var fp string
		var mtimeNs int64
		if err := rows.Scan(&fp, &mtimeNs); err != nil {
			return nil, fmt.Errorf("scan existing index state: %w", err)
		}
		mtimes[fp] = mtimeNs
	}
	return mtimes, rows.Err()
}

func (idx *Indexer) loadDependsOnGraph(ctx context.Context) (map[string][]string, error) {
	rows, err := idx.db.sqlDB.QueryContext(
		ctx,
		`SELECT source_uid, target_uid FROM entity_links WHERE link_type = ? ORDER BY source_uid ASC, target_uid ASC;`,
		string(domain.LinkTypeDependsOn),
	)
	if err != nil {
		return nil, fmt.Errorf("query depends_on graph: %w", err)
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

type BrokenLinkFilter struct {
	ProjectID string `json:"project,omitempty"`
	SourceUID string `json:"source_uid,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Severity  string `json:"severity,omitempty" jsonschema:"Filter by severity (error / warning / info)"`
}

// VisitLinkIssues streams link diagnostics in severity order. The caller can count
// the complete selection without keeping every page in memory.
func (d *DB) VisitLinkIssues(ctx context.Context, f BrokenLinkFilter, visit func(ValidationIssue)) error {
	rows, err := d.sqlDB.QueryContext(ctx, `
SELECT e.file_path,o.source_uid,o.target_uid,o.link_type,o.link_kind,o.section,o.worklog_idx,o.line,o.col,
	o.raw_text,o.fragment,o.severity,o.reason,o.candidates_json,o.ordinal,o.canonical_uri,o.resolved_by,o.broken,o.lookup_key,
	e.revision,`+pathHintSourceSQL+`
FROM link_occurrences o JOIN entities e ON e.uid=o.source_uid
WHERE (o.broken=1 OR o.severity IN ('warning','info'))
 AND (?1='' OR e.project_id=?1) AND (?2='' OR o.source_uid=?2)
 AND (?3='' OR o.link_kind=?3 OR o.link_type=?3)
 AND (?4='' OR o.reason=?4) AND (?5='' OR o.severity=?5)
ORDER BY CASE o.severity WHEN 'error' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END,
 e.file_path,o.reason,o.ordinal`, f.ProjectID, f.SourceUID, f.Kind, f.Reason, f.Severity)
	if err != nil {
		return fmt.Errorf("query link issues: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var issue ValidationIssue
		var candidates, revision, base string
		if err := rows.Scan(&issue.FilePath, &issue.UID, &issue.TargetUID, &issue.LinkType, &issue.LinkKind, &issue.Section, &issue.WorklogIndex,
			&issue.Line, &issue.Column, &issue.RawText, &issue.Fragment, &issue.Severity, &issue.Code, &candidates, &issue.Ordinal, &issue.CanonicalURI, &issue.ResolvedBy, &issue.Broken, &issue.LookupKey, &revision, &base); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(candidates), &issue.Candidates); err != nil {
			return err
		}
		issue.SourceUID = issue.UID
		issue.Reason = issue.Code
		issue.Category = "broken_link"
		if !issue.Broken {
			issue.Category = "link_" + issue.Severity
		}
		issue.Message = fmt.Sprintf("%s:%d:%d (%s) %q: %s", issue.UID, issue.Line, issue.Column, issue.LinkType, issue.RawText, issue.Code)
		if issue.Code == "invalid_path" && issue.LinkType == string(domain.LinkTypeMentions) {
			issue.PathHint = markdown.InvalidPathHint(markdown.LinkKind(issue.LinkKind), issue.LookupKey, base, issue.SourceUID, revision)
		}
		visit(issue)
	}
	return rows.Err()
}

func (idx *Indexer) findBrokenLinks(ctx context.Context) ([]ValidationIssue, error) {
	var issues []ValidationIssue
	err := idx.db.VisitLinkIssues(ctx, BrokenLinkFilter{}, func(issue ValidationIssue) { issues = append(issues, issue) })
	if err != nil {
		return nil, err
	}

	// An unused redirect must still have a valid target.
	rows, err := idx.db.sqlDB.QueryContext(ctx, `SELECT project_id,scope_source,raw,COALESCE(target_uid,view_uri),reason
		FROM project_aliases WHERE reason<>'' ORDER BY project_id,scope_source,normalized_path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var project, scope string
		issue := ValidationIssue{Category: "alias", Severity: "error", WorklogIndex: -1}
		if err := rows.Scan(&project, &scope, &issue.RawText, &issue.TargetUID, &issue.Code); err != nil {
			return nil, err
		}
		issue.FilePath = path.Join(fsrepo.DirProjects, project, "aliases.yaml")
		issue.Message = fmt.Sprintf("alias %q in %q -> %s: %s", issue.RawText, scope, issue.TargetUID, issue.Code)
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

func (idx *Indexer) findDuplicateExternalRefs(ctx context.Context) ([]ValidationIssue, error) {
	const q = `
SELECT e.uid, e.project_id, e.type, e.external_source, e.external_id, e.file_path
FROM entities e
INNER JOIN (
	SELECT project_id, type, external_source, external_id
	FROM entities
	WHERE external_source IS NOT NULL AND external_id IS NOT NULL
	  AND external_source != '' AND external_id != ''
	GROUP BY project_id, type, external_source, external_id
	HAVING COUNT(*) > 1
) dup
  ON e.project_id = dup.project_id
 AND e.type = dup.type
 AND e.external_source = dup.external_source
 AND e.external_id = dup.external_id
ORDER BY e.project_id ASC, e.type ASC, e.external_source ASC, e.external_id ASC, e.uid ASC;
`
	rows, err := idx.db.sqlDB.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query duplicate external refs: %w", err)
	}
	defer rows.Close()

	var issues []ValidationIssue
	for rows.Next() {
		var uid, proj, typ, src, extID, fp string
		if err := rows.Scan(&uid, &proj, &typ, &src, &extID, &fp); err != nil {
			return nil, fmt.Errorf("scan duplicate external ref: %w", err)
		}
		issues = append(issues, ValidationIssue{
			Category: "duplicate_external_id",
			FilePath: fp,
			UID:      uid,
			Code:     "duplicate_external_id",
			Message:  fmt.Sprintf("%s shares duplicate external reference %s:%s in project %s (%s)", uid, src, extID, proj, typ),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate duplicate external refs: %w", err)
	}
	return issues, nil
}

// bulkInsertEntitiesInTx inserts records into empty entities/tags/links/fts tables
// using multi-row batched INSERT statements to minimize pure-Go SQLite round-trips.
func bulkInsertEntitiesInTx(ctx context.Context, tx *sql.Tx, records []EntityRecord) error {
	if len(records) == 0 {
		return nil
	}

	type tagPair struct {
		uid string
		tag string
	}
	allTags := make([]tagPair, 0, len(records)*2)
	for i, rec := range records {
		if err := validateEntityRecord(rec); err != nil {
			return fmt.Errorf("entity record[%d]: %w", i, err)
		}
		for _, tag := range rec.Tags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				allTags = append(allTags, tagPair{uid: rec.UID, tag: tag})
			}
		}
	}
	// 1. Batch insert entities (50 rows * 18 cols = 900 bind params), reusing prepared statement for full chunks.
	const entityBatch = 50
	entityPrefix := `INSERT INTO entities (uid, project_id, type, local_id, title, status, priority, assignee, requires_evidence, external_source, external_id, file_path, revision, mtime_ns, frontmatter_json, body_md, created_at, updated_at) VALUES `
	entityRowTuple := `(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	if err := execBatchedInsert(ctx, tx, entityPrefix, entityRowTuple, entityBatch, len(records), func(args []any, i int) []any {
		rec := records[i]
		fmJSON := rec.FrontmatterJSON
		if strings.TrimSpace(fmJSON) == "" {
			fmJSON = "{}"
		}
		reqEv := 0
		if rec.RequiresEvidence {
			reqEv = 1
		}
		return append(args,
			rec.UID,
			rec.ProjectID,
			string(rec.Type),
			rec.LocalID,
			rec.Title,
			rec.Status,
			nullableString(rec.Priority),
			nullableString(rec.Assignee),
			reqEv,
			nullableString(rec.ExternalSource),
			nullableString(rec.ExternalID),
			rec.FilePath,
			rec.Revision,
			rec.MtimeNs,
			fmJSON,
			rec.BodyMD,
			formatTime(rec.CreatedAt),
			formatTime(rec.UpdatedAt),
		)
	}); err != nil {
		return fmt.Errorf("bulk insert entities: %w", err)
	}

	// 2. Batch insert tags (200 rows * 2 cols = 400 bind params).
	if err := execBatchedInsert(ctx, tx, `INSERT OR IGNORE INTO entity_tags (entity_uid, tag) VALUES `, `(?,?)`, 200, len(allTags), func(args []any, i int) []any {
		return append(args, allTags[i].uid, allTags[i].tag)
	}); err != nil {
		return fmt.Errorf("bulk insert tags: %w", err)
	}

	// 3. Batch insert FTS5 rows.
	if err := execBatchedInsert(ctx, tx, `INSERT INTO entities_fts (uid, project_id, type, title, body_md) VALUES `, `(?,?,?,?,?)`, 100, len(records), func(args []any, i int) []any {
		rec := records[i]
		return append(args, rec.UID, rec.ProjectID, string(rec.Type), rec.Title, rec.BodyMD)
	}); err != nil {
		return fmt.Errorf("bulk insert fts: %w", err)
	}

	return replaceSourcesInTx(ctx, tx, records, true)
}

func execBatchedInsert(
	ctx context.Context,
	tx *sql.Tx,
	sqlPrefix string,
	rowTuple string,
	batchSize int,
	total int,
	appendRow func(args []any, idx int) []any,
) error {
	if total == 0 {
		return nil
	}

	buildSQL := func(n int) string {
		var sb strings.Builder
		sb.Grow(len(sqlPrefix) + n*(len(rowTuple)+1))
		sb.WriteString(sqlPrefix)
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(rowTuple)
		}
		return sb.String()
	}

	var fullStmt *sql.Stmt
	if total >= batchSize {
		var err error
		fullStmt, err = tx.PrepareContext(ctx, buildSQL(batchSize))
		if err != nil {
			return err
		}
		defer fullStmt.Close()
	}

	args := make([]any, 0, batchSize*4)
	for start := 0; start < total; start += batchSize {
		end := min(start+batchSize, total)
		count := end - start
		args = args[:0]
		for i := start; i < end; i++ {
			args = appendRow(args, i)
		}
		if count == batchSize && fullStmt != nil {
			if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, buildSQL(count), args...); err != nil {
				return err
			}
		}
	}
	return nil
}

func deleteEntitiesByFilePathsInTx(ctx context.Context, tx *sql.Tx, filePaths []string) error {
	for _, fp := range filePaths {
		var uid string
		err := tx.QueryRowContext(ctx, `SELECT uid FROM entities WHERE file_path = ?;`, fp).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("lookup entity by file_path %q: %w", fp, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entities_fts WHERE uid = ?;`, uid); err != nil {
			return fmt.Errorf("delete fts entry %q: %w", uid, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM entities WHERE uid = ?;`, uid); err != nil {
			return fmt.Errorf("delete entity %q: %w", uid, err)
		}
	}
	return nil
}

func replaceGraphInTx(ctx context.Context, tx *sql.Tx, registries map[string]*fsrepo.AliasRegistry,
	objects *artifactScan, valErrors map[string]ValidationErrorRecord, now time.Time) error {
	if err := replaceAliasesInTx(ctx, tx, registries); err != nil {
		return err
	}
	if err := replaceArtifactsInTx(ctx, tx, objects); err != nil {
		return err
	}
	if err := resolveLinksInTx(ctx, tx); err != nil {
		return err
	}

	symErrs, err := checkADRSymmetryInTx(ctx, tx, now)
	if err != nil {
		return err
	}
	for fp, ve := range symErrs {
		valErrors[fp] = mergeValidationError(valErrors[fp], ve)
	}

	return replaceValidationErrorsInTx(ctx, tx, valErrors)
}

func replaceValidationErrorsInTx(ctx context.Context, tx *sql.Tx, errs map[string]ValidationErrorRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors;`); err != nil {
		return fmt.Errorf("clear validation_errors: %w", err)
	}
	if len(errs) == 0 {
		return nil
	}

	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	stmt, err := tx.PrepareContext(ctx, `INSERT INTO validation_errors (file_path, error_code, message, detected_at) VALUES (?, ?, ?, ?);`)
	if err != nil {
		return fmt.Errorf("prepare validation_errors insert: %w", err)
	}
	defer stmt.Close()

	for _, k := range keys {
		rec := errs[k]
		if _, err := stmt.ExecContext(ctx, rec.FilePath, rec.ErrorCode, rec.Message, formatTime(rec.DetectedAt)); err != nil {
			return fmt.Errorf("insert validation error %q: %w", rec.FilePath, err)
		}
	}
	return nil
}

type adrSymmetryRow struct {
	uid          string
	projectID    string
	localID      string
	filePath     string
	supersedes   string
	supersededBy string
}

func checkADRSymmetryInTx(ctx context.Context, tx *sql.Tx, now time.Time) (map[string]ValidationErrorRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT uid, project_id, local_id, file_path, frontmatter_json FROM entities WHERE type = 'adr';`)
	if err != nil {
		return nil, fmt.Errorf("query ADRs for symmetry check: %w", err)
	}
	defer rows.Close()

	adrs := make(map[string]adrSymmetryRow)
	for rows.Next() {
		var (
			r      adrSymmetryRow
			fmJSON string
		)
		if err := rows.Scan(&r.uid, &r.projectID, &r.localID, &r.filePath, &fmJSON); err != nil {
			return nil, fmt.Errorf("scan ADR row: %w", err)
		}
		var fm struct {
			Supersedes   *string `json:"supersedes"`
			SupersededBy *string `json:"superseded_by"`
		}
		if err := json.Unmarshal([]byte(fmJSON), &fm); err == nil {
			if fm.Supersedes != nil {
				r.supersedes = strings.TrimSpace(*fm.Supersedes)
			}
			if fm.SupersededBy != nil {
				r.supersededBy = strings.TrimSpace(*fm.SupersededBy)
			}
		}
		adrs[r.uid] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ADR rows: %w", err)
	}

	errs := make(map[string]ValidationErrorRecord)
	addErr := func(fp, msg string) {
		ve := ValidationErrorRecord{
			FilePath:   fp,
			ErrorCode:  "asymmetric_supersedes",
			Message:    msg,
			DetectedAt: now,
		}
		errs[fp] = mergeValidationError(errs[fp], ve)
	}

	for _, a := range adrs {
		if a.supersedes != "" {
			targetUID := resolveLinkTarget(a.projectID, domain.EntityTypeADR, a.supersedes)
			target, ok := adrs[targetUID]
			if !ok {
				addErr(a.filePath, fmt.Sprintf("ADR %s declares supersedes=%q, but target ADR %s does not exist", a.localID, a.supersedes, targetUID))
			} else if target.supersededBy != a.localID && target.supersededBy != a.uid {
				addErr(a.filePath, fmt.Sprintf("ADR %s declares supersedes=%q, but %s has superseded_by=%q (expected %q)", a.localID, a.supersedes, target.localID, target.supersededBy, a.localID))
			}
		}

		if a.supersededBy != "" {
			targetUID := resolveLinkTarget(a.projectID, domain.EntityTypeADR, a.supersededBy)
			target, ok := adrs[targetUID]
			if !ok {
				addErr(a.filePath, fmt.Sprintf("ADR %s declares superseded_by=%q, but target ADR %s does not exist", a.localID, a.supersededBy, targetUID))
			} else if target.supersedes != a.localID && target.supersedes != a.uid {
				addErr(a.filePath, fmt.Sprintf("ADR %s declares superseded_by=%q, but %s has supersedes=%q (expected %q)", a.localID, a.supersededBy, target.localID, target.supersedes, a.localID))
			}
		}
	}

	return errs, nil
}

func refreshADRSymmetryErrorsInTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM validation_errors WHERE error_code = 'asymmetric_supersedes';`); err != nil {
		return fmt.Errorf("clear asymmetric_supersedes errors: %w", err)
	}
	symErrs, err := checkADRSymmetryInTx(ctx, tx, now)
	if err != nil {
		return err
	}
	for _, ve := range symErrs {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO validation_errors (file_path, error_code, message, detected_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(file_path) DO UPDATE SET
	error_code = excluded.error_code,
	message = excluded.message,
	detected_at = excluded.detected_at;
`, ve.FilePath, ve.ErrorCode, ve.Message, formatTime(ve.DetectedAt)); err != nil {
			return fmt.Errorf("upsert asymmetric_supersedes error %q: %w", ve.FilePath, err)
		}
	}
	return nil
}

func parseEntityPath(relPath string) (entityPathSpec, error) {
	norm := normalizeRelPath(relPath)
	if !strings.HasPrefix(norm, fsrepo.DirProjects+"/") || !strings.HasSuffix(norm, ".md") {
		return entityPathSpec{}, domain.NewValidationError("file_path", "path_mismatch", fmt.Sprintf("file %q is not a canonical entity path under projects/", relPath))
	}

	rest := strings.TrimPrefix(norm, fsrepo.DirProjects+"/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		return entityPathSpec{}, domain.NewValidationError("file_path", "path_mismatch", fmt.Sprintf("file %q is missing project directory", relPath))
	}

	project := parts[0]
	if err := domain.ValidateProjectSlug(project); err != nil {
		return entityPathSpec{}, domain.NewValidationError("file_path", "path_mismatch", fmt.Sprintf("file %q has invalid project directory %q", relPath, project))
	}

	switch {
	case len(parts) == 2 && parts[1] == "project.md":
		return entityPathSpec{
			project:    project,
			entityType: domain.EntityTypeProject,
			localID:    project,
		}, nil
	case len(parts) == 3 && parts[1] == "tickets":
		localID := strings.TrimSuffix(parts[2], ".md")
		return entityPathSpec{
			project:    project,
			entityType: domain.EntityTypeTicket,
			localID:    localID,
		}, nil
	case len(parts) == 3 && parts[1] == "epics":
		return entityPathSpec{project: project, entityType: domain.EntityTypeEpic, localID: strings.TrimSuffix(parts[2], ".md")}, nil
	case len(parts) == 3 && parts[1] == "adr":
		localID := strings.TrimSuffix(parts[2], ".md")
		return entityPathSpec{
			project:    project,
			entityType: domain.EntityTypeADR,
			localID:    localID,
		}, nil
	case len(parts) >= 3 && parts[1] == "docs":
		localID := strings.TrimSuffix(strings.Join(parts[1:], "/"), ".md")
		return entityPathSpec{
			project:    project,
			entityType: domain.EntityTypeDoc,
			localID:    localID,
		}, nil
	default:
		return entityPathSpec{}, domain.NewValidationError("file_path", "path_mismatch", fmt.Sprintf("file %q does not match canonical entity layout", relPath))
	}
}

func normalizeRelPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	cleaned := path.Clean(slashed)
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func resolveLinkTarget(projectID string, targetType domain.EntityType, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, ":") {
		if uid, err := domain.ParseEntityUID(trimmed); err == nil {
			return uid.String()
		}
	}
	return projectID + ":" + string(targetType) + ":" + trimmed
}

func marshalFrontmatterJSON(m map[string]any) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("marshal frontmatter_json: %w", err)
	}
	return string(b), nil
}

func classifyValidationError(err error) (string, string) {
	var derr *domain.DomainError
	if errors.As(err, &derr) {
		if reason, ok := derr.Details["reason"].(string); ok && reason != "" {
			return reason, derr.Message
		}
		return string(derr.Code), derr.Message
	}
	return "parse_error", err.Error()
}

func mergeValidationError(existing, incoming ValidationErrorRecord) ValidationErrorRecord {
	if existing.FilePath == "" {
		return incoming
	}
	if !strings.Contains(existing.Message, incoming.Message) {
		existing.Message = existing.Message + "; " + incoming.Message
	}
	if incoming.DetectedAt.After(existing.DetectedAt) {
		existing.DetectedAt = incoming.DetectedAt
	}
	return existing
}

func categorizeValidationError(ve ValidationErrorRecord) string {
	if path.Base(ve.FilePath) == "aliases.yaml" {
		return "alias"
	}
	if strings.HasPrefix(ve.FilePath, artifacts.DirArtifacts+"/") {
		return "artifact"
	}
	switch ve.ErrorCode {
	case "asymmetric_supersedes":
		return "adr_symmetry"
	case "missing_artifact_blob", "invalid_manifest_jsonl", "invalid_manifest_entry":
		return "artifact"
	case "invalid_audit_jsonl":
		return "audit"
	default:
		return "entity"
	}
}
