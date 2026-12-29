package sqlite

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"scrolls/internal/domain"
)

//go:embed schema.sql
var schemaSQL string

const (
	driverName    = "sqlite"
	busyTimeoutMs = 5000
	timeFormat    = time.RFC3339Nano
)

// DB wraps a pure-Go SQLite connection pool configured for Scrolls indexing and queries.
type DB struct {
	sqlDB *sql.DB
	path  string
}

// Open opens (or creates) a SQLite database at path (or ":memory:" for in-memory testing),
// applies the required PRAGMAs (WAL, synchronous=NORMAL, foreign_keys=ON, busy_timeout=5000),
// and initializes the schema including FTS5.
func Open(ctx context.Context, path string) (*DB, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, domain.NewValidationError("db_path", "empty", "sqlite database path must not be empty")
	}

	isMemory := trimmed == ":memory:"
	dsn, cleanPath, err := buildDSN(trimmed, isMemory)
	if err != nil {
		return nil, err
	}

	if !isMemory {
		dir := filepath.Dir(cleanPath)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite directory %q: %w", dir, err)
		}
	}

	sqlDB, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database %q: %w", cleanPath, err)
	}

	// Single writer/connection avoids SQLITE_BUSY inside one process and keeps :memory: consistent.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite database %q: %w", cleanPath, err)
	}

	if err := applyPragmas(ctx, sqlDB, isMemory); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	if _, err := sqlDB.ExecContext(ctx, schemaSQL); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("initialize sqlite schema: %w", err)
	}

	if err := ensureSchemaMigrations(ctx, sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &DB{
		sqlDB: sqlDB,
		path:  cleanPath,
	}, nil
}

func ensureSchemaMigrations(ctx context.Context, sqlDB *sql.DB) error {
	rows, err := sqlDB.QueryContext(ctx, `PRAGMA table_info(entities);`)
	if err != nil {
		return fmt.Errorf("inspect entities schema: %w", err)
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan entities column info: %w", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate entities column info: %w", err)
	}
	_ = rows.Close()

	if !cols["external_source"] {
		if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE entities ADD COLUMN external_source TEXT;`); err != nil {
			return fmt.Errorf("migrate entities.external_source: %w", err)
		}
	}
	if !cols["external_id"] {
		if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE entities ADD COLUMN external_id TEXT;`); err != nil {
			return fmt.Errorf("migrate entities.external_id: %w", err)
		}
	}

	const createExternalIdx = `
CREATE INDEX IF NOT EXISTS idx_entities_external
    ON entities(project_id, type, external_source, external_id);
`
	if _, err := sqlDB.ExecContext(ctx, createExternalIdx); err != nil {
		return fmt.Errorf("create idx_entities_external: %w", err)
	}
	// Recompute cached Markdown links and explicit HTML anchors once.
	// SyncOnStartup otherwise skips unchanged Markdown, even after an upgrade.
	var version int
	if err := sqlDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read index version: %w", err)
	}
	if version < 2 {
		db := DB{sqlDB: sqlDB}
		if err := db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
UPDATE entities SET mtime_ns = -1 WHERE instr(lower(body_md), '<a') > 0
    OR uid IN (SELECT source_uid FROM link_occurrences WHERE link_type='mentions');
PRAGMA user_version = 2;`)
			return err
		}); err != nil {
			return fmt.Errorf("invalidate cached Markdown links: %w", err)
		}
	}
	if version < 3 {
		// Older ticket cards have commit links but no derived verification
		// summary. Refresh only those rows during the next startup sync.
		db := DB{sqlDB: sqlDB}
		if err := db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
UPDATE entities SET mtime_ns = -1
WHERE type = 'ticket' AND json_array_length(frontmatter_json, '$.commits') > 0
    AND json_extract(frontmatter_json, '$.verification') IS NULL;
PRAGMA user_version = 3;`)
			return err
		}); err != nil {
			return fmt.Errorf("invalidate cached ticket verification summaries: %w", err)
		}
	}
	var projectKey int
	if err := sqlDB.QueryRowContext(ctx, `SELECT pk FROM pragma_table_info('ticket_artifacts') WHERE name='project_id'`).Scan(&projectKey); err != nil {
		return fmt.Errorf("inspect artifact primary key: %w", err)
	}
	if projectKey == 0 {
		// The old index used globally unique IDs and had no occurrence data.
		// Force one parse on the next sync even for files with unchanged mtimes.
		db := DB{sqlDB: sqlDB}
		return db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
ALTER TABLE ticket_artifacts RENAME TO old_artifacts;
DROP INDEX idx_ticket_artifacts_ticket;
DROP INDEX idx_ticket_artifacts_source;
DROP INDEX idx_ticket_artifacts_uid;
`+schemaSQL+`
INSERT INTO ticket_artifacts SELECT * FROM old_artifacts;
DROP TABLE old_artifacts;
UPDATE entities SET mtime_ns = -1;`)
			if err != nil {
				return fmt.Errorf("migrate artifact IDs and invalidate legacy links: %w", err)
			}
			return nil
		})
	}
	return nil
}

// Close closes the underlying SQLite database connection pool.
func (d *DB) Close() error {
	if d == nil || d.sqlDB == nil {
		return nil
	}
	return d.sqlDB.Close()
}

// SQL returns the underlying *sql.DB handle.
func (d *DB) SQL() *sql.DB {
	return d.sqlDB
}

// Path returns the resolved path of the SQLite database (or ":memory:").
func (d *DB) Path() string {
	return d.path
}

// WithTx executes fn inside a SQLite transaction, committing on nil error or rolling back otherwise.
func (d *DB) WithTx(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := d.sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sqlite tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit sqlite tx: %w", err)
	}
	return nil
}

func buildDSN(path string, isMemory bool) (string, string, error) {
	params := url.Values{}
	params.Add("_pragma", "synchronous(NORMAL)")
	params.Add("_pragma", "foreign_keys(ON)")
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs))

	if isMemory {
		return ":memory:?" + params.Encode(), ":memory:", nil
	}

	params.Add("_pragma", "journal_mode(WAL)")

	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("resolve sqlite path %q: %w", path, err)
	}
	abs = filepath.Clean(abs)

	// Convert to a file: URI so paths with special characters and Windows drive letters work reliably.
	// SQLite file URIs require a leading '/' before Windows drive letters (e.g. file:///C:/...).
	slashed := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := url.URL{
		Scheme:   "file",
		Path:     slashed,
		RawQuery: params.Encode(),
	}
	return u.String(), abs, nil
}

func applyPragmas(ctx context.Context, sqlDB *sql.DB, isMemory bool) error {
	pragmas := []string{
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA temp_store = MEMORY;",
		fmt.Sprintf("PRAGMA busy_timeout = %d;", busyTimeoutMs),
	}
	if !isMemory {
		pragmas = append([]string{"PRAGMA journal_mode = WAL;"}, pragmas...)
	}

	for _, stmt := range pragmas {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %q: %w", stmt, err)
		}
	}
	return nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return time.Now().UTC().Format(timeFormat)
	}
	return t.UTC().Format(timeFormat)
}

func parseTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(timeFormat, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}
