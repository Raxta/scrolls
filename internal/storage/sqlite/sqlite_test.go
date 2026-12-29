package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
)

func openTestDB(t *testing.T) *DB {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "_index", "index.db")
	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func TestOpenFileDBPragmasAndSchema(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "_index", "index.db")

	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var journalMode string
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA journal_mode;`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var synchronous int
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA synchronous;`).Scan(&synchronous); err != nil {
		t.Fatalf("PRAGMA synchronous: %v", err)
	}
	if synchronous != 1 { // 1 == NORMAL
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", synchronous)
	}

	var foreignKeys int
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA foreign_keys;`).Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d, want 1 (ON)", foreignKeys)
	}

	var busyTimeout int
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA busy_timeout;`).Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busyTimeout)
	}

	// Verify all required tables exist.
	expectedTables := []string{
		"entities",
		"entity_tags",
		"entity_links",
		"entity_headings",
		"project_aliases",
		"link_occurrences",
		"artifact_issues",
		"entities_fts",
		"ticket_artifacts",
		"validation_errors",
		"audit_events",
	}
	for _, tbl := range expectedTables {
		var name string
		err := db.SQL().QueryRowContext(
			ctx,
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?;`,
			tbl,
		).Scan(&name)
		if err != nil || name != tbl {
			t.Fatalf("expected table %q to exist (name=%q, err=%v)", tbl, name, err)
		}
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopening existing DB must be idempotent.
	db2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen Open: %v", err)
	}
	defer db2.Close()
}

func TestOpenEmptyPathValidation(t *testing.T) {
	_, err := Open(context.Background(), "   ")
	if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("Open empty path err = %v, want VALIDATION_ERROR", err)
	}
}

func TestUpsertEntitiesTxAtomicityAndUpdate(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	rec1 := EntityRecord{
		UID:              "scrolls:ticket:SCROLLS-001",
		ProjectID:        "scrolls",
		Type:             domain.EntityTypeTicket,
		LocalID:          "SCROLLS-001",
		Title:            "Initial SQLite FTS5 indexing",
		Status:           string(domain.TicketStatusReady),
		Priority:         string(domain.TicketPriorityHigh),
		RequiresEvidence: true,
		FilePath:         "projects/scrolls/tickets/SCROLLS-001.md",
		Revision:         "rev-1",
		MtimeNs:          100,
		FrontmatterJSON:  `{"id":"SCROLLS-001"}`,
		BodyMD:           "Original body mentioning alpha_token.",
		CreatedAt:        now,
		UpdatedAt:        now,
		Tags:             []string{"backend", "sqlite"},
		Links: []domain.EntityLink{
			{SourceUID: "scrolls:ticket:SCROLLS-001", TargetUID: "scrolls:adr:ADR-001", LinkType: domain.LinkTypeRelatedADR},
		},
	}

	// Atomicity test: 2nd record fails validation -> 1st record must be rolled back.
	badRec := EntityRecord{
		UID:       "", // invalid
		ProjectID: "scrolls",
		Type:      domain.EntityTypeTicket,
		LocalID:   "SCROLLS-002",
		FilePath:  "projects/scrolls/tickets/SCROLLS-002.md",
	}
	if err := db.UpsertEntitiesTx(ctx, []EntityRecord{rec1, badRec}); err == nil {
		t.Fatal("expected error for invalid batch, got nil")
	}

	if _, err := db.GetEntity(ctx, rec1.UID); err == nil {
		t.Fatal("expected rollback so rec1 does not exist")
	}
	res, err := db.SearchFTS(ctx, SearchOptions{Query: "alpha_token"})
	if err != nil {
		t.Fatalf("SearchFTS after rollback: %v", err)
	}
	if len(res) != 0 {
		t.Fatalf("expected 0 FTS results after rollback, got %d", len(res))
	}

	// Valid upsert of 2 entities in one transaction.
	rec2 := EntityRecord{
		UID:             "scrolls:adr:ADR-001",
		ProjectID:       "scrolls",
		Type:            domain.EntityTypeADR,
		LocalID:         "ADR-001",
		Title:           "Pure-Go SQLite without CGO",
		Status:          string(domain.ADRStatusAccepted),
		FilePath:        "projects/scrolls/adr/ADR-001.md",
		Revision:        "rev-adr-1",
		MtimeNs:         101,
		FrontmatterJSON: `{"id":"ADR-001"}`,
		BodyMD:          "We adopt modernc.org/sqlite with unicode61.",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := db.UpsertEntitiesTx(ctx, []EntityRecord{rec1, rec2}); err != nil {
		t.Fatalf("UpsertEntitiesTx valid batch: %v", err)
	}

	// Update rec1: change body, tags, links, and ensure old FTS terms / tags / links are replaced.
	rec1.Title = "Updated SQLite FTS5 indexing"
	rec1.BodyMD = "Updated body mentioning beta_token instead."
	rec1.Revision = "rev-2"
	rec1.Tags = []string{"storage"}
	rec1.Links = []domain.EntityLink{
		{SourceUID: rec1.UID, TargetUID: "scrolls:ticket:SCROLLS-999", LinkType: domain.LinkTypeDependsOn},
	}
	if err := db.UpsertEntitiesTx(ctx, []EntityRecord{rec1}); err != nil {
		t.Fatalf("UpsertEntitiesTx update: %v", err)
	}

	oldHits, err := db.SearchFTS(ctx, SearchOptions{Query: "alpha_token"})
	if err != nil {
		t.Fatalf("SearchFTS old term: %v", err)
	}
	if len(oldHits) != 0 {
		t.Fatalf("expected 0 hits for replaced FTS term, got %d", len(oldHits))
	}

	newHits, err := db.SearchFTS(ctx, SearchOptions{Query: "beta_token"})
	if err != nil {
		t.Fatalf("SearchFTS new term: %v", err)
	}
	if len(newHits) != 1 || newHits[0].UID != rec1.UID {
		t.Fatalf("expected 1 hit for beta_token, got %+v", newHits)
	}

	detail, err := db.GetEntity(ctx, rec1.UID)
	if err != nil {
		t.Fatalf("GetEntity after update: %v", err)
	}
	if len(detail.Tags) != 1 || detail.Tags[0] != "storage" {
		t.Fatalf("tags = %v, want [storage]", detail.Tags)
	}
	if len(detail.OutgoingLinks) != 1 || detail.OutgoingLinks[0].TargetUID != "scrolls:ticket:SCROLLS-999" || !detail.OutgoingLinks[0].Broken {
		t.Fatalf("outgoing links = %+v, want single broken link to SCROLLS-999", detail.OutgoingLinks)
	}

	// DeleteEntityTx cascades tags, links, and FTS.
	if err := db.DeleteEntityTx(ctx, rec1.UID); err != nil {
		t.Fatalf("DeleteEntityTx: %v", err)
	}
	if _, err := db.GetEntity(ctx, rec1.UID); err == nil {
		t.Fatal("expected NOT_FOUND after delete")
	}
	afterDelHits, err := db.SearchFTS(ctx, SearchOptions{Query: "beta_token"})
	if err != nil {
		t.Fatalf("SearchFTS after delete: %v", err)
	}
	if len(afterDelHits) != 0 {
		t.Fatalf("expected 0 FTS hits after delete, got %d", len(afterDelHits))
	}
}

func TestSearchFTSFiltersRankingUnicodeAndSnippets(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	records := []EntityRecord{
		{
			UID:       "scrolls:ticket:SCROLLS-006",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeTicket,
			LocalID:   "SCROLLS-006",
			Title:     "Полнотекстовый поиск FTS5 в SQLite",
			Status:    string(domain.TicketStatusInProgress),
			Priority:  string(domain.TicketPriorityHigh),
			FilePath:  "projects/scrolls/tickets/SCROLLS-006.md",
			Revision:  "r1",
			BodyMD:    "Реализация полнотекстового поиска FTS5 с токенизатором unicode61 и ранжированием bm25.",
			CreatedAt: now,
			UpdatedAt: now,
			Tags:      []string{"backend", "sqlite"},
		},
		{
			UID:       "scrolls:doc:docs/architecture",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeDoc,
			LocalID:   "docs/architecture",
			Title:     "Архитектура системы",
			Status:    string(domain.DocStatusActive),
			FilePath:  "projects/scrolls/docs/architecture.md",
			Revision:  "r2",
			BodyMD:    "Здесь кратко упоминается FTS5 в разделе про индексацию и артефакты.",
			CreatedAt: now,
			UpdatedAt: now.Add(time.Minute),
			Tags:      []string{"architecture", "sqlite"},
		},
		{
			UID:       "other:ticket:OTHER-001",
			ProjectID: "other",
			Type:      domain.EntityTypeTicket,
			LocalID:   "OTHER-001",
			Title:     "Other project FTS5 task",
			Status:    string(domain.TicketStatusDone),
			FilePath:  "projects/other/tickets/OTHER-001.md",
			Revision:  "r3",
			BodyMD:    "FTS5 task in another project.",
			CreatedAt: now,
			UpdatedAt: now.Add(2 * time.Minute),
			Tags:      []string{"backend"},
		},
	}
	if err := db.UpsertEntitiesTx(ctx, records); err != nil {
		t.Fatalf("UpsertEntitiesTx: %v", err)
	}

	// 1. Ranking & snippet check: SCROLLS-006 matches FTS5 in title + body so it should rank first.
	res, err := db.SearchFTS(ctx, SearchOptions{Query: "FTS5", Project: "scrolls"})
	if err != nil {
		t.Fatalf("SearchFTS FTS5: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 results in project scrolls, got %d", len(res))
	}
	if res[0].UID != "scrolls:ticket:SCROLLS-006" {
		t.Fatalf("top ranked UID = %q, want scrolls:ticket:SCROLLS-006 (ranks: %v, %v)", res[0].UID, res[0].Rank, res[1].Rank)
	}
	if !(res[0].Rank < res[1].Rank) {
		t.Fatalf("expected bm25 rank[0] (%v) < rank[1] (%v)", res[0].Rank, res[1].Rank)
	}
	if !strings.Contains(res[0].Snippet, "<mark>") || !strings.Contains(res[0].Snippet, "</mark>") {
		t.Fatalf("expected highlighted snippet, got %q", res[0].Snippet)
	}

	// 2. Cyrillic case-insensitive unicode61 search + prefix match.
	cyrRes, err := db.SearchFTS(ctx, SearchOptions{Query: "полнотекстовый*"})
	if err != nil {
		t.Fatalf("SearchFTS cyrillic: %v", err)
	}
	if len(cyrRes) != 1 || cyrRes[0].UID != "scrolls:ticket:SCROLLS-006" {
		t.Fatalf("cyrillic search results = %+v, want SCROLLS-006", cyrRes)
	}

	// 3. Combined filters: project + type + status + tag.
	filtered, err := db.SearchFTS(ctx, SearchOptions{
		Query:   "FTS5",
		Project: "scrolls",
		Type:    domain.EntityTypeDoc,
		Status:  string(domain.DocStatusActive),
		Tag:     "architecture",
	})
	if err != nil {
		t.Fatalf("SearchFTS filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].UID != "scrolls:doc:docs/architecture" {
		t.Fatalf("filtered search = %+v, want docs/architecture", filtered)
	}

	// 4. Punctuation / hyphenated / empty queries must not error.
	if emptyRes, err := db.SearchFTS(ctx, SearchOptions{Query: "   ---   "}); err != nil || len(emptyRes) != 0 {
		t.Fatalf("punctuation query = (%v, %v), want empty nil", emptyRes, err)
	}
}

func TestGetEntityLinksBrokenAndArtifacts(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	t1 := EntityRecord{
		UID:       "scrolls:ticket:SCROLLS-001",
		ProjectID: "scrolls",
		Type:      domain.EntityTypeTicket,
		LocalID:   "SCROLLS-001",
		Title:     "Base ticket",
		Status:    string(domain.TicketStatusDone),
		FilePath:  "projects/scrolls/tickets/SCROLLS-001.md",
		Revision:  "r1",
		BodyMD:    "Base",
		CreatedAt: now,
		UpdatedAt: now,
	}
	t2 := EntityRecord{
		UID:              "scrolls:ticket:SCROLLS-002",
		ProjectID:        "scrolls",
		Type:             domain.EntityTypeTicket,
		LocalID:          "SCROLLS-002",
		Title:            "Dependent ticket",
		Status:           string(domain.TicketStatusInProgress),
		RequiresEvidence: true,
		FilePath:         "projects/scrolls/tickets/SCROLLS-002.md",
		Revision:         "r2",
		BodyMD:           "Depends on 001 and missing 999",
		CreatedAt:        now,
		UpdatedAt:        now,
		Links: []domain.EntityLink{
			{SourceUID: "scrolls:ticket:SCROLLS-002", TargetUID: "scrolls:ticket:SCROLLS-001", LinkType: domain.LinkTypeDependsOn},
			{SourceUID: "scrolls:ticket:SCROLLS-002", TargetUID: "scrolls:adr:ADR-999", LinkType: domain.LinkTypeRelatedADR},
		},
	}

	if err := db.UpsertEntitiesTx(ctx, []EntityRecord{t1, t2}); err != nil {
		t.Fatalf("UpsertEntitiesTx: %v", err)
	}

	art1 := domain.ArtifactMeta{
		ArtifactID: "art_20261225_0001",
		TicketUID:  t2.UID,
		ProjectID:  "scrolls",
		TicketID:   "SCROLLS-002",
		Filename:   "test.log",
		RelSource:  "tmp/test.log",
		Kind:       domain.ArtifactKindLog,
		MimeType:   "text/plain",
		SizeBytes:  128,
		SHA256:     "abc123",
		BlobPath:   "_artifacts/scrolls/SCROLLS-002/blobs/art_20261225_0001_test.log",
		Caption:    "Unit test log",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  now,
	}
	art2 := domain.ArtifactMeta{
		ArtifactID: "art_20261225_0002",
		TicketUID:  t2.UID,
		ProjectID:  "scrolls",
		TicketID:   "SCROLLS-002",
		Filename:   "screen.png",
		RelSource:  "tmp/screen.png",
		Kind:       domain.ArtifactKindScreenshot,
		MimeType:   "image/png",
		SizeBytes:  4096,
		SHA256:     "def456",
		BlobPath:   "_artifacts/scrolls/SCROLLS-002/blobs/art_20261225_0002_screen.png",
		Caption:    "UI screenshot",
		Actor:      "agent-1",
		RunID:      "run-1",
		CreatedAt:  now.Add(time.Second),
	}
	if err := db.UpsertArtifactsTx(ctx, []domain.ArtifactMeta{art2, art1}); err != nil {
		t.Fatalf("UpsertArtifactsTx: %v", err)
	}

	// Verify outgoing links (1 valid, 1 broken) and chronologically ordered artifacts on t2.
	detail2, err := db.GetEntity(ctx, t2.UID)
	if err != nil {
		t.Fatalf("GetEntity t2: %v", err)
	}
	if len(detail2.OutgoingLinks) != 2 {
		t.Fatalf("outgoing links len = %d, want 2", len(detail2.OutgoingLinks))
	}
	var foundValid, foundBroken bool
	for _, l := range detail2.OutgoingLinks {
		if l.TargetUID == t1.UID {
			foundValid = true
			if l.Broken || l.Title != "Base ticket" || l.Status != string(domain.TicketStatusDone) || l.Type != domain.EntityTypeTicket {
				t.Fatalf("unexpected valid outgoing link: %+v", l)
			}
		}
		if l.TargetUID == "scrolls:adr:ADR-999" {
			foundBroken = true
			if !l.Broken || l.Title != "" {
				t.Fatalf("expected broken outgoing link, got: %+v", l)
			}
		}
	}
	if !foundValid || !foundBroken {
		t.Fatalf("missing expected outgoing links: %+v", detail2.OutgoingLinks)
	}

	if len(detail2.Artifacts) != 2 {
		t.Fatalf("artifacts len = %d, want 2", len(detail2.Artifacts))
	}
	if detail2.Artifacts[0].ArtifactID != art1.ArtifactID || detail2.Artifacts[1].ArtifactID != art2.ArtifactID {
		t.Fatalf("artifacts not ordered chronologically: %+v", detail2.Artifacts)
	}

	// Verify incoming link on t1.
	detail1, err := db.GetEntity(ctx, t1.UID)
	if err != nil {
		t.Fatalf("GetEntity t1: %v", err)
	}
	if len(detail1.IncomingLinks) != 1 || detail1.IncomingLinks[0].SourceUID != t2.UID || detail1.IncomingLinks[0].Broken {
		t.Fatalf("unexpected incoming links on t1: %+v", detail1.IncomingLinks)
	}

	// Verify GetArtifactByID.
	gotArt, err := db.GetArtifactByID(ctx, art1.ArtifactID)
	if err != nil {
		t.Fatalf("GetArtifactByID: %v", err)
	}
	if gotArt.SHA256 != art1.SHA256 || gotArt.Filename != art1.Filename {
		t.Fatalf("GetArtifactByID mismatch: %+v", gotArt)
	}
	if _, err := db.GetArtifactByID(ctx, "art_missing"); err == nil {
		t.Fatal("expected NOT_FOUND for missing artifact")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND code, got %v", err)
	}
}

func TestListEntitiesTicketClosure(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	ticket := EntityRecord{
		UID: "scrolls:ticket:SCROLLS-001", ProjectID: "scrolls", Type: domain.EntityTypeTicket,
		LocalID: "SCROLLS-001", Title: "Ticket", Status: "done", Revision: "rt1",
		FilePath: "projects/scrolls/tickets/SCROLLS-001.md", CreatedAt: now.AddDate(0, -1, 0), UpdatedAt: now,
	}
	check := func(status string, want time.Time) {
		t.Helper()
		ticket.Status = status
		if err := db.UpsertEntitiesTx(ctx, []EntityRecord{ticket}); err != nil {
			t.Fatal(err)
		}
		list, err := db.ListEntities(ctx, ListEntitiesOptions{Type: domain.EntityTypeTicket})
		if err != nil || len(list) != 1 {
			t.Fatalf("ListEntities = %v, %v", list, err)
		}
		if !list[0].ClosedAt.Equal(want) {
			t.Fatalf("%s: closed_at = %v, want %v", status, list[0].ClosedAt, want)
		}
	}
	check("done", time.Time{}) // Imported without a recorded transition.
	closed := now.AddDate(0, 0, -8)
	if err := db.InsertAuditEventsTx(ctx, []domain.AuditEvent{
		{EntityUID: ticket.UID, Action: "ticket.set_status", Timestamp: now.AddDate(0, 0, -20), Details: map[string]any{"to": "done"}},
		{EntityUID: ticket.UID, Action: "ticket.set_status", Timestamp: now.AddDate(0, 0, -10), Details: map[string]any{"to": "ready"}},
		{EntityUID: ticket.UID, Action: "ticket.set_status", Timestamp: closed, Details: map[string]any{"to": "done"}},
		{EntityUID: ticket.UID, Action: "ticket.append_worklog", Timestamp: now},
	}); err != nil {
		t.Fatal(err)
	}
	check("done", closed)
	check("ready", time.Time{})
	check("canceled", time.Time{})
}

func TestListEntitiesProjectContextStatsAuditAndHealth(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	seed := []EntityRecord{
		{
			UID:             "scrolls:project:scrolls",
			ProjectID:       "scrolls",
			Type:            domain.EntityTypeProject,
			LocalID:         "scrolls",
			Title:           "Scrolls Project",
			Status:          string(domain.ProjectStatusActive),
			FilePath:        "projects/scrolls/project.md",
			Revision:        "rp1",
			FrontmatterJSON: `{"id":"scrolls","prefix":"SCROLLS"}`,
			BodyMD:          "Project overview body.",
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		{
			UID:       "scrolls:adr:ADR-001",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeADR,
			LocalID:   "ADR-001",
			Title:     "Accepted ADR",
			Status:    string(domain.ADRStatusAccepted),
			FilePath:  "projects/scrolls/adr/ADR-001.md",
			Revision:  "ra1",
			BodyMD:    "Accepted ADR body.",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			UID:       "scrolls:adr:ADR-002",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeADR,
			LocalID:   "ADR-002",
			Title:     "Rejected ADR",
			Status:    string(domain.ADRStatusRejected),
			FilePath:  "projects/scrolls/adr/ADR-002.md",
			Revision:  "ra2",
			BodyMD:    "Rejected ADR body.",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			UID:       "scrolls:ticket:SCROLLS-001",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeTicket,
			LocalID:   "SCROLLS-001",
			Title:     "Done ticket",
			Status:    string(domain.TicketStatusDone),
			Priority:  string(domain.TicketPriorityMedium),
			Assignee:  "agent-a",
			FilePath:  "projects/scrolls/tickets/SCROLLS-001.md",
			Revision:  "rt1",
			BodyMD:    "Long body that must not be selected in ListEntities",
			CreatedAt: now,
			UpdatedAt: now,
			Tags:      []string{"backend"},
		},
		{
			UID:       "scrolls:ticket:SCROLLS-002",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeTicket,
			LocalID:   "SCROLLS-002",
			Title:     "Open ticket",
			Status:    string(domain.TicketStatusInProgress),
			Priority:  string(domain.TicketPriorityHigh),
			Assignee:  "agent-b",
			FilePath:  "projects/scrolls/tickets/SCROLLS-002.md",
			Revision:  "rt2",
			BodyMD:    "Open ticket body",
			CreatedAt: now,
			UpdatedAt: now.Add(time.Minute),
			Tags:      []string{"backend", "sqlite"},
		},
		{
			UID:       "scrolls:doc:docs/guide",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeDoc,
			LocalID:   "docs/guide",
			Title:     "Active Guide",
			Status:    string(domain.DocStatusActive),
			FilePath:  "projects/scrolls/docs/guide.md",
			Revision:  "rd1",
			BodyMD:    "Guide body",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			UID:       "scrolls:doc:docs/old",
			ProjectID: "scrolls",
			Type:      domain.EntityTypeDoc,
			LocalID:   "docs/old",
			Title:     "Deprecated Doc",
			Status:    string(domain.DocStatusDeprecated),
			FilePath:  "projects/scrolls/docs/old.md",
			Revision:  "rd2",
			BodyMD:    "Old doc body",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	if err := db.UpsertEntitiesTx(ctx, seed); err != nil {
		t.Fatalf("UpsertEntitiesTx: %v", err)
	}

	if err := db.UpsertArtifactsTx(ctx, []domain.ArtifactMeta{
		{
			ArtifactID: "art_1",
			TicketUID:  "scrolls:ticket:SCROLLS-002",
			ProjectID:  "scrolls",
			TicketID:   "SCROLLS-002",
			Filename:   "proof.png",
			RelSource:  "proof.png",
			Kind:       domain.ArtifactKindScreenshot,
			MimeType:   "image/png",
			SizeBytes:  512,
			SHA256:     "111",
			BlobPath:   "_artifacts/scrolls/SCROLLS-002/blobs/art_1_proof.png",
			Caption:    "Proof",
			Actor:      "agent-b",
			RunID:      "run-42",
			CreatedAt:  now,
		},
	}); err != nil {
		t.Fatalf("UpsertArtifactsTx: %v", err)
	}

	// ListEntities filtering + tags + artifact_count.
	listed, err := db.ListEntities(ctx, ListEntitiesOptions{
		Project: "scrolls",
		Type:    domain.EntityTypeTicket,
		Tag:     "sqlite",
	})
	if err != nil {
		t.Fatalf("ListEntities: %v", err)
	}
	if len(listed) != 1 || listed[0].UID != "scrolls:ticket:SCROLLS-002" {
		t.Fatalf("ListEntities = %+v, want SCROLLS-002", listed)
	}
	if listed[0].ArtifactCount != 1 {
		t.Fatalf("ArtifactCount = %d, want 1", listed[0].ArtifactCount)
	}
	if len(listed[0].Tags) != 2 {
		t.Fatalf("Tags = %v, want 2 tags", listed[0].Tags)
	}

	// GetProjectContext.
	projCtx, err := db.GetProjectContext(ctx, "scrolls")
	if err != nil {
		t.Fatalf("GetProjectContext: %v", err)
	}
	if projCtx.Project.UID != "scrolls:project:scrolls" || projCtx.Project.BodyMD != "Project overview body." {
		t.Fatalf("unexpected project detail: %+v", projCtx.Project)
	}
	if len(projCtx.ActiveADRs) != 1 || projCtx.ActiveADRs[0].LocalID != "ADR-001" {
		t.Fatalf("ActiveADRs = %+v, want [ADR-001]", projCtx.ActiveADRs)
	}
	if len(projCtx.OpenTickets) != 1 || projCtx.OpenTickets[0].LocalID != "SCROLLS-002" {
		t.Fatalf("OpenTickets = %+v, want [SCROLLS-002]", projCtx.OpenTickets)
	}
	if len(projCtx.Docs) != 1 || projCtx.Docs[0].LocalID != "docs/guide" {
		t.Fatalf("Docs = %+v, want [docs/guide]", projCtx.Docs)
	}
	if projCtx.TicketCounts["done"] != 1 || projCtx.TicketCounts["in_progress"] != 1 {
		t.Fatalf("TicketCounts = %+v", projCtx.TicketCounts)
	}

	// ListProjectsWithStats.
	stats, err := db.ListProjectsWithStats(ctx)
	if err != nil {
		t.Fatalf("ListProjectsWithStats: %v", err)
	}
	if len(stats) != 1 {
		t.Fatalf("ListProjectsWithStats len = %d, want 1", len(stats))
	}
	ps := stats[0]
	if ps.TotalTickets != 2 || ps.OpenTickets != 1 || ps.ADRCount != 2 || ps.DocCount != 2 || ps.ArtifactCount != 1 {
		t.Fatalf("unexpected ProjectStats: %+v", ps)
	}

	// Audit events + idempotent replay + filtering.
	ev1 := domain.AuditEvent{
		ID:        10,
		Timestamp: now,
		Actor:     "agent-b",
		Role:      domain.RoleAgent,
		RunID:     "run-42",
		Action:    "ticket.set_status",
		EntityUID: "scrolls:ticket:SCROLLS-002",
		PrevRev:   "rt1",
		NewRev:    "rt2",
		Details:   map[string]any{"from": "ready", "to": "in_progress"},
	}
	ev2 := domain.AuditEvent{
		ID:        11,
		Timestamp: now.Add(time.Second),
		Actor:     "harness-1",
		Role:      domain.RoleHarness,
		RunID:     "run-43",
		Action:    "adr.accept",
		EntityUID: "scrolls:adr:ADR-001",
		NewRev:    "ra1",
	}
	if err := db.InsertAuditEventsTx(ctx, []domain.AuditEvent{ev1, ev2, ev1}); err != nil {
		t.Fatalf("InsertAuditEventsTx: %v", err)
	}
	maxID, err := db.MaxAuditEventID(ctx)
	if err != nil || maxID != 11 {
		t.Fatalf("MaxAuditEventID = (%d, %v), want 11", maxID, err)
	}

	auditByRun, err := db.ListAuditEvents(ctx, ListAuditOptions{RunID: "run-42", Project: "scrolls"})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(auditByRun) != 1 || auditByRun[0].ID != 10 || auditByRun[0].Details["to"] != "in_progress" {
		t.Fatalf("ListAuditEvents by run = %+v", auditByRun)
	}

	// Validation errors + GetHealthStats.
	if err := db.UpsertValidationError(ctx, ValidationErrorRecord{
		FilePath:   "projects/scrolls/tickets/BROKEN.md",
		ErrorCode:  "YAML_PARSE_ERROR",
		Message:    "invalid frontmatter",
		DetectedAt: now,
	}); err != nil {
		t.Fatalf("UpsertValidationError: %v", err)
	}

	health, err := db.GetHealthStats(ctx)
	if err != nil {
		t.Fatalf("GetHealthStats: %v", err)
	}
	if health.TotalEntities != 7 || health.TotalProjects != 1 || health.TotalArtifacts != 1 || health.TotalAuditEvents != 2 {
		t.Fatalf("unexpected HealthStats counters: %+v", health)
	}
	if len(health.ValidationErrors) != 1 || health.ValidationErrors[0].ErrorCode != "YAML_PARSE_ERROR" {
		t.Fatalf("unexpected HealthStats validation_errors: %+v", health.ValidationErrors)
	}
}
