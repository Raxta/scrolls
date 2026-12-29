package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

const (
	// DirAudit is the audit directory inside --data-dir.
	DirAudit = "_audit"
	// FileEvents is the append-only JSONL audit log file name.
	FileEvents = "events.jsonl"

	defaultDirPerm  os.FileMode = 0o755
	defaultFilePerm os.FileMode = 0o644
)

// EventsFilePath returns the canonical path <data-dir>/_audit/events.jsonl.
func EventsFilePath(dataDir string) string {
	return filepath.Join(dataDir, DirAudit, FileEvents)
}

// LoggerOption configures a Logger instance (primarily for testing).
type LoggerOption func(*Logger)

// WithNowFunc overrides the clock used when AuditEvent.Timestamp is zero.
func WithNowFunc(fn func() time.Time) LoggerOption {
	return func(l *Logger) {
		if fn != nil {
			l.nowFunc = fn
		}
	}
}

// withSyncFunc overrides the fsync function on the opened events.jsonl file (used in tests).
func withSyncFunc(fn func(*os.File) error) LoggerOption {
	return func(l *Logger) {
		if fn != nil {
			l.syncFunc = fn
		}
	}
}

// Logger writes append-only audit events to _audit/events.jsonl with fsync
// and synchronously mirrors each event into the SQLite audit_events table.
type Logger struct {
	eventsPath string
	db         *sqlite.DB
	nowFunc    func() time.Time
	syncFunc   func(*os.File) error

	mu     sync.Mutex
	lastID int64
}

// NewLogger initializes a Logger rooted at dataDir.
// It scans any existing _audit/events.jsonl and checks SQLite (when db != nil)
// so newly assigned event IDs remain strictly monotonic across restarts.
func NewLogger(ctx context.Context, dataDir string, db *sqlite.DB, opts ...LoggerOption) (*Logger, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, domain.NewValidationError("data_dir", "empty", "data_dir must not be empty")
	}
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute data_dir %q: %w", dataDir, err)
	}
	eventsPath := EventsFilePath(filepath.Clean(absDir))

	if err := os.MkdirAll(filepath.Dir(eventsPath), defaultDirPerm); err != nil {
		return nil, fmt.Errorf("create audit directory %q: %w", filepath.Dir(eventsPath), err)
	}

	l := &Logger{
		eventsPath: eventsPath,
		db:         db,
		nowFunc:    func() time.Time { return time.Now().UTC() },
		syncFunc:   (*os.File).Sync,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}

	maxFileID, err := scanMaxEventID(eventsPath)
	if err != nil {
		return nil, err
	}
	l.lastID = maxFileID

	if db != nil {
		maxDBID, err := db.MaxAuditEventID(ctx)
		if err != nil {
			return nil, fmt.Errorf("query max audit_events id: %w", err)
		}
		if maxDBID > l.lastID {
			l.lastID = maxDBID
		}
	}

	return l, nil
}

// EventsPath returns the absolute path to _audit/events.jsonl.
func (l *Logger) EventsPath() string {
	return l.eventsPath
}

// LastID returns the most recently assigned monotonic audit event ID.
func (l *Logger) LastID() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastID
}

// Log assigns the next monotonic ID to ev, appends it as a single LF-terminated JSON line
// to _audit/events.jsonl with Sync(), and mirrors the record into SQLite audit_events.
func (l *Logger) Log(ctx context.Context, ev domain.AuditEvent) (domain.AuditEvent, error) {
	if strings.TrimSpace(ev.Action) == "" {
		return domain.AuditEvent{}, domain.NewValidationError("action", "empty", "audit event action must not be empty")
	}
	if ev.Role == "" {
		ev.Role = domain.RoleSystem
	} else if !ev.Role.IsValid() {
		return domain.AuditEvent{}, domain.NewValidationError("role", "invalid_role", fmt.Sprintf("invalid audit role %q", ev.Role))
	}

	if ev.Timestamp.IsZero() {
		ev.Timestamp = l.nowFunc().UTC()
	} else {
		ev.Timestamp = ev.Timestamp.UTC()
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	ev.ID = l.lastID + 1

	line, err := json.Marshal(ev)
	if err != nil {
		return domain.AuditEvent{}, fmt.Errorf("marshal audit event %d: %w", ev.ID, err)
	}
	line = append(line, '\n')

	if err := l.appendLineSynced(line); err != nil {
		return domain.AuditEvent{}, err
	}
	// Advance lastID immediately after durable JSONL write so subsequent events never reuse this ID.
	l.lastID = ev.ID

	if l.db != nil {
		if _, err := l.db.InsertAuditEvent(ctx, ev); err != nil {
			return ev, fmt.Errorf("insert audit event %d into sqlite: %w", ev.ID, err)
		}
	}

	return ev, nil
}

// ReplayToSQLite replays any audit events from this logger's events.jsonl
// that are not yet present in its configured SQLite database.
func (l *Logger) ReplayToSQLite(ctx context.Context, batchSize int) (ReplayResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	res, err := ReplayToSQLite(ctx, l.eventsPath, l.db, batchSize)
	if err != nil {
		return res, err
	}
	if res.MaxID > l.lastID {
		l.lastID = res.MaxID
	}
	return res, nil
}

func (l *Logger) appendLineSynced(line []byte) error {
	if err := os.MkdirAll(filepath.Dir(l.eventsPath), defaultDirPerm); err != nil {
		return fmt.Errorf("ensure audit directory %q: %w", filepath.Dir(l.eventsPath), err)
	}

	f, err := os.OpenFile(l.eventsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, defaultFilePerm)
	if err != nil {
		return fmt.Errorf("open audit log %q: %w", l.eventsPath, err)
	}

	before, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat audit log %q: %w", l.eventsPath, err)
	}
	n, err := f.Write(line)
	if err != nil {
		err = fmt.Errorf("write audit log %q: %w", l.eventsPath, err)
	} else if syncErr := l.syncFunc(f); syncErr != nil {
		err = fmt.Errorf("sync audit log %q: %w", l.eventsPath, syncErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("close audit log %q: %w", l.eventsPath, closeErr))
	}
	if err != nil && n > 0 {
		// An unsynced receipt must not be visible to journal recovery.
		if cleanup := undoAuditAppend(l.eventsPath, before, line[:n]); cleanup != nil {
			return errors.Join(err, fmt.Errorf("undo failed audit append: %w", cleanup))
		}
	}
	return err
}

// The logger lock is still held. Only discard our own uncommitted bytes.
// Refuse to truncate a replaced file or an independently edited tail.
func undoAuditAppend(name string, before os.FileInfo, appended []byte) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, current) || current.Size() != before.Size()+int64(len(appended)) {
		return errors.New("audit log changed after append")
	}
	tail := make([]byte, len(appended))
	if _, err := f.ReadAt(tail, before.Size()); err != nil {
		return err
	}
	if !bytes.Equal(tail, appended) {
		return errors.New("audit tail changed after append")
	}
	if err := f.Truncate(before.Size()); err != nil {
		return err
	}
	return f.Sync()
}

// scanMaxEventID scans an existing events.jsonl file and returns the highest event ID found.
// Returns 0, nil if the file does not exist or is empty.
func scanMaxEventID(eventsPath string) (int64, error) {
	f, err := os.Open(eventsPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open audit log %q: %w", eventsPath, err)
	}
	defer f.Close()

	var (
		reader  = bufio.NewReader(f)
		maxID   int64
		lineNum int
	)

	for {
		raw, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return 0, fmt.Errorf("read audit log %q: %w", eventsPath, readErr)
		}

		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			lineNum++
			var rec struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(trimmed, &rec); err != nil {
				return 0, fmt.Errorf("parse audit log %q line %d: %w", eventsPath, lineNum, err)
			}
			if rec.ID > maxID {
				maxID = rec.ID
			}
		}

		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	return maxID, nil
}
