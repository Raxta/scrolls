package audit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func TestReplayToSQLite_IncrementalAndIdempotent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db := openTestDB(t, filepath.Join(dataDir, "_index", "index.db"))

	// Write 3 events mirrored into SQLite.
	loggerWithDB, err := NewLogger(ctx, dataDir, db)
	if err != nil {
		t.Fatalf("NewLogger(with DB): %v", err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := loggerWithDB.Log(ctx, domain.AuditEvent{
			Actor:     "harness-1",
			Role:      domain.RoleHarness,
			RunID:     "run_init",
			Action:    "ticket.create",
			EntityUID: fmt.Sprintf("scrolls:ticket:SCROLLS-%03d", i),
		}); err != nil {
			t.Fatalf("Log(%d): %v", i, err)
		}
	}

	// Write 12 more events ONLY to events.jsonl (simulating SQLite lag / offline writes).
	loggerFileOnly, err := NewLogger(ctx, dataDir, nil)
	if err != nil {
		t.Fatalf("NewLogger(file only): %v", err)
	}
	for i := 4; i <= 15; i++ {
		if _, err := loggerFileOnly.Log(ctx, domain.AuditEvent{
			Actor:     "agent-1",
			Role:      domain.RoleAgent,
			RunID:     "run_delta",
			Action:    "ticket.worklog",
			EntityUID: fmt.Sprintf("scrolls:ticket:SCROLLS-%03d", i),
			Details:   map[string]any{"seq": i},
		}); err != nil {
			t.Fatalf("Log(%d): %v", i, err)
		}
	}

	// Replay with a small batch size (4) to exercise multi-batch flushing.
	res, err := ReplayToSQLite(ctx, loggerWithDB.EventsPath(), db, 4)
	if err != nil {
		t.Fatalf("ReplayToSQLite(1): %v", err)
	}
	if res.LastExistingID != 3 || res.Skipped != 3 || res.Replayed != 12 || res.MaxID != 15 {
		t.Fatalf("unexpected ReplayResult: %+v", res)
	}

	// Verify 15 total rows, no duplicates.
	rows, err := db.ListAuditEvents(ctx, sqlite.ListAuditOptions{Ascending: true, Limit: 100})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(rows) != 15 {
		t.Fatalf("expected 15 audit_events rows, got %d", len(rows))
	}
	for i, ev := range rows {
		if ev.ID != int64(i+1) {
			t.Fatalf("row[%d]: expected id=%d, got %d", i, i+1, ev.ID)
		}
	}

	// Re-running replay must be a no-op with zero duplicates.
	res2, err := ReplayToSQLite(ctx, loggerWithDB.EventsPath(), db, 4)
	if err != nil {
		t.Fatalf("ReplayToSQLite(2): %v", err)
	}
	if res2.LastExistingID != 15 || res2.Skipped != 15 || res2.Replayed != 0 || res2.MaxID != 15 {
		t.Fatalf("unexpected second ReplayResult: %+v", res2)
	}
}

func TestReplayToSQLite_FullRecoveryAfterDeletingIndexDB(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "_index", "index.db")

	db1, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open(1): %v", err)
	}

	baseTime := time.Date(2026, 12, 25, 19, 0, 0, 0, time.UTC)
	var step int
	logger, err := NewLogger(ctx, dataDir, db1, WithNowFunc(func() time.Time {
		step++
		return baseTime.Add(time.Duration(step) * time.Second)
	}))
	if err != nil {
		_ = db1.Close()
		t.Fatalf("NewLogger: %v", err)
	}

	const totalEvents = 25
	expected := make([]domain.AuditEvent, 0, totalEvents)
	for i := 1; i <= totalEvents; i++ {
		role := domain.RoleAgent
		if i%2 == 0 {
			role = domain.RoleHarness
		}
		ev, err := logger.Log(ctx, domain.AuditEvent{
			Actor:     fmt.Sprintf("actor-%d", i%3),
			Role:      role,
			RunID:     fmt.Sprintf("run_%02d", i%5),
			Action:    "ticket.set_status",
			EntityUID: fmt.Sprintf("scrolls:ticket:SCROLLS-%03d", i),
			PrevRev:   fmt.Sprintf("prev_%d", i),
			NewRev:    fmt.Sprintf("new_%d", i),
			Details: map[string]any{
				"index": float64(i),
				"note":  fmt.Sprintf("event #%d", i),
			},
		})
		if err != nil {
			_ = db1.Close()
			t.Fatalf("Log(%d): %v", i, err)
		}
		expected = append(expected, ev)
	}

	if err := db1.Close(); err != nil {
		t.Fatalf("db1.Close: %v", err)
	}

	// Completely delete index.db (and any WAL/SHM sidecar files).
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := dbPath + suffix
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove %q: %v", p, err)
		}
	}

	// Open a brand new empty index.db and replay from _audit/events.jsonl.
	db2 := openTestDB(t, dbPath)
	res, err := ReplayFromDataDir(ctx, dataDir, db2, 7)
	if err != nil {
		t.Fatalf("ReplayFromDataDir: %v", err)
	}
	if res.LastExistingID != 0 || res.Skipped != 0 || res.Replayed != totalEvents || res.MaxID != totalEvents {
		t.Fatalf("unexpected full recovery ReplayResult: %+v", res)
	}

	restored, err := db2.ListAuditEvents(ctx, sqlite.ListAuditOptions{Ascending: true, Limit: 100})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(restored) != len(expected) {
		t.Fatalf("expected %d restored events, got %d", len(expected), len(restored))
	}

	for i := range expected {
		want := expected[i]
		got := restored[i]
		if got.ID != want.ID ||
			!got.Timestamp.Equal(want.Timestamp) ||
			got.Actor != want.Actor ||
			got.Role != want.Role ||
			got.RunID != want.RunID ||
			got.Action != want.Action ||
			got.EntityUID != want.EntityUID ||
			got.PrevRev != want.PrevRev ||
			got.NewRev != want.NewRev ||
			got.Details["note"] != want.Details["note"] {
			t.Fatalf("event[%d] mismatch:\nwant=%+v\ngot =%+v", i, want, got)
		}
	}
}

func TestReplayToSQLite_MissingFileAndMalformedJSON(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db := openTestDB(t, ":memory:")

	// Missing events.jsonl is a clean no-op.
	res, err := ReplayFromDataDir(ctx, dataDir, db, 10)
	if err != nil {
		t.Fatalf("ReplayFromDataDir(missing): %v", err)
	}
	if res.Replayed != 0 || res.Skipped != 0 || res.MaxID != 0 {
		t.Fatalf("unexpected ReplayResult for missing file: %+v", res)
	}

	// Duplicate IDs in JSONL should be skipped without error.
	eventsPath := EventsFilePath(dataDir)
	if err := os.MkdirAll(filepath.Dir(eventsPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	dupContent := strings.Join([]string{
		`{"id":1,"timestamp":"2026-12-25T19:00:00Z","actor":"a","role":"agent","run_id":"r1","action":"ticket.create","entity_uid":"scrolls:ticket:SCROLLS-001"}`,
		`{"id":1,"timestamp":"2026-12-25T19:00:00Z","actor":"a","role":"agent","run_id":"r1","action":"ticket.create","entity_uid":"scrolls:ticket:SCROLLS-001"}`,
		`{"id":2,"timestamp":"2026-12-25T19:00:01Z","actor":"a","role":"agent","run_id":"r1","action":"ticket.update","entity_uid":"scrolls:ticket:SCROLLS-001"}`,
		"",
	}, "\n")
	if err := os.WriteFile(eventsPath, []byte(dupContent), 0o644); err != nil {
		t.Fatalf("write dup events.jsonl: %v", err)
	}

	res, err = ReplayToSQLite(ctx, eventsPath, db, 10)
	if err != nil {
		t.Fatalf("ReplayToSQLite(dup): %v", err)
	}
	if res.Replayed != 2 || res.Skipped != 1 {
		t.Fatalf("expected Replayed=2 Skipped=1, got %+v", res)
	}

	// Malformed JSON returns error with line number.
	badPath := filepath.Join(dataDir, "_audit", "bad.jsonl")
	if err := os.WriteFile(badPath, []byte("{not valid json}\n"), 0o644); err != nil {
		t.Fatalf("write bad.jsonl: %v", err)
	}
	if _, err := ReplayToSQLite(ctx, badPath, db, 10); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("expected parse error mentioning line 1, got %v", err)
	}
}
