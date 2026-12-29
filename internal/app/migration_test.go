package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/sqlite"
)

func ptrStr(s string) *string        { return &s }
func ptrTime(t time.Time) *time.Time { return &t }

func TestExternalIDIdempotencyAndFiltering(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	// 1. Ticket idempotency: second CreateTicket with same (external_source, external_id) returns existing ticket without advancing SEQ.
	t1, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		Title:          "First launch profile",
		Status:         domain.TicketStatusDone,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("EXT-001"),
		Body:           "Imported completed ticket",
	})
	if err != nil {
		t.Fatalf("CreateTicket(1): %v", err)
	}
	if t1.ID != "SCROLLS-001" {
		t.Fatalf("expected SCROLLS-001, got %s", t1.ID)
	}

	t1Dup, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		Title:          "Retry after interruption",
		Status:         domain.TicketStatusDone,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("EXT-001"),
	})
	if err != nil {
		t.Fatalf("CreateTicket(dup): %v", err)
	}
	if t1Dup.ID != t1.ID || t1Dup.Revision != t1.Revision {
		t.Fatalf("expected idempotent return of %s (%s), got %s (%s)", t1.ID, t1.Revision, t1Dup.ID, t1Dup.Revision)
	}
	if env.repo.CurrentTicketSeq("scrolls") != 1 {
		t.Fatalf("expected ticket SEQ counter to remain 1, got %d", env.repo.CurrentTicketSeq("scrolls"))
	}

	// Next distinct external_id gets SCROLLS-002.
	t2, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		Title:          "Canceled task",
		Status:         domain.TicketStatusCanceled,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("NET-014"),
	})
	if err != nil {
		t.Fatalf("CreateTicket(2): %v", err)
	}
	if t2.ID != "SCROLLS-002" {
		t.Fatalf("expected SCROLLS-002, got %s", t2.ID)
	}

	// UpdateTicketFields rejects assigning an external_id already owned by another ticket.
	_, err = env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         t2.ID,
		ExpectedRevision: t2.Revision,
		ExternalSource:   ptrStr("legacy-md"),
		ExternalID:       ptrStr("EXT-001"),
	})
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)

	// ListEntities filter by external_source + external_id.
	found, err := env.svc.ListEntities(ctx, sqlite.ListEntitiesOptions{
		Project:        "scrolls",
		ExternalSource: "legacy-md",
		ExternalID:     "NET-014",
	})
	if err != nil {
		t.Fatalf("ListEntities(external filter): %v", err)
	}
	if len(found) != 1 || found[0].LocalID != "SCROLLS-002" || found[0].ExternalID != "NET-014" {
		t.Fatalf("unexpected ListEntities result: %+v", found)
	}

	// 2. ADR and Doc idempotency.
	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		Title:          "Legacy Decision",
		Status:         domain.ADRStatusAccepted,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("OLD-ADR-01"),
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}
	adrDup, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		Title:          "Legacy Decision Retry",
		Status:         domain.ADRStatusAccepted,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("OLD-ADR-01"),
	})
	if err != nil {
		t.Fatalf("CreateADR(dup): %v", err)
	}
	if adrDup.ID != adr1.ID || env.repo.CurrentADRSeq("scrolls") != 1 {
		t.Fatalf("expected ADR idempotency with SEQ=1, got %s (seq=%d)", adrDup.ID, env.repo.CurrentADRSeq("scrolls"))
	}

	doc1, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		DocID:          "docs/legacy-overview",
		Title:          "Legacy Overview",
		Status:         domain.DocStatusActive,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("DOC-OVERVIEW"),
	})
	if err != nil {
		t.Fatalf("CreateDoc: %v", err)
	}
	docDup, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:         harnessCaller(),
		ProjectID:      "scrolls",
		DocID:          "docs/legacy-overview",
		Title:          "Legacy Overview Retry",
		Status:         domain.DocStatusActive,
		ExternalSource: ptrStr("legacy-md"),
		ExternalID:     ptrStr("DOC-OVERVIEW"),
	})
	if err != nil {
		t.Fatalf("CreateDoc(dup): %v", err)
	}
	if docDup.ID != doc1.ID || docDup.Revision != doc1.Revision {
		t.Fatalf("expected Doc idempotency, got %+v vs %+v", docDup, doc1)
	}
}

func TestHistoricalTimestampsAndDryRun(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	histCreated := time.Date(2024, 3, 10, 9, 30, 0, 0, time.UTC)
	histWorklog1 := time.Date(2024, 3, 11, 14, 0, 0, 0, time.UTC)
	histUpdated := time.Date(2024, 3, 12, 18, 45, 0, 0, time.UTC)
	histWorklog2 := time.Date(2024, 3, 12, 10, 0, 0, 0, time.UTC)

	// Agent cannot pass custom timestamps -> FORBIDDEN.
	_, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		Title:     "Spoofed date",
		CreatedAt: ptrTime(histCreated),
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// DryRun ticket creation does not write to disk, SQLite, audit, or increment SEQ.
	preview, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "DryRun Ticket",
		Status:    domain.TicketStatusDone,
		CreatedAt: ptrTime(histCreated),
		UpdatedAt: ptrTime(histUpdated),
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("CreateTicket(DryRun): %v", err)
	}
	if preview.ID != "SCROLLS-001" || preview.Revision == "" {
		t.Fatalf("unexpected DryRun ticket preview: %+v", preview)
	}
	if env.repo.CurrentTicketSeq("scrolls") != 0 {
		t.Fatalf("DryRun must not increment ticket SEQ, got %d", env.repo.CurrentTicketSeq("scrolls"))
	}
	if _, err := env.svc.GetEntity(ctx, "scrolls:ticket:SCROLLS-001"); err == nil {
		t.Fatalf("DryRun must not persist ticket in SQLite")
	}

	// Real historical ticket creation with initial worklog.
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Historical Ticket",
		Status:    domain.TicketStatusDone,
		CreatedAt: ptrTime(histCreated),
		UpdatedAt: ptrTime(histUpdated),
		Worklog: []WorklogEntryInput{
			{
				Timestamp: ptrTime(histWorklog1),
				Actor:     "dev-alice",
				RunID:     "legacy-import",
				Body:      "Initial implementation completed in 2024.",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateTicket(historical): %v", err)
	}
	if !ticket.CreatedAt.Equal(histCreated) || !ticket.UpdatedAt.Equal(histUpdated) {
		t.Fatalf("expected historical timestamps (%v, %v), got (%v, %v)", histCreated, histUpdated, ticket.CreatedAt, ticket.UpdatedAt)
	}
	if len(ticket.Worklog) != 1 || !ticket.Worklog[0].Timestamp.Equal(histWorklog1) || ticket.Worklog[0].Actor != "dev-alice" {
		t.Fatalf("unexpected initial worklog: %+v", ticket.Worklog)
	}

	// Append historical worklog earlier than UpdatedAt preserves historical UpdatedAt; agent is forbidden.
	_, err = env.svc.AppendTicketWorklog(ctx, AppendTicketWorklogRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Body:             "Agent spoof timestamp",
		ExpectedRevision: ticket.Revision,
		Timestamp:        ptrTime(histWorklog2),
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	ticket, err = env.svc.AppendTicketWorklog(ctx, AppendTicketWorklogRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Body:             "Code review note from 2024.",
		ExpectedRevision: ticket.Revision,
		Timestamp:        ptrTime(histWorklog2),
		EntryActor:       "reviewer-bob",
	})
	if err != nil {
		t.Fatalf("AppendTicketWorklog(historical): %v", err)
	}
	if !ticket.UpdatedAt.Equal(histUpdated) {
		t.Fatalf("expected UpdatedAt to remain %v, got %v", histUpdated, ticket.UpdatedAt)
	}
	if len(ticket.Worklog) != 2 || !ticket.Worklog[1].Timestamp.Equal(histWorklog2) || ticket.Worklog[1].Actor != "reviewer-bob" {
		t.Fatalf("unexpected appended historical worklog: %+v", ticket.Worklog[1])
	}

	// Audit log must record real system clock (2026), not 2024.
	audits, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: ticket.UID().String()})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	for _, a := range audits {
		if a.Timestamp.Year() != 2026 {
			t.Fatalf("expected system audit timestamp in 2026, got %v", a.Timestamp)
		}
	}
}

func TestEntityArtifactsForDocsAndAcceptedADRs(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	if err := os.MkdirAll(env.workspaceDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	createDefaultProject(t, env)

	// Prepare image/diagram files in workspace_root.
	diagram1 := filepath.Join(env.workspaceDir, "arch-v1.png")
	diagram2 := filepath.Join(env.workspaceDir, "mockup-api.png")
	diagram3 := filepath.Join(env.workspaceDir, "mockup-blobs.png")
	for _, p := range []string{diagram1, diagram2, diagram3} {
		if err := os.WriteFile(p, []byte("\x89PNG\r\n\x1a\nfake-png-payload"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	// Create an accepted ADR directly via harness.
	adr, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Storage Engine Architecture",
		Status:    domain.ADRStatusAccepted,
		Body:      "## Decision\nSQLite + Markdown.",
	})
	if err != nil {
		t.Fatalf("CreateADR(accepted): %v", err)
	}
	origADRRev := adr.Revision

	// Agent CANNOT attach artifacts to an accepted (immutable) ADR -> IMMUTABLE_ENTITY.
	_, err = env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller:    agentCaller(),
		EntityUID: adr.UID().String(),
		Mode:      artifacts.ModeCopy,
		Items:     []artifacts.CollectItem{{Path: "arch-v1.png", Caption: "Architecture diagram"}},
	})
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

	// Harness DryRun on accepted ADR leaves disk and SQLite untouched.
	dryRes, err := env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller:    harnessCaller(),
		EntityUID: adr.UID().String(),
		Mode:      artifacts.ModeMove,
		Items:     []artifacts.CollectItem{{Path: "arch-v1.png", Caption: "Architecture diagram"}},
		DryRun:    true,
	})
	if err != nil {
		t.Fatalf("CollectEntityArtifacts(DryRun): %v", err)
	}
	if !dryRes.DryRun || len(dryRes.Artifacts) != 1 {
		t.Fatalf("unexpected DryRun artifact result: %+v", dryRes)
	}
	if _, statErr := os.Stat(diagram1); statErr != nil {
		t.Fatalf("DryRun must not remove source file in move mode: %v", statErr)
	}

	// Harness CAN attach historical artifacts to an already-accepted ADR without mutating ADR.md revision!
	adrArtRes, err := env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller:           harnessCaller(),
		EntityUID:        adr.UID().String(),
		ExpectedRevision: origADRRev,
		Mode:             artifacts.ModeCopy,
		Items:            []artifacts.CollectItem{{Path: "arch-v1.png", Caption: "Historical architecture diagram"}},
	})
	if err != nil {
		t.Fatalf("CollectEntityArtifacts(harness accepted ADR): %v", err)
	}
	if adrArtRes.Revision != origADRRev || len(adrArtRes.Artifacts) != 1 {
		t.Fatalf("expected ADR revision %s unchanged and 1 artifact, got %+v", origADRRev, adrArtRes)
	}

	// Verify nested docs ("docs/api" and "docs/api/blobs") do not collide in _artifacts/.
	docParent, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/api",
		Title:     "API Overview",
		Status:    domain.DocStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateDoc(docs/api): %v", err)
	}
	docChild, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/api/blobs",
		Title:     "Blob Endpoints",
		Status:    domain.DocStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateDoc(docs/api/blobs): %v", err)
	}

	if _, err := env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller:    agentCaller(),
		EntityUID: docParent.UID().String(),
		Mode:      artifacts.ModeMove,
		Items:     []artifacts.CollectItem{{Path: "mockup-api.png", Caption: "API Mockup"}},
	}); err != nil {
		t.Fatalf("CollectEntityArtifacts(docs/api): %v", err)
	}
	if _, err := env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller:    agentCaller(),
		EntityUID: docChild.UID().String(),
		Mode:      artifacts.ModeMove,
		Items:     []artifacts.CollectItem{{Path: "mockup-blobs.png", Caption: "Blobs Mockup"}},
	}); err != nil {
		t.Fatalf("CollectEntityArtifacts(docs/api/blobs): %v", err)
	}

	// FullReindex + ValidateProject(Rescan: true) must recover all ADR and Doc artifacts with 0 errors!
	if _, err := env.svc.FullReindex(ctx, harnessCaller()); err != nil {
		t.Fatalf("FullReindex: %v", err)
	}

	adrDetail, err := env.svc.GetEntity(ctx, adr.UID().String())
	if err != nil {
		t.Fatalf("GetEntity(ADR): %v", err)
	}
	if len(adrDetail.Artifacts) != 1 || adrDetail.Artifacts[0].EntityUID != adr.UID().String() {
		t.Fatalf("expected 1 ADR artifact after reindex, got %+v", adrDetail.Artifacts)
	}

	docArts, err := env.svc.ListEntityArtifacts(ctx, docChild.UID().String())
	if err != nil {
		t.Fatalf("ListEntityArtifacts(docs/api/blobs): %v", err)
	}
	if len(docArts) != 1 || docArts[0].Filename != "mockup-blobs.png" {
		t.Fatalf("unexpected doc artifacts: %+v", docArts)
	}

	valRep, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{
		ProjectID: "scrolls",
		Rescan:    true,
	})
	if err != nil {
		t.Fatalf("ValidateProject: %v", err)
	}
	if !valRep.Valid || valRep.TotalArtifacts != 3 || len(valRep.Issues) != 0 {
		t.Fatalf("expected valid project with 3 artifacts, got %+v", valRep)
	}
}

func TestLinkADRSupersedeAndImportBatch(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	// 1. Create two independent ADRs and link them retroactively with LinkADRSupersede.
	oldADR, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "ADR v1",
		Status:    domain.ADRStatusAccepted,
	})
	if err != nil {
		t.Fatalf("CreateADR(old): %v", err)
	}
	newADR, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "ADR v2",
		Status:    domain.ADRStatusProposed,
	})
	if err != nil {
		t.Fatalf("CreateADR(new): %v", err)
	}

	linked, err := env.svc.LinkADRSupersede(ctx, LinkADRSupersedeRequest{
		Caller:              harnessCaller(),
		ProjectID:           "scrolls",
		OldADRID:            oldADR.ID,
		ExpectedOldRevision: oldADR.Revision,
		NewADRID:            newADR.ID,
		ExpectedNewRevision: newADR.Revision,
	})
	if err != nil {
		t.Fatalf("LinkADRSupersede: %v", err)
	}
	if linked.OldADR.Status != domain.ADRStatusSuperseded || *linked.OldADR.SupersededBy != newADR.ID {
		t.Fatalf("unexpected linked OldADR: %+v", linked.OldADR)
	}
	if linked.NewADR.Status != domain.ADRStatusAccepted || *linked.NewADR.Supersedes != oldADR.ID {
		t.Fatalf("unexpected linked NewADR: %+v", linked.NewADR)
	}

	// 2. ImportBatch rejects dependency cycles before writing any files.
	_, err = env.svc.ImportBatch(ctx, ImportBatchRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Tickets: []ImportTicketItem{
			{Ref: "A", Title: "Task A", DependsOn: []string{"B"}},
			{Ref: "B", Title: "Task B", DependsOn: []string{"A"}},
		},
	})
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	if env.repo.CurrentTicketSeq("scrolls") != 0 {
		t.Fatalf("failed ImportBatch must not advance ticket SEQ, got %d", env.repo.CurrentTicketSeq("scrolls"))
	}

	// 3. ImportBatch DryRun + real execution with out-of-order ADR supersede chain, docs, and multi-prefix tickets.
	t2023 := time.Date(2023, 6, 1, 10, 0, 0, 0, time.UTC)
	t2024 := time.Date(2024, 2, 15, 12, 0, 0, 0, time.UTC)

	batchReq := ImportBatchRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DryRun:    true,
		ADRs: []ImportADRItem{
			// Provided out of order: LEG-ADR-2 supersedes LEG-ADR-1!
			{
				ExternalSource: ptrStr("legacy"),
				ExternalID:     ptrStr("LEG-ADR-2"),
				Title:          "Auth v2 (OAuth)",
				Status:         domain.ADRStatusAccepted,
				Supersedes:     "LEG-ADR-1",
				CreatedAt:      ptrTime(t2024),
			},
			{
				ExternalSource: ptrStr("legacy"),
				ExternalID:     ptrStr("LEG-ADR-1"),
				Title:          "Auth v1 (Basic)",
				Status:         domain.ADRStatusAccepted,
				CreatedAt:      ptrTime(t2023),
			},
		},
		Docs: []ImportDocItem{
			{
				DocID:          "docs/auth-migration",
				ExternalSource: ptrStr("legacy"),
				ExternalID:     ptrStr("DOC-AUTH"),
				Title:          "Auth Architecture",
				Status:         domain.DocStatusActive,
				RelatedADRs:    []string{"LEG-ADR-2"},
				Body:           "## Auth\nMigrated auth doc.",
				CreatedAt:      ptrTime(t2024),
			},
		},
		Tickets: []ImportTicketItem{
			{
				ExternalSource: ptrStr("legacy"),
				ExternalID:     ptrStr("UI-010"),
				Title:          "Login Screen",
				Status:         domain.TicketStatusDone,
				DependsOn:      []string{"EXT-001"},
				RelatedADRs:    []string{"LEG-ADR-2"},
				CreatedAt:      ptrTime(t2024),
			},
			{
				ExternalSource: ptrStr("legacy"),
				ExternalID:     ptrStr("EXT-001"),
				Title:          "Local Profile Init",
				Status:         domain.TicketStatusDone,
				CreatedAt:      ptrTime(t2023),
				Worklog: []WorklogEntryInput{
					{Timestamp: ptrTime(t2023), Actor: "legacy-bot", Body: "Imported completion record"},
				},
			},
		},
	}

	dryBatch, err := env.svc.ImportBatch(ctx, batchReq)
	if err != nil {
		t.Fatalf("ImportBatch(DryRun): %v", err)
	}
	if !dryBatch.DryRun || dryBatch.CreatedCount != 5 || env.repo.CurrentTicketSeq("scrolls") != 0 {
		t.Fatalf("unexpected DryRun batch result: %+v (seq=%d)", dryBatch, env.repo.CurrentTicketSeq("scrolls"))
	}

	// Commit batch for real.
	batchReq.DryRun = false
	committed, err := env.svc.ImportBatch(ctx, batchReq)
	if err != nil {
		t.Fatalf("ImportBatch(commit): %v", err)
	}
	if committed.CreatedCount != 5 || committed.ExistingCount != 0 {
		t.Fatalf("expected 5 created, 0 existing, got %+v", committed)
	}
	// Topological order must give LEG-ADR-1 -> ADR-003 (superseded by ADR-004) and LEG-ADR-2 -> ADR-004.
	if committed.IDMap["LEG-ADR-1"] != "ADR-003" || committed.IDMap["LEG-ADR-2"] != "ADR-004" {
		t.Fatalf("unexpected ADR topological mapping: %+v", committed.IDMap)
	}
	if committed.ADRs[1].Status != domain.ADRStatusSuperseded || *committed.ADRs[1].SupersededBy != "ADR-004" {
		t.Fatalf("expected LEG-ADR-1 to be superseded by ADR-004, got %+v", committed.ADRs[1])
	}
	// UI-010 depends_on EXT-001 must resolve to SCROLLS-002.
	if committed.Tickets[0].DependsOn[0] != committed.IDMap["EXT-001"] {
		t.Fatalf("expected UI-010 depends_on %s, got %v", committed.IDMap["EXT-001"], committed.Tickets[0].DependsOn)
	}

	// Re-running the exact same ImportBatch + 1 new ticket is idempotent (5 existing, 1 created)!
	batchReq.Tickets = append(batchReq.Tickets, ImportTicketItem{
		ExternalSource: ptrStr("legacy"),
		ExternalID:     ptrStr("OPS-007"),
		Title:          "Canceled Ops Task",
		Status:         domain.TicketStatusCanceled,
		DependsOn:      []string{"UI-010"},
	})
	resumed, err := env.svc.ImportBatch(ctx, batchReq)
	if err != nil {
		t.Fatalf("ImportBatch(resume): %v", err)
	}
	if resumed.ExistingCount != 5 || resumed.CreatedCount != 1 {
		t.Fatalf("expected 5 existing and 1 created on resume, got existing=%d created=%d", resumed.ExistingCount, resumed.CreatedCount)
	}

	// ValidateProject must pass with 0 issues across all imported entities!
	valRep, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{ProjectID: "scrolls", Rescan: true})
	if err != nil {
		t.Fatalf("ValidateProject(after batch): %v", err)
	}
	if !valRep.Valid || len(valRep.Issues) != 0 {
		t.Fatalf("expected 0 validation issues after batch import, got %+v", valRep.Issues)
	}
}

func TestImportBatchHistoryAndConflicts(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ctx := t.Context()
	src := ptrStr("legacy")
	ts := time.Date(2022, 1, 2, 13, 14, 15, 123000000, time.UTC)
	req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, DryRun: true,
		ADRs: []ImportADRItem{{Ref: "decision", Title: "Client", ExternalSource: src, ExternalID: ptrStr("adr1"), SourcePath: ptrStr("docs/decisions/client.md"), Aliases: []string{"legacy/client"}}},
		Docs: []ImportDocItem{{Ref: "guide", DocID: "docs/guide", Title: "Guide", ExternalSource: src, ExternalID: ptrStr("doc1"), RelatedADRRefs: []string{"decision"}}},
		Epics: []ImportEpicItem{
			{Ref: "next", Title: "Next", ExternalSource: src, ExternalID: ptrStr("second"), DependsOn: []string{"first"}, RelatedDocRefs: []string{"guide"}, RelatedADRRefs: []string{"decision"}},
			{Ref: "first", Title: "Release", Status: domain.EpicStatusDone, ExternalSource: src, ExternalID: ptrStr("release"), Body: epicBody, CreatedAt: &ts},
		},
		Tickets: []ImportTicketItem{
			{Ref: "client", Title: "Client", ExternalSource: src, ExternalID: ptrStr("c"), Status: domain.TicketStatusDone, EpicRef: "first", DependsOn: []string{"service", "scrolls:ticket:SCROLLS-002"}, RelatedADRRefs: []string{"decision"},
				SourcePath: ptrStr("docs/tickets/client.md"), Body: "See [decision](../decisions/client.md).", CreatedAt: &ts, RequiresEvidence: true,
				Worklog: []WorklogEntryInput{{Timestamp: &ts, Actor: "bob", RunID: "old", Body: "![shot](../proof/shot.png)"}, {Timestamp: &ts, Actor: "alice", Body: "verified"}}},
			{Ref: "service", Title: "Service", ExternalSource: src, ExternalID: ptrStr("s"), Status: domain.TicketStatusDone, EpicRef: "first"},
		},
	}
	last := env.auditLog.LastID()
	preview, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if preview.CreatedCount != 6 || preview.PlanID == "" || !preview.Mappings[0].StatusDefaulted || preview.ADRs[0].Status != domain.ADRStatusProposed ||
		preview.LinkSummary.Resolved < 8 || preview.LinkSummary.Unresolved != 1 || len(preview.ExpectedFileTargets) != 1 || preview.ExpectedFileTargets[0].Path != "docs/proof/shot.png" {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if env.repo.CurrentEpicSeq(p.ID) != 0 || env.auditLog.LastID() != last {
		t.Fatal("preview changed state")
	}
	if _, raw, err := env.repo.ReadAliases(p.ID); err != nil || raw != nil {
		t.Fatalf("preview registry: %q %v", raw, err)
	}
	req.DryRun, req.PlanID = false, preview.PlanID
	out, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if out.Epics[0].DependsOn[0] != out.IDMap["first"] || out.Epics[0].RelatedDocs[0] != "docs/guide" || out.Epics[0].RelatedADRs[0] != out.ADRs[0].ID || out.Epics[1].Status != domain.EpicStatusDone {
		t.Fatalf("epics: %+v", out.Epics)
	}
	ticket, _, err := env.repo.ReadTicket(p.ID, out.IDMap["client"])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ticket.DependsOn, []string{"SCROLLS-002"}) || *ticket.EpicID != out.IDMap["first"] || ticket.Body != req.Tickets[0].Body || ticket.Status != domain.TicketStatusDone || !ticket.RequiresEvidence ||
		!ticket.CreatedAt.Equal(ts) || len(ticket.Worklog) != 2 || ticket.Worklog[0].Actor != "bob" || !ticket.Worklog[0].Timestamp.Equal(ts) || ticket.Worklog[1].Actor != "alice" || ticket.Worklog[0].RunID != "old" {
		t.Fatalf("history: %+v", ticket)
	}
	links, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: p.ID, SourceUID: ticket.UID().String(), Links: []sqlite.LinkAddress{{Raw: "../decisions/client.md"}, {Raw: "/legacy/client"}}})
	if err != nil || links.Results[0].TargetUID != out.ADRs[0].UID().String() || links.Results[1].TargetUID != links.Results[0].TargetUID {
		t.Fatalf("links: %+v %v", links, err)
	}
	req.PlanID = ""
	req.Caller.RunID = "repeat-with-new-run"
	last = env.auditLog.LastID()
	again, err := env.svc.ImportBatch(ctx, req)
	if err != nil || again.CreatedCount != 0 || again.ExistingCount != 6 || len(again.Conflicts) > 0 || env.auditLog.LastID() != last {
		t.Fatalf("retry: %+v %v", again, err)
	}
	req.Tickets[0].Title = "Replacement"
	req.Tickets[0].Body = "Unconfirmed changes"
	req.Tickets = append(req.Tickets, ImportTicketItem{Title: "Should wait"})
	req.DryRun = true
	diff, err := env.svc.ImportBatch(ctx, req)
	if err != nil || len(diff.Conflicts) != 1 || !slices.Equal(diff.Conflicts[0].Fields, []string{"body", "title"}) {
		t.Fatalf("diff: %+v %v", diff, err)
	}
	req.DryRun = false
	_, err = env.svc.ImportBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if env.repo.CurrentTicketSeq(p.ID) != 2 || env.auditLog.LastID() != last {
		t.Fatal("conflict partially applied")
	}
	req.KeepExisting = true
	kept, err := env.svc.ImportBatch(ctx, req)
	if err != nil || kept.CreatedCount != 1 || kept.Tickets[0].Revision != ticket.Revision {
		t.Fatalf("keep: %+v %v", kept, err)
	}
}

func TestImportBatchBindings(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ctx := t.Context()
	initial, err := env.svc.ImportBatch(ctx, ImportBatchRequest{ProjectID: p.ID, Caller: harnessCaller(),
		ADRs:    []ImportADRItem{{Title: "Accepted", Status: domain.ADRStatusAccepted, Body: "See [guide](../guide.md)."}},
		Tickets: []ImportTicketItem{{Title: "Past", Body: "History", Worklog: []WorklogEntryInput{{Actor: "author", Body: "initial"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, ticket := initial.ADRs[0], initial.Tickets[0]
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "trace.txt"), []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}
	file := collectBatch(t, env, CollectArtifactsBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Groups: []ArtifactBatchGroup{
		{EntityUID: ticket.UID().String(), ExpectedRevision: ticket.Revision, Items: []artifacts.BatchItem{{Path: "trace.txt"}}},
	}})
	if !file.Complete {
		t.Fatalf("evidence: %+v", file)
	}
	ticket, before, err := env.repo.ReadTicket(p.ID, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, DryRun: true,
		Epics:       []ImportEpicItem{{Ref: "epic", Title: "Imported"}},
		Docs:        []ImportDocItem{{DocID: "docs/guide", Title: "Guide", SourcePath: ptrStr("guide.md")}},
		Assignments: []TicketEpicAssignment{{TicketUID: ticket.UID().String(), ExpectedRevision: ticket.Revision, EpicID: ptrStr("epic")}},
		Bindings: []ImportBinding{
			{UID: ticket.UID().String(), ExpectedRevision: ticket.Revision, SourcePath: ptrStr("old/ticket.md"), Aliases: []string{"old/issue"}},
			{UID: a.UID().String(), ExpectedRevision: a.Revision, SourcePath: ptrStr("old/decision.md"), Aliases: []string{"old/decision", "old/decision.md"}},
		}}
	preview, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(preview.Candidates, func(c ImportCandidate) bool { return c.Kind == "rel_source" && c.Path == "trace.txt" }) ||
		!slices.ContainsFunc(preview.Candidates, func(c ImportCandidate) bool { return c.Kind == "source_path" && c.Path == "old/decision.md" }) {
		t.Fatalf("candidates: %+v", preview.Candidates)
	}
	req.DryRun = false
	req.Bindings[1].ExpectedRevision = "stale"
	_, err = env.svc.ImportBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.Bindings[1].ExpectedRevision = a.Revision
	req.ExpectedAliasesRevision = "stale"
	_, err = env.svc.ImportBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if env.repo.CurrentEpicSeq(p.ID) != 0 {
		t.Fatal("stale revision allocated an epic")
	}
	req.ExpectedAliasesRevision = ""
	req.PlanID = preview.PlanID
	out, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	saved, after, err := env.repo.ReadTicket(p.ID, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, body1, _ := bytes.Cut(before, []byte("\n---\n"))
	_, body2, _ := bytes.Cut(after, []byte("\n---\n"))
	if !bytes.Equal(body1, body2) || !ticket.UpdatedAt.Equal(saved.UpdatedAt) || *saved.EpicID != out.IDMap["epic"] || *saved.SourcePath != "old/ticket.md" || len(saved.Worklog[1].ArtifactIDs) != 1 {
		t.Fatalf("ticket: %+v", saved)
	}
	_, data, err := env.repo.ReadADR(p.ID, a.ID)
	if err != nil || markdown.ComputeRevision(data) != a.Revision {
		t.Fatal("accepted decision changed")
	}
	if _, err := env.indexer.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	links, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: p.ID, SourceUID: a.UID().String(), Links: []sqlite.LinkAddress{{Raw: "../guide.md"}, {Raw: "/old/decision.md"}}})
	if err != nil || links.Results[0].TargetUID != "scrolls:doc:docs/guide" || links.Results[1].TargetUID != a.UID().String() {
		t.Fatalf("ADR links: %+v %v", links, err)
	}
	req = ImportBatchRequest{ProjectID: p.ID, Caller: harnessCaller(), ExpectedAliasesRevision: out.AliasesRevision, Tickets: []ImportTicketItem{{Title: "Conflict", Aliases: []string{"old/issue"}}}}
	_, err = env.svc.ImportBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if env.repo.CurrentTicketSeq(p.ID) != 1 {
		t.Fatal("conflicting alias created a ticket")
	}
}

func TestImportBatchRejectsInvalidHistory(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	last := env.auditLog.LastID()
	for _, tc := range []struct {
		name string
		req  ImportBatchRequest
		code domain.ErrorCode
	}{
		{"duplicate ref", ImportBatchRequest{Epics: []ImportEpicItem{{Title: "Epic", Ref: "x"}}, Tickets: []ImportTicketItem{{Title: "Ticket", Ref: "x"}}}, domain.ErrCodeValidationError},
		{"ambiguous worklog", ImportBatchRequest{Tickets: []ImportTicketItem{{Title: "Task", Worklog: []WorklogEntryInput{{Actor: "a | b", Body: "hello"}}}}}, domain.ErrCodeValidationError},
		{"epic cycle", ImportBatchRequest{Epics: []ImportEpicItem{{Title: "A", Ref: "a", DependsOn: []string{"b"}}, {Title: "B", Ref: "b", DependsOn: []string{"scrolls:epic:EPIC-001"}}}}, domain.ErrCodeValidationError},
		{"open ticket", ImportBatchRequest{Epics: []ImportEpicItem{{Title: "A", Ref: "a", Status: domain.EpicStatusDone}}, Tickets: []ImportTicketItem{{Title: "T", EpicRef: "a"}, {Title: "Done", EpicRef: "a", Status: domain.TicketStatusDone}}}, domain.ErrCodePreconditionFailed},
		{"unmet dependencies", ImportBatchRequest{Epics: []ImportEpicItem{{Title: "A", Body: epicBody, Status: domain.EpicStatusActive, DependsOn: []string{"b"}}, {Title: "B", Ref: "b"}}}, domain.ErrCodePreconditionFailed},
		{"unknown doc", ImportBatchRequest{Epics: []ImportEpicItem{{Title: "A", RelatedDocRefs: []string{"docs/missing"}}}}, domain.ErrCodeNotFound},
		{"wrong type", ImportBatchRequest{ADRs: []ImportADRItem{{Title: "A", Ref: "a"}}, Tickets: []ImportTicketItem{{Title: "T", EpicRef: "a"}}}, domain.ErrCodeValidationError},
		{"missing project", ImportBatchRequest{Tickets: []ImportTicketItem{{Title: "T", DependsOn: []string{"other:ticket:OTHER-001"}}}}, domain.ErrCodeNotFound},
		{"implicit acceptance", ImportBatchRequest{ADRs: []ImportADRItem{{Title: "A", Ref: "a", Status: domain.ADRStatusAccepted}, {Title: "B", Supersedes: "a"}}}, domain.ErrCodeValidationError},
		{"two successors", ImportBatchRequest{ADRs: []ImportADRItem{{Title: "A", Ref: "a", Status: domain.ADRStatusAccepted}, {Title: "B", Status: domain.ADRStatusAccepted, Supersedes: "a"}, {Title: "C", Status: domain.ADRStatusAccepted, Supersedes: "a"}}}, domain.ErrCodePreconditionFailed},
		{"colliding paths", ImportBatchRequest{Tickets: []ImportTicketItem{{Title: "A", SourcePath: ptrStr("path.md")}, {Title: "B", Aliases: []string{"path.md"}}}}, domain.ErrCodeConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.ProjectID, tc.req.Caller = p.ID, harnessCaller()
			_, err := env.svc.ImportBatch(t.Context(), tc.req)
			assertDomainErrorCode(t, err, tc.code)
			if env.auditLog.LastID() != last || env.repo.CurrentADRSeq(p.ID)+env.repo.CurrentEpicSeq(p.ID)+env.repo.CurrentTicketSeq(p.ID) != 0 {
				t.Fatal("invalid batch changed state")
			}
		})
	}
}

func TestImportBatchIndexFailure(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ctx := t.Context()
	req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Tickets: []ImportTicketItem{{Title: "Trace", ExternalSource: ptrStr("legacy"), ExternalID: ptrStr("trace"), Aliases: []string{"trace.txt"}}}}
	if _, err := env.db.SQL().Exec("CREATE TRIGGER fail_import BEFORE INSERT ON project_aliases BEGIN SELECT RAISE(FAIL,'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	out, err := env.svc.ImportBatch(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if de.Details["disk_saved"] != true || de.Details["run_id"] != req.Caller.RunID || env.indexer.DirtyCount() < 2 {
		t.Fatalf("dirty: %+v", de)
	}
	if _, err := env.db.SQL().Exec("DROP TRIGGER fail_import"); err != nil {
		t.Fatal(err)
	}
	receipt, err := env.svc.ImportBatch(ctx, ImportBatchRequest{ProjectID: p.ID, Caller: req.Caller, LookupRun: true})
	if err != nil || receipt.CreatedCount != 1 || receipt.IDMap["trace"] != out.Tickets[0].ID || receipt.Mappings[0].Revision != out.Tickets[0].Revision {
		t.Fatalf("receipt: %+v %v", receipt, err)
	}
	again, err := env.svc.ImportBatch(ctx, req)
	if err != nil || again.CreatedCount != 0 || again.ExistingCount != 1 || env.repo.CurrentTicketSeq(p.ID) != 1 {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if err := env.indexer.ProcessDirty(ctx); err != nil {
		t.Fatal(err)
	}
	links, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: p.ID, SourceUID: out.Tickets[0].UID().String(), Links: []sqlite.LinkAddress{{Raw: "trace.txt"}}})
	if err != nil || links.Results[0].TargetUID != out.Tickets[0].UID().String() {
		t.Fatalf("recovery: %+v %v", links, err)
	}
}

func TestImportBatchMaintenance(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ctx := t.Context()
	initial, err := env.svc.ImportBatch(ctx, ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, ADRs: []ImportADRItem{{Title: "Final", Status: domain.ADRStatusAccepted}}})
	if err != nil {
		t.Fatal(err)
	}
	a := initial.ADRs[0]
	p, err = env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, ExpectedRevision: p.Revision, Status: domain.ProjectStatusArchived})
	if err != nil {
		t.Fatal(err)
	}
	req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Tickets: []ImportTicketItem{{Title: "Historical", Status: domain.TicketStatusDone}}}
	req.Caller.RunID = "archive-1"
	check := func(code domain.ErrorCode) {
		t.Helper()
		_, err := env.svc.ImportBatch(ctx, req)
		assertDomainErrorCode(t, err, code)
	}
	check(domain.ErrCodePreconditionFailed)
	req.Maintenance = true
	check(domain.ErrCodeValidationError)
	req.MaintenanceReason = "historical migration"
	req.ExpectedProjectRevision = "old"
	check(domain.ErrCodeConflict)
	req.ExpectedProjectRevision = p.Revision
	check(domain.ErrCodePreconditionFailed)
	req.DryRun = true
	req.Caller.Role = domain.RoleAgent
	check(domain.ErrCodeForbidden)
	req.Caller.Role = domain.RoleHarness
	req.ADRs = []ImportADRItem{{Title: "Change", Status: domain.ADRStatusAccepted, Supersedes: a.ID, ExpectedSupersedesRevision: a.Revision}}
	check(domain.ErrCodePreconditionFailed)
	req.ADRs = nil
	plan, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun, req.PlanID = false, plan.PlanID
	req.Tickets[0].Title = "Other"
	check(domain.ErrCodeConflict)
	req.Tickets[0].Title = "Historical"
	if env.repo.CurrentTicketSeq(p.ID) != 0 {
		t.Fatal("stale plan wrote ticket")
	}
	start := make(chan struct{})
	agent := make(chan error, 1)
	go func() {
		<-start
		_, err := env.svc.CreateTicket(ctx, CreateTicketRequest{ProjectID: p.ID, Caller: agentCaller(), Title: "Not allowed"})
		agent <- err
	}()
	close(start)
	out, err := env.svc.ImportBatch(ctx, req)
	if err != nil || out.CreatedCount != 1 {
		t.Fatalf("maintenance: %+v %v", out, err)
	}
	assertDomainErrorCode(t, <-agent, domain.ErrCodePreconditionFailed)
	retry, err := env.svc.ImportBatch(ctx, req)
	if err != nil || retry.CreatedCount != 0 || retry.ExistingCount != 1 || retry.Tickets[0].ID != out.Tickets[0].ID {
		t.Fatalf("maintenance retry: %+v %v", retry, err)
	}
	current, _, err := env.repo.ReadProject(p.ID)
	if err != nil || current.Status != domain.ProjectStatusArchived || current.Revision != p.Revision || env.repo.CurrentTicketSeq(p.ID) != 1 {
		t.Fatalf("project: %+v %v", current, err)
	}
	events, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{RunID: req.Caller.RunID, Action: "import_batch"})
	if err != nil || len(events) != 1 || events[0].Details["maintenance_reason"] != req.MaintenanceReason {
		t.Fatalf("audit: %+v %v", events, err)
	}
	req.Maintenance = false
	check(domain.ErrCodePreconditionFailed)
}

func TestImportBatchPlanRevisionsAndAuditFailure(t *testing.T) {
	env := newTestEnv(t)
	project := createDefaultProject(t, env)
	ctx := t.Context()
	req := ImportBatchRequest{ProjectID: project.ID, Caller: harnessCaller(), DryRun: true,
		Tickets: []ImportTicketItem{
			{Title: "A", ExternalSource: ptrStr("first"), ExternalID: ptrStr("123"), DependsOn: []string{"second:123"}},
			{Title: "B", ExternalSource: ptrStr("second"), ExternalID: ptrStr("123")},
		},
	}
	preview, err := env.svc.ImportBatch(ctx, req)
	if err != nil || preview.IDMap["123"] != "" || preview.Tickets[0].DependsOn[0] != preview.IDMap["second:123"] {
		t.Fatalf("qualified refs: %+v %v", preview, err)
	}
	req.DryRun, req.PlanID = false, preview.PlanID
	// Change the canonical registry between preview and commit.
	epic := createTestEpic(t, env)
	registry, err := env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: harnessCaller(), ProjectID: project.ID, Aliases: []AliasChange{{Raw: "legacy", TargetUID: epic.UID().String()}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.ImportBatch(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["reason"] != "stale_plan" {
		t.Fatalf("unexpected conflict: %+v", de)
	}
	req.PlanID = ""
	req.ExpectedAliasesRevision = registry.Revision
	req.Tickets[0].Aliases = []string{"other"}
	events := env.auditLog.EventsPath()
	if err := os.Rename(events, events+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(events, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.ImportBatch(ctx, req); err == nil {
		t.Fatal("expected unavailable audit log to abort import")
	}
	reg, _, err := env.repo.ReadAliases(project.ID)
	if err != nil || reg.Revision != registry.Revision || env.repo.CurrentTicketSeq(project.ID) != 0 {
		t.Fatalf("rollback: %+v %v", reg, err)
	}
	if _, _, err := env.repo.ReadTicket(project.ID, "SCROLLS-001"); err == nil {
		t.Fatal("ticket on disk after rollback")
	}
}
