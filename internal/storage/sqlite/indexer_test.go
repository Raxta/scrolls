package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

func setupIndexerFixture(t *testing.T) (string, *fsrepo.Repository, *DB) {
	t.Helper()

	dataDir := t.TempDir()
	repo, err := fsrepo.New(dataDir)
	if err != nil {
		t.Fatalf("fsrepo.New: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("repo.Init: %v", err)
	}

	dbPath := filepath.Join(repo.IndexDir(), "index.db")
	db, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	return dataDir, repo, db
}

func strPtr(s string) *string { return &s }

func writeAuditJSONL(t *testing.T, dataDir string, events []domain.AuditEvent) {
	t.Helper()
	auditPath := filepath.Join(dataDir, fsrepo.DirAudit, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(auditPath), 0o755); err != nil {
		t.Fatalf("mkdir audit dir: %v", err)
	}
	f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open audit file: %v", err)
	}
	defer f.Close()
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal audit event: %v", err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("write audit event: %v", err)
		}
	}
}

func writeArtifactFixture(t *testing.T, dataDir string, meta domain.ArtifactMeta, createBlob bool) {
	t.Helper()
	ticketDir := filepath.Join(dataDir, artifacts.DirArtifacts, meta.ProjectID, meta.TicketID)
	blobsDir := filepath.Join(ticketDir, artifacts.DirBlobs)
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs dir: %v", err)
	}
	if createBlob {
		blobAbs := filepath.Join(dataDir, filepath.FromSlash(meta.BlobPath))
		if err := os.WriteFile(blobAbs, []byte("artifact-bytes"), 0o644); err != nil {
			t.Fatalf("write blob: %v", err)
		}
	}
	manifestPath := filepath.Join(ticketDir, artifacts.FileManifest)
	f, err := os.OpenFile(manifestPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open manifest: %v", err)
	}
	defer f.Close()
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal artifact meta: %v", err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatalf("write manifest line: %v", err)
	}
}

func TestIndexerSyncOnStartupIncremental(t *testing.T) {
	ctx := context.Background()
	dataDir, repo, db := setupIndexerFixture(t)
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "demo",
		Prefix:    "DEMO",
		Title:     "Demo Project",
		Status:    domain.ProjectStatusActive,
		Body:      "Project overview referencing DEMO-001 and ADR-001.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}

	if _, _, err := repo.WriteADR(&domain.ADR{
		ID:        "ADR-001",
		Project:   "demo",
		Title:     "Use SQLite FTS5",
		Status:    domain.ADRStatusAccepted,
		Body:      "Decision details.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteADR: %v", err)
	}

	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:          "DEMO-001",
		Project:     "demo",
		Title:       "Initial ticket",
		Status:      domain.TicketStatusReady,
		Priority:    domain.TicketPriorityHigh,
		Labels:      []string{"backend", "sqlite"},
		RelatedADRs: []string{"ADR-001"},
		Body:        "See docs/guide for instructions.",
		CreatedAt:   baseTime,
		UpdatedAt:   baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-001: %v", err)
	}

	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-002",
		Project:   "demo",
		Title:     "Removable ticket",
		Status:    domain.TicketStatusBacklog,
		Priority:  domain.TicketPriorityLow,
		DependsOn: []string{"DEMO-001"},
		Body:      "Will be deleted from disk.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-002: %v", err)
	}

	if _, _, err := repo.WriteDoc(&domain.Doc{
		ID:        "docs/guide",
		Project:   "demo",
		Title:     "Developer Guide",
		Status:    domain.DocStatusActive,
		Tags:      []string{"onboarding"},
		Body:      "Guide body.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteDoc: %v", err)
	}

	writeArtifactFixture(t, dataDir, domain.ArtifactMeta{
		ArtifactID: "art_20261225T120000Z_aaaa1111",
		TicketUID:  "demo:ticket:DEMO-001",
		ProjectID:  "demo",
		TicketID:   "DEMO-001",
		Filename:   "proof.log",
		RelSource:  "tmp/proof.log",
		Kind:       domain.ArtifactKindLog,
		MimeType:   "text/plain",
		SizeBytes:  14,
		SHA256:     markdown.ComputeRevision([]byte("artifact-bytes")),
		BlobPath:   "_artifacts/demo/DEMO-001/blobs/art_20261225T120000Z_aaaa1111_proof.log",
		Caption:    "Test log",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  baseTime,
	}, true)

	writeAuditJSONL(t, dataDir, []domain.AuditEvent{
		{
			ID:        1,
			Timestamp: baseTime,
			Actor:     "harness-1",
			Role:      domain.RoleHarness,
			RunID:     "run-1",
			Action:    "create_ticket",
			EntityUID: "demo:ticket:DEMO-001",
		},
	})

	idx, err := NewIndexer(db, dataDir)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}

	// Track every os.ReadFile invocation performed by Indexer.
	var readMu sync.Mutex
	readCounts := make(map[string]int)
	idx.readFile = func(p string) ([]byte, error) {
		rel, relErr := filepath.Rel(dataDir, p)
		if relErr == nil {
			readMu.Lock()
			readCounts[filepath.ToSlash(rel)]++
			readMu.Unlock()
		}
		return os.ReadFile(p)
	}

	// First SyncOnStartup: indexes all 5 files, 1 artifact, 1 audit event.
	res1, err := idx.SyncOnStartup(ctx)
	if err != nil {
		t.Fatalf("SyncOnStartup #1: %v", err)
	}
	if res1.Indexed != 5 || res1.SkippedUnchanged != 0 || res1.Deleted != 0 {
		t.Fatalf("SyncOnStartup #1 = %+v, want Indexed=5 SkippedUnchanged=0 Deleted=0", res1)
	}
	if res1.ArtifactsIndexed != 1 || res1.AuditEventsReplayed != 1 || res1.ValidationErrors != 0 {
		t.Fatalf("SyncOnStartup #1 side counts = %+v, want Artifacts=1 Audit=1 Errors=0", res1)
	}

	// Reset read counter and run SyncOnStartup again with no disk changes.
	readCounts = make(map[string]int)
	res2, err := idx.SyncOnStartup(ctx)
	if err != nil {
		t.Fatalf("SyncOnStartup #2: %v", err)
	}
	if res2.Indexed != 0 || res2.SkippedUnchanged != 5 || res2.Deleted != 0 {
		t.Fatalf("SyncOnStartup #2 = %+v, want Indexed=0 SkippedUnchanged=5 Deleted=0", res2)
	}
	if len(readCounts) != 0 {
		t.Fatalf("expected 0 file reads on unchanged startup, got %v", readCounts)
	}

	// Now modify DEMO-001 (and bump mtime), add docs/new-doc, delete DEMO-002, append audit event #2.
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:          "DEMO-001",
		Project:     "demo",
		Title:       "Updated ticket title",
		Status:      domain.TicketStatusInProgress,
		Priority:    domain.TicketPriorityCritical,
		Labels:      []string{"backend"},
		RelatedADRs: []string{"ADR-001"},
		Body:        "Updated body with unique keyword xylophone.",
		CreatedAt:   baseTime,
		UpdatedAt:   baseTime.Add(time.Minute),
	}); err != nil {
		t.Fatalf("WriteTicket updated DEMO-001: %v", err)
	}
	// Ensure mtime_ns strictly changes even on coarse filesystem clocks.
	t1Abs := filepath.Join(dataDir, "projects", "demo", "tickets", "DEMO-001.md")
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(t1Abs, future, future); err != nil {
		t.Fatalf("Chtimes DEMO-001: %v", err)
	}

	if _, _, err := repo.WriteDoc(&domain.Doc{
		ID:        "docs/new-doc",
		Project:   "demo",
		Title:     "New Doc",
		Status:    domain.DocStatusDraft,
		Body:      "Brand new documentation.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteDoc new-doc: %v", err)
	}

	if err := os.Remove(filepath.Join(dataDir, "projects", "demo", "tickets", "DEMO-002.md")); err != nil {
		t.Fatalf("Remove DEMO-002: %v", err)
	}

	writeAuditJSONL(t, dataDir, []domain.AuditEvent{
		{
			ID:        2,
			Timestamp: baseTime.Add(time.Minute),
			Actor:     "agent-1",
			Role:      domain.RoleAgent,
			RunID:     "run-2",
			Action:    "update_ticket_status",
			EntityUID: "demo:ticket:DEMO-001",
		},
	})

	readCounts = make(map[string]int)
	res3, err := idx.SyncOnStartup(ctx)
	if err != nil {
		t.Fatalf("SyncOnStartup #3: %v", err)
	}
	if res3.Indexed != 2 || res3.SkippedUnchanged != 3 || res3.Deleted != 1 {
		t.Fatalf("SyncOnStartup #3 = %+v, want Indexed=2 SkippedUnchanged=3 Deleted=1", res3)
	}
	if res3.AuditEventsReplayed != 1 {
		t.Fatalf("SyncOnStartup #3 AuditEventsReplayed = %d, want 1", res3.AuditEventsReplayed)
	}
	if readCounts["projects/demo/project.md"] != 0 ||
		readCounts["projects/demo/adr/ADR-001.md"] != 0 ||
		readCounts["projects/demo/docs/guide.md"] != 0 {
		t.Fatalf("unchanged files were unexpectedly re-read: %v", readCounts)
	}
	if readCounts["projects/demo/tickets/DEMO-001.md"] != 1 || readCounts["projects/demo/docs/new-doc.md"] != 1 {
		t.Fatalf("expected modified/new files to be read once each, got: %v", readCounts)
	}

	// Verify deleted entity is gone from entities and FTS5.
	if _, err := db.GetEntity(ctx, "demo:ticket:DEMO-002"); err == nil {
		t.Fatalf("expected DEMO-002 to be NOT_FOUND after deletion, got nil")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeNotFound {
		t.Fatalf("expected DEMO-002 to be NOT_FOUND after deletion, got %v", err)
	}
	ftsHits, err := db.SearchFTS(ctx, SearchOptions{Query: "xylophone"})
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(ftsHits) != 1 || ftsHits[0].UID != "demo:ticket:DEMO-001" {
		t.Fatalf("expected FTS match for updated DEMO-001, got %+v", ftsHits)
	}

	// Verify audit events were replayed incrementally without duplicates.
	auditEvents, err := db.ListAuditEvents(ctx, ListAuditOptions{Ascending: true})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(auditEvents) != 2 || auditEvents[0].ID != 1 || auditEvents[1].ID != 2 {
		t.Fatalf("expected 2 audit events [1, 2], got %+v", auditEvents)
	}
}

func TestIndexerFullReindex1000FilesPerformance(t *testing.T) {
	ctx := context.Background()
	dataDir, repo, db := setupIndexerFixture(t)
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "perf",
		Prefix:    "PERF",
		Title:     "Performance Project",
		Status:    domain.ProjectStatusActive,
		Body:      "Performance test project.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}

	if _, _, err := repo.WriteADR(&domain.ADR{
		ID:        "ADR-001",
		Project:   "perf",
		Title:     "Architecture Baseline",
		Status:    domain.ADRStatusAccepted,
		Body:      "Baseline ADR.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteADR: %v", err)
	}

	// Write 998 tickets (total 1,000 markdown files including project.md and ADR-001.md).
	const ticketCount = 998
	ticketsDir := filepath.Join(dataDir, "projects", "perf", "tickets")
	for i := 1; i <= ticketCount; i++ {
		id := fmt.Sprintf("PERF-%04d", i)
		var deps []string
		if i > 1 {
			deps = []string{fmt.Sprintf("PERF-%04d", i-1)}
		}
		raw, err := markdown.FormatTicket(&domain.Ticket{
			ID:          id,
			Project:     "perf",
			Title:       fmt.Sprintf("Task %d for indexing benchmark", i),
			Status:      domain.TicketStatusReady,
			Priority:    domain.TicketPriorityMedium,
			Labels:      []string{"perf", "batch"},
			DependsOn:   deps,
			RelatedADRs: []string{"ADR-001"},
			Body:        fmt.Sprintf("Description for %s referencing ADR-001.", id),
			CreatedAt:   baseTime,
			UpdatedAt:   baseTime,
		})
		if err != nil {
			t.Fatalf("FormatTicket %s: %v", id, err)
		}
		if err := os.WriteFile(filepath.Join(ticketsDir, id+".md"), raw, 0o644); err != nil {
			t.Fatalf("WriteFile %s: %v", id, err)
		}
	}

	writeArtifactFixture(t, dataDir, domain.ArtifactMeta{
		ArtifactID: "art_20261225T120000Z_beef0001",
		TicketUID:  "perf:ticket:PERF-0001",
		ProjectID:  "perf",
		TicketID:   "PERF-0001",
		Filename:   "bench.txt",
		RelSource:  "bench.txt",
		Kind:       domain.ArtifactKindReport,
		MimeType:   "text/plain",
		SizeBytes:  14,
		SHA256:     markdown.ComputeRevision([]byte("artifact-bytes")),
		BlobPath:   "_artifacts/perf/PERF-0001/blobs/art_20261225T120000Z_beef0001_bench.txt",
		Caption:    "Benchmark report",
		Actor:      "agent-1",
		RunID:      "run-perf",
		CreatedAt:  baseTime,
	}, true)

	auditBatch := make([]domain.AuditEvent, 50)
	for i := range auditBatch {
		auditBatch[i] = domain.AuditEvent{
			ID:        int64(i + 1),
			Timestamp: baseTime,
			Actor:     "harness",
			Role:      domain.RoleHarness,
			RunID:     "run-perf",
			Action:    "create_ticket",
			EntityUID: fmt.Sprintf("perf:ticket:PERF-%04d", i+1),
		}
	}
	writeAuditJSONL(t, dataDir, auditBatch)

	idx, err := NewIndexer(db, dataDir)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}

	res, err := idx.FullReindex(ctx)
	if err != nil {
		t.Fatalf("FullReindex: %v", err)
	}

	if res.Indexed != 1000 {
		t.Fatalf("Indexed = %d, want 1000", res.Indexed)
	}
	if res.ArtifactsIndexed != 1 {
		t.Fatalf("ArtifactsIndexed = %d, want 1", res.ArtifactsIndexed)
	}
	if res.AuditEventsReplayed != 50 {
		t.Fatalf("AuditEventsReplayed = %d, want 50", res.AuditEventsReplayed)
	}
	if res.ValidationErrors != 0 {
		t.Fatalf("ValidationErrors = %d, want 0", res.ValidationErrors)
	}
	budget := 2 * time.Second
	if raceDetectorEnabled {
		budget = 10 * time.Second
	}
	if res.Duration >= budget {
		t.Fatalf("FullReindex for 1000 files took %v, exceeds %v budget", res.Duration, budget)
	}
	t.Logf("FullReindex 1000 files completed in %v", res.Duration)

	// Verify FTS5 works after bulk insert.
	hits, err := db.SearchFTS(ctx, SearchOptions{Query: "PERF-0500"})
	if err != nil {
		t.Fatalf("SearchFTS: %v", err)
	}
	if len(hits) == 0 {
		t.Fatalf("expected FTS5 search hit for PERF-0500")
	}
}

func TestIndexerIsolatesValidationErrors(t *testing.T) {
	ctx := context.Background()
	dataDir, repo, db := setupIndexerFixture(t)
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "demo",
		Prefix:    "DEMO",
		Title:     "Demo",
		Status:    domain.ProjectStatusActive,
		Body:      "Overview.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}

	// Valid ticket.
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-001",
		Project:   "demo",
		Title:     "Valid ticket",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityMedium,
		Body:      "Valid body.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-001: %v", err)
	}

	// 1. Invalid YAML file.
	badYAMLPath := filepath.Join(dataDir, "projects", "demo", "tickets", "DEMO-002.md")
	if err := os.WriteFile(badYAMLPath, []byte("---\ntype: ticket\nid: [unterminated\n---\nbody\n"), 0o644); err != nil {
		t.Fatalf("write invalid yaml: %v", err)
	}

	// 2. ID mismatch with file path.
	mismatchPath := filepath.Join(dataDir, "projects", "demo", "tickets", "DEMO-003.md")
	mismatchContent := `---
type: ticket
id: DEMO-999
project: demo
title: "Mismatched ID"
status: ready
priority: medium
assignee: null
requires_evidence: false
labels: []
depends_on: []
related_adrs: []
created_at: 2026-12-25T12:00:00Z
updated_at: 2026-12-25T12:00:00Z
---

Body.
`
	if err := os.WriteFile(mismatchPath, []byte(mismatchContent), 0o644); err != nil {
		t.Fatalf("write mismatch file: %v", err)
	}

	// 3. Missing artifact blob (alongside one valid artifact in the same manifest).
	writeArtifactFixture(t, dataDir, domain.ArtifactMeta{
		ArtifactID: "art_20261225T120000Z_good0001",
		TicketUID:  "demo:ticket:DEMO-001",
		ProjectID:  "demo",
		TicketID:   "DEMO-001",
		Filename:   "ok.txt",
		RelSource:  "ok.txt",
		Kind:       domain.ArtifactKindLog,
		MimeType:   "text/plain",
		SizeBytes:  14,
		SHA256:     markdown.ComputeRevision([]byte("artifact-bytes")),
		BlobPath:   "_artifacts/demo/DEMO-001/blobs/art_20261225T120000Z_good0001_ok.txt",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  baseTime,
	}, true)
	writeArtifactFixture(t, dataDir, domain.ArtifactMeta{
		ArtifactID: "art_20261225T120000Z_miss0002",
		TicketUID:  "demo:ticket:DEMO-001",
		ProjectID:  "demo",
		TicketID:   "DEMO-001",
		Filename:   "missing.png",
		RelSource:  "missing.png",
		Kind:       domain.ArtifactKindScreenshot,
		MimeType:   "image/png",
		SizeBytes:  1234,
		SHA256:     "222",
		BlobPath:   "_artifacts/demo/DEMO-001/blobs/art_20261225T120000Z_miss0002_missing.png",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  baseTime,
	}, false)

	// 4. Asymmetric ADR supersedes/superseded_by pair.
	if _, _, err := repo.WriteADR(&domain.ADR{
		ID:        "ADR-001",
		Project:   "demo",
		Title:     "Old ADR",
		Status:    domain.ADRStatusAccepted,
		Body:      "Old decision without superseded_by.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteADR ADR-001: %v", err)
	}
	if _, _, err := repo.WriteADR(&domain.ADR{
		ID:         "ADR-002",
		Project:    "demo",
		Title:      "New ADR",
		Status:     domain.ADRStatusAccepted,
		Supersedes: strPtr("ADR-001"),
		Body:       "Claims to supersede ADR-001.",
		CreatedAt:  baseTime,
		UpdatedAt:  baseTime,
	}); err != nil {
		t.Fatalf("WriteADR ADR-002: %v", err)
	}

	idx, err := NewIndexer(db, dataDir)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}

	res, err := idx.FullReindex(ctx)
	if err != nil {
		t.Fatalf("FullReindex: %v", err)
	}

	// Valid entities (project + DEMO-001 + ADR-001 + ADR-002 = 4) and 1 valid artifact must still be indexed.
	if res.Indexed != 4 {
		t.Fatalf("Indexed = %d, want 4", res.Indexed)
	}
	if res.ArtifactsIndexed != 1 {
		t.Fatalf("ArtifactsIndexed = %d, want 1", res.ArtifactsIndexed)
	}

	stats, err := db.GetHealthStats(ctx)
	if err != nil {
		t.Fatalf("GetHealthStats: %v", err)
	}

	errByPath := make(map[string]ValidationErrorRecord, len(stats.ValidationErrors))
	for _, ve := range stats.ValidationErrors {
		errByPath[ve.FilePath] = ve
	}

	if ve, ok := errByPath["projects/demo/tickets/DEMO-002.md"]; !ok || ve.ErrorCode != "invalid_yaml" {
		t.Fatalf("expected invalid_yaml for DEMO-002.md, got %+v (all: %+v)", ve, stats.ValidationErrors)
	}
	if ve, ok := errByPath["projects/demo/tickets/DEMO-003.md"]; !ok || ve.ErrorCode != "id_path_mismatch" {
		t.Fatalf("expected id_path_mismatch for DEMO-003.md, got %+v (all: %+v)", ve, stats.ValidationErrors)
	}
	if ve, ok := errByPath["_artifacts/demo/DEMO-001/blobs/art_20261225T120000Z_miss0002_missing.png"]; !ok || ve.ErrorCode != "missing_artifact_blob" {
		t.Fatalf("expected missing_artifact_blob, got %+v (all: %+v)", ve, stats.ValidationErrors)
	}
	if ve, ok := errByPath["projects/demo/adr/ADR-002.md"]; !ok || ve.ErrorCode != "asymmetric_supersedes" {
		t.Fatalf("expected asymmetric_supersedes for ADR-002.md, got %+v (all: %+v)", ve, stats.ValidationErrors)
	}

	// Fix DEMO-002.md and run SyncOnStartup: error should clear and DEMO-002 should be indexed.
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-002",
		Project:   "demo",
		Title:     "Fixed ticket",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityMedium,
		Body:      "Now valid.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket fixed DEMO-002: %v", err)
	}

	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatalf("SyncOnStartup after fix: %v", err)
	}
	if _, err := db.GetEntity(ctx, "demo:ticket:DEMO-002"); err != nil {
		t.Fatalf("expected DEMO-002 to be indexed after fix: %v", err)
	}
	statsAfter, err := db.GetHealthStats(ctx)
	if err != nil {
		t.Fatalf("GetHealthStats after fix: %v", err)
	}
	for _, ve := range statsAfter.ValidationErrors {
		if ve.FilePath == "projects/demo/tickets/DEMO-002.md" {
			t.Fatalf("expected DEMO-002 validation error to be cleared, still present: %+v", ve)
		}
	}
}

func TestIndexerValidateCyclesAndBrokenLinks(t *testing.T) {
	ctx := context.Background()
	dataDir, repo, db := setupIndexerFixture(t)
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "demo",
		Prefix:    "DEMO",
		Title:     "Demo",
		Status:    domain.ProjectStatusActive,
		Body:      "Overview.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}

	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-001",
		Project:   "demo",
		Title:     "Ticket 1",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityMedium,
		Body:      "Clean body.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-001: %v", err)
	}

	idx, err := NewIndexer(db, dataDir)
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}

	// Verify that prose mentions of non-existent example doc paths (e.g. docs/example/path)
	// do not trigger broken_link validation errors, while frontmatter links still do.
	if _, _, err := repo.WriteDoc(&domain.Doc{
		ID:        "docs/guide",
		Project:   "demo",
		Title:     "Guide",
		Status:    domain.DocStatusActive,
		Body:      "Example path syntax: `docs/example/not-created`.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteDoc guide: %v", err)
	}

	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatalf("FullReindex clean: %v", err)
	}
	cleanReport, err := idx.Validate(ctx)
	if err != nil {
		t.Fatalf("Validate clean: %v", err)
	}
	if !cleanReport.Valid() {
		t.Fatalf("expected clean report to be valid, got issues: %+v", cleanReport.Issues)
	}

	// Introduce a depends_on cycle (DEMO-001 <-> DEMO-002) and a broken ADR link (ADR-999).
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:          "DEMO-001",
		Project:     "demo",
		Title:       "Ticket 1",
		Status:      domain.TicketStatusReady,
		Priority:    domain.TicketPriorityMedium,
		DependsOn:   []string{"DEMO-002"},
		RelatedADRs: []string{"ADR-999"},
		Body:        "Cyclic and broken.",
		CreatedAt:   baseTime,
		UpdatedAt:   baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-001 cycle: %v", err)
	}
	if _, _, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-002",
		Project:   "demo",
		Title:     "Ticket 2",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityMedium,
		DependsOn: []string{"DEMO-001"},
		Body:      "Depends back on DEMO-001.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteTicket DEMO-002 cycle: %v", err)
	}

	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatalf("FullReindex broken: %v", err)
	}
	report, err := idx.Validate(ctx)
	if err != nil {
		t.Fatalf("Validate broken: %v", err)
	}
	if report.Valid() {
		t.Fatalf("expected validation to fail on cycle and broken link")
	}

	var hasCycle, hasBrokenLink bool
	for _, iss := range report.Issues {
		if iss.Category == "dependency_cycle" {
			hasCycle = true
		}
		if iss.Category == "broken_link" && iss.UID == "demo:ticket:DEMO-001" {
			hasBrokenLink = true
		}
	}
	if !hasCycle {
		t.Errorf("expected dependency_cycle issue, got %+v", report.Issues)
	}
	if !hasBrokenLink {
		t.Errorf("expected broken_link issue for DEMO-001, got %+v", report.Issues)
	}
}

func TestIndexerDirtyWorkerRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dataDir, repo, db := setupIndexerFixture(t)
	baseTime := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if _, _, err := repo.WriteProject(&domain.Project{
		ID:        "demo",
		Prefix:    "DEMO",
		Title:     "Demo",
		Status:    domain.ProjectStatusActive,
		Body:      "Overview.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	}); err != nil {
		t.Fatalf("WriteProject: %v", err)
	}

	idx, err := NewIndexer(db, dataDir, WithDirtyRetryInterval(20*time.Millisecond))
	if err != nil {
		t.Fatalf("NewIndexer: %v", err)
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatalf("SyncOnStartup: %v", err)
	}

	idx.StartDirtyWorker(ctx)
	defer idx.StopDirtyWorker()

	// Write a ticket directly to disk without updating SQLite, then mark dirty.
	_, relPath, err := repo.WriteTicket(&domain.Ticket{
		ID:        "DEMO-010",
		Project:   "demo",
		Title:     "Dirty recovered ticket",
		Status:    domain.TicketStatusInProgress,
		Priority:  domain.TicketPriorityHigh,
		Body:      "Recovered asynchronously.",
		CreatedAt: baseTime,
		UpdatedAt: baseTime,
	})
	if err != nil {
		t.Fatalf("WriteTicket: %v", err)
	}

	idx.MarkDirty(relPath)

	deadline := time.Now().Add(2 * time.Second)
	for {
		ent, err := db.GetEntity(ctx, "demo:ticket:DEMO-010")
		if err == nil && ent.Title == "Dirty recovered ticket" && idx.DirtyCount() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for dirty worker to index DEMO-010 (dirtyCount=%d, err=%v)", idx.DirtyCount(), err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Remove the file on disk and mark dirty -> worker should delete it from SQLite.
	if err := os.Remove(filepath.Join(dataDir, filepath.FromSlash(relPath))); err != nil {
		t.Fatalf("remove ticket: %v", err)
	}
	idx.MarkDirty(relPath)

	deadline = time.Now().Add(2 * time.Second)
	for {
		_, err := db.GetEntity(ctx, "demo:ticket:DEMO-010")
		if code, ok := domain.ErrorCodeOf(err); ok && code == domain.ErrCodeNotFound && idx.DirtyCount() == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for dirty worker to remove deleted DEMO-010 (dirtyCount=%d, err=%v)", idx.DirtyCount(), err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
