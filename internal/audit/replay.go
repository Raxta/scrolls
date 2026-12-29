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
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

// DefaultReplayBatchSize is the default number of audit events inserted per SQLite transaction during replay.
const DefaultReplayBatchSize = 500

// ReplayResult summarizes the outcome of a ReplayToSQLite operation.
type ReplayResult struct {
	LastExistingID int64
	Replayed       int
	Skipped        int
	MaxID          int64
}

// ReplayFromDataDir replays <data-dir>/_audit/events.jsonl into db in batches.
func ReplayFromDataDir(ctx context.Context, dataDir string, db *sqlite.DB, batchSize int) (ReplayResult, error) {
	if strings.TrimSpace(dataDir) == "" {
		return ReplayResult{}, domain.NewValidationError("data_dir", "empty", "data_dir must not be empty")
	}
	return ReplayToSQLite(ctx, EventsFilePath(dataDir), db, batchSize)
}

// ReplayToSQLite queries MAX(id) from audit_events and streams subsequent entries
// from eventsPath into SQLite in batches without creating duplicates.
// If eventsPath does not exist, ReplayToSQLite succeeds with zero replayed events.
func ReplayToSQLite(ctx context.Context, eventsPath string, db *sqlite.DB, batchSize int) (ReplayResult, error) {
	if strings.TrimSpace(eventsPath) == "" {
		return ReplayResult{}, domain.NewValidationError("events_path", "empty", "events.jsonl path must not be empty")
	}
	if db == nil {
		return ReplayResult{}, domain.NewValidationError("db", "nil", "sqlite database must not be nil")
	}
	if batchSize <= 0 {
		batchSize = DefaultReplayBatchSize
	}

	lastExistingID, err := db.MaxAuditEventID(ctx)
	if err != nil {
		return ReplayResult{}, fmt.Errorf("query max audit event id: %w", err)
	}

	res := ReplayResult{
		LastExistingID: lastExistingID,
		MaxID:          lastExistingID,
	}

	f, err := os.Open(eventsPath)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("open audit log %q: %w", eventsPath, err)
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	batch := make([]domain.AuditEvent, 0, batchSize)
	seen := make(map[int64]struct{})
	lineNum := 0

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := db.InsertAuditEventsTx(ctx, batch); err != nil {
			return fmt.Errorf("insert audit replay batch: %w", err)
		}
		res.Replayed += len(batch)
		batch = batch[:0]
		return nil
	}

	for {
		raw, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return res, fmt.Errorf("read audit log %q: %w", eventsPath, readErr)
		}

		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 {
			lineNum++
			var ev domain.AuditEvent
			if err := json.Unmarshal(trimmed, &ev); err != nil {
				return res, fmt.Errorf("parse audit log %q line %d: %w", eventsPath, lineNum, err)
			}

			if ev.ID > res.MaxID {
				res.MaxID = ev.ID
			}

			if ev.ID > 0 {
				if ev.ID <= lastExistingID {
					res.Skipped++
					if errors.Is(readErr, io.EOF) {
						break
					}
					continue
				}
				if _, dup := seen[ev.ID]; dup {
					res.Skipped++
					if errors.Is(readErr, io.EOF) {
						break
					}
					continue
				}
				seen[ev.ID] = struct{}{}
			}

			batch = append(batch, ev)
			if len(batch) >= batchSize {
				if err := flushBatch(); err != nil {
					return res, err
				}
			}
		}

		if errors.Is(readErr, io.EOF) {
			break
		}
	}

	if err := flushBatch(); err != nil {
		return res, err
	}

	return res, nil
}
