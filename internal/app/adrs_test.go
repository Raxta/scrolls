package app

import (
	"context"
	"sync"
	"testing"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func createTestProject(t *testing.T, env *testEnv) *domain.Project {
	t.Helper()
	proj, err := env.svc.CreateProject(context.Background(), CreateProjectRequest{
		Caller:        harnessCaller(),
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls Tracker",
		WorkspaceRoot: env.workspaceDir,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return proj
}

func TestADRLifecycleAndImmutability(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	sub, unsub := env.events.Subscribe()
	defer unsub()

	// Agent creates a proposed ADR.
	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		Title:     "Use SQLite FTS5",
		Body:      "## Context\n\nInitial proposal.",
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}
	if adr1.ID != "ADR-001" || adr1.Status != domain.ADRStatusProposed {
		t.Fatalf("unexpected ADR-001: %+v", adr1)
	}
	if adr1.Revision == "" {
		t.Fatalf("expected non-empty revision")
	}

	ev := <-sub
	if ev.Type != audit.EventEntityCreated || ev.EntityUID != "scrolls:adr:ADR-001" {
		t.Fatalf("unexpected SSE event: %+v", ev)
	}

	// Agent updates the proposed ADR.
	updatedTitle := "Use SQLite FTS5 with WAL"
	updatedBody := "## Context\n\nRefined proposal with WAL mode."
	adr1Updated, err := env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1.Revision,
		Title:            &updatedTitle,
		Body:             &updatedBody,
	})
	if err != nil {
		t.Fatalf("UpdateProposedADR: %v", err)
	}
	if adr1Updated.Title != updatedTitle || adr1Updated.Body != updatedBody {
		t.Fatalf("unexpected updated ADR: %+v", adr1Updated)
	}
	if adr1Updated.Revision == adr1.Revision {
		t.Fatalf("expected revision to change after UpdateProposedADR")
	}

	ev = <-sub
	if ev.Type != audit.EventEntityUpdated || ev.Payload["action"] != "adr.update_proposed" {
		t.Fatalf("unexpected SSE event: %+v", ev)
	}

	// Stale revision on UpdateProposedADR returns CONFLICT.
	_, err = env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1.Revision,
		Body:             &updatedBody,
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != adr1Updated.Revision {
		t.Fatalf("expected current_revision %q, got %v", adr1Updated.Revision, de.Details["current_revision"])
	}

	// Agent cannot accept, reject, or supersede an ADR.
	_, err = env.svc.AcceptADR(ctx, AcceptADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1Updated.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	_, err = env.svc.RejectADR(ctx, RejectADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1Updated.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	_, err = env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: adr1Updated.Revision,
		Title:            "Attempt by agent",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Cannot supersede a proposed ADR.
	_, err = env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: adr1Updated.Revision,
		Title:            "Too early",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeInvalidTransition)

	// Harness accepts ADR-001.
	adr1Accepted, err := env.svc.AcceptADR(ctx, AcceptADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1Updated.Revision,
	})
	if err != nil {
		t.Fatalf("AcceptADR: %v", err)
	}
	if adr1Accepted.Status != domain.ADRStatusAccepted {
		t.Fatalf("expected accepted, got %s", adr1Accepted.Status)
	}

	ev = <-sub
	if ev.Type != audit.EventEntityUpdated || ev.Payload["action"] != "adr.accept" {
		t.Fatalf("unexpected SSE event: %+v", ev)
	}

	// Any attempt to edit an accepted ADR returns IMMUTABLE_ENTITY (for both agent and harness).
	newText := "Mutated text"
	_, err = env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1Accepted.Revision,
		Body:             &newText,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

	_, err = env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: "stale-rev",
		Body:             &newText,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

	// Cannot accept or reject an already accepted ADR.
	_, err = env.svc.RejectADR(ctx, RejectADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: adr1Accepted.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeInvalidTransition)

	// Create ADR-002 and reject it.
	adr2, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Use XML for Frontmatter",
		Body:      "Rejected proposal.",
	})
	if err != nil {
		t.Fatalf("CreateADR(ADR-002): %v", err)
	}
	if adr2.ID != "ADR-002" {
		t.Fatalf("expected ADR-002, got %s", adr2.ID)
	}
	<-sub // consume created

	adr2Rejected, err := env.svc.RejectADR(ctx, RejectADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-002",
		ExpectedRevision: adr2.Revision,
	})
	if err != nil {
		t.Fatalf("RejectADR: %v", err)
	}
	if adr2Rejected.Status != domain.ADRStatusRejected {
		t.Fatalf("expected rejected, got %s", adr2Rejected.Status)
	}

	// Editing a rejected ADR returns IMMUTABLE_ENTITY.
	_, err = env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-002",
		ExpectedRevision: adr2Rejected.Revision,
		Body:             &newText,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

	// Cannot supersede a rejected ADR.
	_, err = env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-002",
		ExpectedRevision: adr2Rejected.Revision,
		Title:            "Cannot supersede rejected",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeInvalidTransition)
}

func TestSupersedeADR(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Original Auth Model",
		Body:      "## Decision\n\nSingle static token.",
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}
	adr1Accepted, err := env.svc.AcceptADR(ctx, AcceptADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            adr1.ID,
		ExpectedRevision: adr1.Revision,
	})
	if err != nil {
		t.Fatalf("AcceptADR: %v", err)
	}

	sub, unsub := env.events.Subscribe()
	defer unsub()

	// Stale revision on SupersedeADR returns CONFLICT and must not consume a SEQ number.
	_, err = env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: adr1.Revision,
		Title:            "Dual-contour Bearer Auth",
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != adr1Accepted.Revision {
		t.Fatalf("expected current_revision %q, got %v", adr1Accepted.Revision, de.Details["current_revision"])
	}

	// Perform valid SupersedeADR.
	res, err := env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: adr1Accepted.Revision,
		Title:            "Dual-contour Bearer Auth",
		Body:             "## Decision\n\nSeparate harness and agent tokens.",
	})
	if err != nil {
		t.Fatalf("SupersedeADR: %v", err)
	}

	if res.NewADR.ID != "ADR-002" {
		t.Fatalf("expected new ADR ID ADR-002 (no wasted SEQ), got %s", res.NewADR.ID)
	}
	if res.NewADR.Status != domain.ADRStatusAccepted {
		t.Fatalf("expected new ADR status accepted, got %s", res.NewADR.Status)
	}
	if res.NewADR.Supersedes == nil || *res.NewADR.Supersedes != "ADR-001" {
		t.Fatalf("expected new ADR supersedes=ADR-001, got %v", res.NewADR.Supersedes)
	}
	if res.NewADR.SupersededBy != nil {
		t.Fatalf("expected new ADR superseded_by=nil, got %v", res.NewADR.SupersededBy)
	}

	if res.OldADR.ID != "ADR-001" || res.OldADR.Status != domain.ADRStatusSuperseded {
		t.Fatalf("expected old ADR superseded, got %+v", res.OldADR)
	}
	if res.OldADR.SupersededBy == nil || *res.OldADR.SupersededBy != "ADR-002" {
		t.Fatalf("expected old ADR superseded_by=ADR-002, got %v", res.OldADR.SupersededBy)
	}

	// Verify SSE events: created for ADR-002, updated for ADR-001.
	ev1 := <-sub
	ev2 := <-sub
	if ev1.Type != audit.EventEntityCreated || ev1.EntityUID != "scrolls:adr:ADR-002" {
		t.Fatalf("unexpected first SSE event: %+v", ev1)
	}
	if ev2.Type != audit.EventEntityUpdated || ev2.EntityUID != "scrolls:adr:ADR-001" {
		t.Fatalf("unexpected second SSE event: %+v", ev2)
	}

	// Verify both entities are in SQLite with expected links and revisions.
	newDetail, err := env.svc.GetEntity(ctx, "scrolls:adr:ADR-002")
	if err != nil {
		t.Fatalf("GetEntity(ADR-002): %v", err)
	}
	if newDetail.Status != string(domain.ADRStatusAccepted) || newDetail.Revision != res.NewADR.Revision {
		t.Fatalf("unexpected ADR-002 detail: %+v", newDetail)
	}
	foundSupersedesLink := false
	for _, link := range newDetail.OutgoingLinks {
		if link.LinkType == domain.LinkTypeSupersedes && link.TargetUID == "scrolls:adr:ADR-001" {
			foundSupersedesLink = true
		}
	}
	if !foundSupersedesLink {
		t.Fatalf("expected supersedes link from ADR-002 to ADR-001, got %+v", newDetail.OutgoingLinks)
	}

	oldDetail, err := env.svc.GetEntity(ctx, "scrolls:adr:ADR-001")
	if err != nil {
		t.Fatalf("GetEntity(ADR-001): %v", err)
	}
	if oldDetail.Status != string(domain.ADRStatusSuperseded) || oldDetail.Revision != res.OldADR.Revision {
		t.Fatalf("unexpected ADR-001 detail: %+v", oldDetail)
	}

	// Full reindex + validate confirms symmetric supersedes/superseded_by without errors.
	if _, err := env.indexer.FullReindex(ctx); err != nil {
		t.Fatalf("FullReindex: %v", err)
	}
	report, err := env.indexer.Validate(ctx)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid() {
		t.Fatalf("expected valid index after SupersedeADR, got errors: %+v", report.Issues)
	}

	// Editing a superseded ADR returns IMMUTABLE_ENTITY.
	editBody := "Cannot edit superseded"
	_, err = env.svc.UpdateProposedADR(ctx, UpdateProposedADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            "ADR-001",
		ExpectedRevision: res.OldADR.Revision,
		Body:             &editBody,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)

	// Superseding an already superseded ADR returns INVALID_TRANSITION.
	_, err = env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: res.OldADR.Revision,
		Title:            "Double supersede",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeInvalidTransition)

	// Audit log contains entries for both ADRs.
	oldAudit, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: "scrolls:adr:ADR-001"})
	if err != nil {
		t.Fatalf("ListAuditEvents(ADR-001): %v", err)
	}
	if len(oldAudit) != 3 { // create, accept, supersede
		t.Fatalf("expected 3 audit events for ADR-001, got %d", len(oldAudit))
	}
	newAudit, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: "scrolls:adr:ADR-002"})
	if err != nil {
		t.Fatalf("ListAuditEvents(ADR-002): %v", err)
	}
	if len(newAudit) != 1 || newAudit[0].Action != "adr.create" {
		t.Fatalf("expected 1 adr.create audit event for ADR-002, got %+v", newAudit)
	}
}

func TestSupersedeADRConcurrentRace(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Base ADR",
		Body:      "Base body",
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}
	adr1Accepted, err := env.svc.AcceptADR(ctx, AcceptADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            adr1.ID,
		ExpectedRevision: adr1.Revision,
	})
	if err != nil {
		t.Fatalf("AcceptADR: %v", err)
	}

	const workers = 6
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
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := env.svc.SupersedeADR(ctx, SupersedeADRRequest{
				Caller:           harnessCaller(),
				ProjectID:        "scrolls",
				OldADRID:         "ADR-001",
				ExpectedRevision: adr1Accepted.Revision,
				Title:            "Concurrent Replacement",
				Body:             "Replacement body",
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
		}(i)
	}

	// Also race a concurrent CreateADR to verify projectMutex -> oldADRMutex lock order never deadlocks.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		_, err := env.svc.CreateADR(ctx, CreateADRRequest{
			Caller:    agentCaller(),
			ProjectID: "scrolls",
			Title:     "Concurrent Proposed ADR",
		})
		if err != nil {
			mu.Lock()
			otherErrs = append(otherErrs, err)
			mu.Unlock()
		}
	}()

	close(start)
	wg.Wait()

	if len(otherErrs) > 0 {
		t.Fatalf("unexpected errors during concurrent supersede: %v", otherErrs)
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("expected 1 success and %d conflicts, got %d successes and %d conflicts", workers-1, successes, conflicts)
	}

	report, err := env.indexer.Validate(ctx)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid() {
		t.Fatalf("expected valid index after concurrent supersede, got %+v", report.Issues)
	}
}

func TestSupersedeADRDirtyFallback(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createTestProject(t, env)

	adr1, err := env.svc.CreateADR(ctx, CreateADRRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Before DB Failure",
	})
	if err != nil {
		t.Fatalf("CreateADR: %v", err)
	}
	adr1Accepted, err := env.svc.AcceptADR(ctx, AcceptADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		ADRID:            adr1.ID,
		ExpectedRevision: adr1.Revision,
	})
	if err != nil {
		t.Fatalf("AcceptADR: %v", err)
	}

	// Close SQLite to force an index failure after both files are written to disk.
	if err := env.db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	res, err := env.svc.SupersedeADR(ctx, SupersedeADRRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		OldADRID:         "ADR-001",
		ExpectedRevision: adr1Accepted.Revision,
		Title:            "After DB Failure",
	})
	assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if res == nil || res.NewADR == nil || res.OldADR == nil {
		t.Fatalf("expected both OldADR and NewADR returned on INDEX_DIRTY")
	}
	if env.indexer.DirtyCount() < 2 {
		t.Fatalf("expected at least 2 dirty paths queued, got %d", env.indexer.DirtyCount())
	}

	// Verify both files were persisted symmetrically on disk.
	diskNew, _, err := env.repo.ReadADR("scrolls", res.NewADR.ID)
	if err != nil {
		t.Fatalf("ReadADR(new): %v", err)
	}
	diskOld, _, err := env.repo.ReadADR("scrolls", res.OldADR.ID)
	if err != nil {
		t.Fatalf("ReadADR(old): %v", err)
	}
	if diskNew.Status != domain.ADRStatusAccepted || diskNew.Supersedes == nil || *diskNew.Supersedes != "ADR-001" {
		t.Fatalf("unexpected new ADR on disk: %+v", diskNew)
	}
	if diskOld.Status != domain.ADRStatusSuperseded || diskOld.SupersededBy == nil || *diskOld.SupersededBy != res.NewADR.ID {
		t.Fatalf("unexpected old ADR on disk: %+v", diskOld)
	}
}
