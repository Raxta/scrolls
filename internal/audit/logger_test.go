package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func TestLoggerFailedReceipt(t *testing.T) {
	for _, step := range []string{"sync", "close", "external"} {
		t.Run(step, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			logger, err := NewLogger(ctx, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			ev := domain.AuditEvent{Action: "doc.create", Actor: "writer", RunID: "run", EntityUID: "demo:doc:docs/test"}
			if _, err := logger.Log(ctx, ev); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(logger.EventsPath())
			if err != nil {
				t.Fatal(err)
			}
			fail := errors.New("sync failure")
			logger, err = NewLogger(ctx, dir, nil, withSyncFunc(func(f *os.File) error {
				switch step {
				case "close":
					return f.Close()
				case "external":
					if _, err := f.WriteString("external bytes"); err != nil {
						t.Fatal(err)
					}
				}
				return fail
			}))
			if err != nil {
				t.Fatal(err)
			}
			ev.Details = map[string]any{"operation_id": "unsaved"}
			saved, err := logger.Log(ctx, ev)
			if err == nil || saved.ID != 0 || logger.LastID() != 1 {
				t.Fatalf("reported failed write as saved: %+v %v", saved, err)
			}
			raw, err := os.ReadFile(logger.EventsPath())
			if err != nil {
				t.Fatal(err)
			}
			if step == "external" {
				if !bytes.HasSuffix(raw, []byte("external bytes")) {
					t.Fatal("removed independently appended data")
				}
				return
			}
			if !bytes.Equal(raw, before) {
				t.Fatalf("failed receipt remained visible: %q", raw)
			}
			reopened, err := NewLogger(ctx, dir, nil)
			if err != nil || reopened.LastID() != 1 {
				t.Fatalf("wrong ID on restart: %v", err)
			}
		})
	}
}

func openTestDB(t *testing.T, path string) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("sqlite.Open(%q): %v", path, err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func TestLogger_LogMonotonicSyncedAndMirrored(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db := openTestDB(t, filepath.Join(dataDir, "_index", "index.db"))

	var syncCalls atomic.Int64
	fixedTime := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	logger, err := NewLogger(
		ctx,
		dataDir,
		db,
		WithNowFunc(func() time.Time { return fixedTime }),
		withSyncFunc(func(f *os.File) error {
			syncCalls.Add(1)
			return f.Sync()
		}),
	)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	ev1, err := logger.Log(ctx, domain.AuditEvent{
		Actor:     "harness-1",
		Role:      domain.RoleHarness,
		RunID:     "run_001",
		Action:    "ticket.create",
		EntityUID: "scrolls:ticket:SCROLLS-001",
		NewRev:    "rev1",
		Details:   map[string]any{"status": "ready"},
	})
	if err != nil {
		t.Fatalf("Log(1): %v", err)
	}
	if ev1.ID != 1 {
		t.Fatalf("expected ev1.ID=1, got %d", ev1.ID)
	}
	if !ev1.Timestamp.Equal(fixedTime) {
		t.Fatalf("expected ev1.Timestamp=%v, got %v", fixedTime, ev1.Timestamp)
	}

	ev2, err := logger.Log(ctx, domain.AuditEvent{
		Actor:     "agent-1",
		Role:      domain.RoleAgent,
		RunID:     "run_002",
		Action:    "ticket.set_status",
		EntityUID: "scrolls:ticket:SCROLLS-001",
		PrevRev:   "rev1",
		NewRev:    "rev2",
		Details:   map[string]any{"from": "ready", "to": "in_progress"},
	})
	if err != nil {
		t.Fatalf("Log(2): %v", err)
	}
	if ev2.ID != 2 {
		t.Fatalf("expected ev2.ID=2, got %d", ev2.ID)
	}

	// Default empty role to system.
	ev3, err := logger.Log(ctx, domain.AuditEvent{
		Actor:     "indexer",
		RunID:     "run_sys",
		Action:    "index.sync",
		EntityUID: "scrolls:project:scrolls",
	})
	if err != nil {
		t.Fatalf("Log(3): %v", err)
	}
	if ev3.ID != 3 || ev3.Role != domain.RoleSystem {
		t.Fatalf("expected ev3 ID=3 Role=system, got ID=%d Role=%q", ev3.ID, ev3.Role)
	}

	if got := syncCalls.Load(); got != 3 {
		t.Fatalf("expected 3 Sync() calls, got %d", got)
	}
	if got := logger.LastID(); got != 3 {
		t.Fatalf("expected LastID=3, got %d", got)
	}

	// Verify _audit/events.jsonl content and LF line endings.
	raw, err := os.ReadFile(logger.EventsPath())
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	if strings.Contains(string(raw), "\r\n") {
		t.Fatalf("events.jsonl must use LF line endings, found CRLF")
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines, got %d", len(lines))
	}
	for i, line := range lines {
		var parsed domain.AuditEvent
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			t.Fatalf("unmarshal line %d: %v", i+1, err)
		}
		if parsed.ID != int64(i+1) {
			t.Fatalf("line %d: expected id=%d, got %d", i+1, i+1, parsed.ID)
		}
	}

	// Verify synchronous mirror in SQLite audit_events.
	stored, err := db.ListAuditEvents(ctx, sqlite.ListAuditOptions{Ascending: true, Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("expected 3 rows in audit_events, got %d", len(stored))
	}
	if stored[0].Action != "ticket.create" || stored[1].PrevRev != "rev1" || stored[1].NewRev != "rev2" {
		t.Fatalf("unexpected mirrored audit rows: %+v", stored)
	}
	if stored[1].Details["to"] != "in_progress" {
		t.Fatalf("expected mirrored details[to]=in_progress, got %#v", stored[1].Details)
	}
}

func TestLogger_MonotonicAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "_index", "index.db")

	db1 := openTestDB(t, dbPath)
	logger1, err := NewLogger(ctx, dataDir, db1)
	if err != nil {
		t.Fatalf("NewLogger(1): %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, err := logger1.Log(ctx, domain.AuditEvent{
			Actor:     "agent-1",
			Role:      domain.RoleAgent,
			RunID:     "run_1",
			Action:    "ticket.worklog",
			EntityUID: "scrolls:ticket:SCROLLS-007",
		}); err != nil {
			t.Fatalf("Log(%d): %v", i+1, err)
		}
	}

	// Re-open logger on the same dataDir (with db=nil to ensure events.jsonl alone preserves monotonicity).
	logger2, err := NewLogger(ctx, dataDir, nil)
	if err != nil {
		t.Fatalf("NewLogger(2): %v", err)
	}
	ev5, err := logger2.Log(ctx, domain.AuditEvent{
		Actor:     "harness-1",
		Role:      domain.RoleHarness,
		RunID:     "run_2",
		Action:    "ticket.done",
		EntityUID: "scrolls:ticket:SCROLLS-007",
	})
	if err != nil {
		t.Fatalf("Log(5): %v", err)
	}
	if ev5.ID != 5 {
		t.Fatalf("expected ID=5 after restart, got %d", ev5.ID)
	}
}

func TestLogger_ValidationErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := NewLogger(ctx, "   ", nil); err == nil {
		t.Fatalf("expected error for empty dataDir")
	}

	logger, err := NewLogger(ctx, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	if _, err := logger.Log(ctx, domain.AuditEvent{Actor: "a", Role: domain.RoleAgent}); err == nil {
		t.Fatalf("expected error for empty action")
	}
	if _, err := logger.Log(ctx, domain.AuditEvent{Actor: "a", Role: domain.Role("invalid"), Action: "x"}); err == nil {
		t.Fatalf("expected error for invalid role")
	}
}

func TestLogger_ConcurrentLog(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db := openTestDB(t, filepath.Join(dataDir, "_index", "index.db"))

	logger, err := NewLogger(ctx, dataDir, db)
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	const workers = 8
	const perWorker = 10
	const total = workers * perWorker

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		ids  = make(map[int64]bool, total)
		errs []error
	)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				ev, err := logger.Log(ctx, domain.AuditEvent{
					Actor:     "agent-concurrent",
					Role:      domain.RoleAgent,
					RunID:     "run_conc",
					Action:    "ticket.update",
					EntityUID: "scrolls:ticket:SCROLLS-007",
					Details:   map[string]any{"worker": workerID, "iter": i},
				})
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				} else {
					ids[ev.ID] = true
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("concurrent Log errors: %v", errs[0])
	}
	if len(ids) != total {
		t.Fatalf("expected %d unique IDs, got %d", total, len(ids))
	}
	for id := int64(1); id <= total; id++ {
		if !ids[id] {
			t.Fatalf("missing monotonic ID %d", id)
		}
	}

	stored, err := db.ListAuditEvents(ctx, sqlite.ListAuditOptions{Ascending: true, Limit: total + 10})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(stored) != total {
		t.Fatalf("expected %d mirrored events in SQLite, got %d", total, len(stored))
	}
}
