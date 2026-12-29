package app

import (
	"context"
	"strings"
	"sync"
	"testing"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/sqlite"
)

func assertDocHistory(t *testing.T, env *testEnv, docs ...*domain.Doc) {
	t.Helper()
	uid := docs[0].UID()
	versions, err := env.repo.ListDocVersions(uid)
	if err != nil || len(versions) != len(docs) {
		t.Fatalf("%s history: %+v %v", uid, versions, err)
	}
	for i, v := range versions {
		_, raw, err := env.repo.ReadDocVersion(uid, v.VersionID)
		if err != nil || v.Revision != docs[i].Revision || markdown.ComputeRevision(raw) != v.Revision ||
			v.Actor == "" || v.RunID == "" || v.OperationID == "" {
			t.Fatalf("version %d: %+v %v", i, v, err)
		}
	}
}

func TestDocCreateAndStatusRules(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	// Create an ADR so we can reference it from related_adrs.
	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Core Architecture",
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}

	// Agent cannot create a doc directly in active status.
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/api",
		Title:     "API Reference",
		Status:    domain.DocStatusActive,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Agent cannot create a doc directly in deprecated status, while harness can (for historical import).
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/legacy",
		Title:     "Legacy",
		Status:    domain.DocStatusDeprecated,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	depDoc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/legacy",
		Title:     "Legacy",
		Status:    domain.DocStatusDeprecated,
	})
	if err != nil {
		t.Fatalf("CreateDoc(harness deprecated): %v", err)
	}
	if depDoc.Status != domain.DocStatusDeprecated {
		t.Fatalf("expected deprecated status, got %s", depDoc.Status)
	}

	// Invalid doc IDs are rejected.
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/../escape",
		Title:     "Escape",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)

	// Missing related ADR returns NOT_FOUND.
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:      agentCaller(),
		ProjectID:   "scrolls",
		DocID:       "docs/draft-guide",
		Title:       "Draft Guide",
		RelatedADRs: []string{"ADR-999"},
	})
	assertDomainErrorCode(t, err, domain.ErrCodeNotFound)

	sub, unsub := env.events.Subscribe()
	defer unsub()

	// Agent creates a draft doc (default status).
	draftDoc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:      agentCaller(),
		ProjectID:   "scrolls",
		DocID:       "docs/guides/getting-started",
		Title:       "Getting Started",
		Tags:        []string{"guide", "onboarding", "guide"},
		RelatedADRs: []string{adr1.ID},
		Body:        "## Overview\n\nWelcome to Scrolls.",
	})
	if err != nil {
		t.Fatalf("CreateDoc(agent): %v", err)
	}
	if draftDoc.Status != domain.DocStatusDraft {
		t.Fatalf("expected draft status, got %s", draftDoc.Status)
	}
	if len(draftDoc.Tags) != 2 {
		t.Fatalf("expected deduplicated tags, got %v", draftDoc.Tags)
	}

	ev := <-sub
	if ev.Type != audit.EventEntityCreated || ev.EntityUID != "scrolls:doc:docs/guides/getting-started" {
		t.Fatalf("unexpected SSE event: %+v", ev)
	}

	// Duplicate doc creation returns CONFLICT with current_revision.
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/guides/getting-started",
		Title:     "Duplicate",
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != draftDoc.Revision {
		t.Fatalf("expected current_revision %q, got %v", draftDoc.Revision, de.Details["current_revision"])
	}

	// Harness creates an active doc directly.
	activeDoc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/architecture",
		Title:     "Architecture",
		Status:    domain.DocStatusActive,
		Body:      "## Components\n\nCore server.",
	})
	if err != nil {
		t.Fatalf("CreateDoc(harness active): %v", err)
	}
	if activeDoc.Status != domain.DocStatusActive {
		t.Fatalf("expected active status, got %s", activeDoc.Status)
	}
}

func TestDocSectionAndAppendEditing(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	initialBody := strings.Join([]string{
		"## Overview",
		"",
		"Intro paragraph.",
		"",
		"```markdown",
		"## Fenced Heading",
		"Not a real heading.",
		"```",
		"",
		"## Endpoints",
		"",
		"### Health",
		"",
		"GET /healthz",
		"",
		"## Notes",
		"",
		"Original notes.",
	}, "\n")

	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/http-api",
		Title:     "HTTP API",
		Status:    domain.DocStatusActive,
		Body:      initialBody,
	})
	if err != nil {
		t.Fatalf("CreateDoc: %v", err)
	}

	// Updating a heading that only exists inside a fenced code block returns NOT_FOUND.
	_, err = env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Heading:          "Fenced Heading",
		Content:          "Should fail",
		ExpectedRevision: doc.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeNotFound)

	// Agent updates the H3 "Health" section.
	doc2, err := env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Heading:          "### Health",
		Content:          "GET /api/health returns JSON stats.",
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateDocSection: %v", err)
	}
	if !strings.Contains(doc2.Body, "GET /api/health returns JSON stats.") {
		t.Fatalf("expected updated section content, got:\n%s", doc2.Body)
	}
	if !strings.Contains(doc2.Body, "## Fenced Heading") || !strings.Contains(doc2.Body, "Original notes.") {
		t.Fatalf("expected sibling sections and fenced block preserved, got:\n%s", doc2.Body)
	}

	// Stale revision on UpdateDocSection returns CONFLICT.
	_, err = env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Heading:          "Notes",
		Content:          "Stale update",
		ExpectedRevision: doc.Revision,
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != doc2.Revision {
		t.Fatalf("expected current_revision %q, got %v", doc2.Revision, de.Details["current_revision"])
	}

	// AppendDoc appends a new section (including a duplicate heading to test AMBIGUOUS_SECTION).
	doc3, err := env.svc.AppendDoc(ctx, AppendDocRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Content:          "## Notes\n\nSecond notes section for ambiguity test.",
		ExpectedRevision: doc2.Revision,
	})
	if err != nil {
		t.Fatalf("AppendDoc: %v", err)
	}
	if !strings.Contains(doc3.Body, "Second notes section for ambiguity test.") {
		t.Fatalf("expected appended content, got:\n%s", doc3.Body)
	}

	// Empty AppendDoc content returns VALIDATION_ERROR.
	_, err = env.svc.AppendDoc(ctx, AppendDocRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Content:          "   \n  ",
		ExpectedRevision: doc3.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)

	// Duplicate "## Notes" heading returns AMBIGUOUS_SECTION.
	_, err = env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/http-api",
		Heading:          "Notes",
		Content:          "Which one?",
		ExpectedRevision: doc3.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeAmbiguousSection)

	// Verify FTS5 index reflects updated & appended content.
	searchRes, err := env.svc.Search(ctx, sqlite.SearchOptions{
		Query:   "ambiguity",
		Project: "scrolls",
		Type:    domain.EntityTypeDoc,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(searchRes) != 1 || searchRes[0].UID != "scrolls:doc:docs/http-api" {
		t.Fatalf("unexpected search results: %+v", searchRes)
	}
	assertDocHistory(t, env, doc, doc2, doc3)
}

func TestDocReplaceBodyAndDeprecatedImmutability(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	// Create draft doc.
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/runbook",
		Title:     "Runbook",
		Body:      "## Steps\n\nStep 1.",
	})
	if err != nil {
		t.Fatalf("CreateDoc: %v", err)
	}

	// Agent CAN ReplaceDocBody while doc is draft.
	doc, err = env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Body:             "## Steps\n\nStep 1 (draft rewrite).",
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("ReplaceDocBody(agent draft): %v", err)
	}

	// Agent CANNOT change doc status.
	_, err = env.svc.SetDocStatus(ctx, SetDocStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Status:           domain.DocStatusActive,
		ExpectedRevision: doc.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness activates the doc.
	doc, err = env.svc.SetDocStatus(ctx, SetDocStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Status:           domain.DocStatusActive,
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("SetDocStatus(active): %v", err)
	}

	// Agent CANNOT ReplaceDocBody on an active doc (FORBIDDEN).
	_, err = env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Body:             "## Steps\n\nForbidden overwrite.",
		ExpectedRevision: doc.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness CAN ReplaceDocBody on an active doc.
	doc, err = env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Body:             "## Steps\n\nHarness active rewrite.",
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("ReplaceDocBody(harness active): %v", err)
	}

	// Harness deprecates the doc.
	doc, err = env.svc.SetDocStatus(ctx, SetDocStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Status:           domain.DocStatusDeprecated,
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("SetDocStatus(deprecated): %v", err)
	}

	// Any edit to a deprecated doc returns IMMUTABLE_ENTITY (for both agent and harness).
	for _, caller := range []Caller{agentCaller(), harnessCaller()} {
		_, err = env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
			Caller:           caller,
			ProjectID:        "scrolls",
			DocID:            "docs/runbook",
			Heading:          "Steps",
			Content:          "Blocked",
			ExpectedRevision: doc.Revision,
		})
		assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

		_, err = env.svc.AppendDoc(ctx, AppendDocRequest{
			Caller:           caller,
			ProjectID:        "scrolls",
			DocID:            "docs/runbook",
			Content:          "## Appendix\n\nBlocked",
			ExpectedRevision: doc.Revision,
		})
		assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

		_, err = env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{
			Caller:           caller,
			ProjectID:        "scrolls",
			DocID:            "docs/runbook",
			Body:             "Blocked",
			ExpectedRevision: doc.Revision,
		})
		assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)
	}

	// Harness can transition deprecated -> active again, restoring editability.
	doc, err = env.svc.SetDocStatus(ctx, SetDocStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Status:           domain.DocStatusActive,
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("SetDocStatus(reactivate): %v", err)
	}
	doc, err = env.svc.AppendDoc(ctx, AppendDocRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		DocID:            "docs/runbook",
		Content:          "## Recovery\n\nRestored.",
		ExpectedRevision: doc.Revision,
	})
	if err != nil {
		t.Fatalf("AppendDoc after reactivation: %v", err)
	}
	if !strings.Contains(doc.Body, "Restored.") {
		t.Fatalf("expected appended section after reactivation")
	}

	// Audit log contains all 7 successful mutations on docs/runbook.
	events, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: "scrolls:doc:docs/runbook"})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(events) != 7 {
		t.Fatalf("expected 7 audit events for doc, got %d", len(events))
	}
}

func TestDocConcurrentSectionUpdatesRace(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		DocID:     "docs/concurrent",
		Title:     "Concurrent Doc",
		Status:    domain.DocStatusActive,
		Body:      "## Section\n\nInitial.",
	})
	if err != nil {
		t.Fatalf("CreateDoc: %v", err)
	}

	const workers = 8
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successes int
		conflicts int
		otherErrs []error
	)

	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := env.svc.UpdateDocSection(ctx, UpdateDocSectionRequest{
				Caller:           agentCaller(),
				ProjectID:        "scrolls",
				DocID:            "docs/concurrent",
				Heading:          "Section",
				Content:          "Updated by worker.",
				ExpectedRevision: doc.Revision,
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
			} else if code, ok := domain.ErrorCodeOf(err); ok && code == domain.ErrCodeConflict {
				conflicts++
			} else {
				otherErrs = append(otherErrs, err)
			}
		}()
	}

	close(start)
	wg.Wait()

	if len(otherErrs) > 0 {
		t.Fatalf("unexpected errors: %v", otherErrs)
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("expected 1 success and %d conflicts, got %d successes and %d conflicts", workers-1, successes, conflicts)
	}
	current, _, err := env.repo.ReadDoc(doc.Project, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDocHistory(t, env, doc, current)
}
