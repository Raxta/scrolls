package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
)

func createDefaultProject(t *testing.T, env *testEnv) *domain.Project {
	t.Helper()
	if err := os.MkdirAll(env.workspaceDir, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	proj, err := env.svc.CreateProject(context.Background(), CreateProjectRequest{
		Caller:        harnessCaller(),
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls",
		WorkspaceRoot: env.workspaceDir,
		Body:          "Test project",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return proj
}

func TestTicketLifecycleAndAgentPreconditions(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	// Agent cannot create ticket directly in "ready".
	_, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    agentCaller(),
		ProjectID: "scrolls",
		Title:     "Agent ready ticket",
		Status:    domain.TicketStatusReady,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness creates dependency ticket SCROLLS-001 in ready.
	depTicket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Base dependency",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityHigh,
	})
	if err != nil {
		t.Fatalf("CreateTicket dep: %v", err)
	}
	if depTicket.ID != "SCROLLS-001" {
		t.Fatalf("expected SCROLLS-001, got %s", depTicket.ID)
	}

	// Harness creates SCROLLS-002 depending on SCROLLS-001 with requires_evidence: true.
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		Title:            "Implement feature with evidence",
		Status:           domain.TicketStatusReady,
		Priority:         domain.TicketPriorityCritical,
		RequiresEvidence: true,
		DependsOn:        []string{"SCROLLS-001"},
		Labels:           []string{"backend", "app"},
		Body:             "## Description\n\nBuild feature.",
	})
	if err != nil {
		t.Fatalf("CreateTicket main: %v", err)
	}
	if ticket.ID != "SCROLLS-002" {
		t.Fatalf("expected SCROLLS-002, got %s", ticket.ID)
	}

	// Agent cannot start SCROLLS-002 while SCROLLS-001 is not done.
	_, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusInProgress,
		ExpectedRevision: ticket.Revision,
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "unmet_dependencies" {
		t.Fatalf("expected unmet_dependencies, got %v", de.Details["reason"])
	}

	// Harness marks SCROLLS-001 as done.
	_, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         depTicket.ID,
		Status:           domain.TicketStatusDone,
		ExpectedRevision: depTicket.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateTicketStatus dep done: %v", err)
	}

	// Now agent can move SCROLLS-002 to in_progress.
	ticket, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusInProgress,
		ExpectedRevision: ticket.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateTicketStatus in_progress: %v", err)
	}

	// Agent cannot move to review without Worklog -> PRECONDITION_FAILED (worklog_required).
	_, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusReview,
		ExpectedRevision: ticket.Revision,
	})
	de = assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "worklog_required" {
		t.Fatalf("expected worklog_required, got %v", de.Details["reason"])
	}

	// Agent appends a worklog entry.
	ticket, err = env.svc.AppendTicketWorklog(ctx, AppendTicketWorklogRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Body:             "Implemented core logic and unit tests.",
		ExpectedRevision: ticket.Revision,
	})
	if err != nil {
		t.Fatalf("AppendTicketWorklog: %v", err)
	}
	if len(ticket.Worklog) != 1 {
		t.Fatalf("expected 1 worklog entry, got %d", len(ticket.Worklog))
	}

	// Agent STILL cannot move to review because requires_evidence is true and 0 artifacts exist -> PRECONDITION_FAILED (evidence_required).
	_, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusReview,
		ExpectedRevision: ticket.Revision,
	})
	de = assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "evidence_required" {
		t.Fatalf("expected evidence_required, got %v", de.Details["reason"])
	}

	// Agent collects an artifact from workspace_root.
	proofPath := filepath.Join(env.workspaceDir, "test_output.log")
	if err := os.WriteFile(proofPath, []byte("PASS: all tests green\n"), 0o644); err != nil {
		t.Fatalf("write proof file: %v", err)
	}
	collectRes, err := env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: ticket.Revision,
		Mode:             artifacts.ModeMove,
		Items: []artifacts.CollectItem{
			{Path: "test_output.log", Caption: "Unit test log"},
		},
	})
	if err != nil {
		t.Fatalf("CollectTicketArtifacts: %v", err)
	}
	ticket = collectRes.Ticket

	// Now agent can move SCROLLS-002 to review!
	ticket, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusReview,
		ExpectedRevision: ticket.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateTicketStatus review: %v", err)
	}

	// Agent cannot close ticket to done.
	_, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusDone,
		ExpectedRevision: ticket.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness closes ticket to done.
	ticket, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		Status:           domain.TicketStatusDone,
		ExpectedRevision: ticket.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateTicketStatus done: %v", err)
	}
	if ticket.Status != domain.TicketStatusDone {
		t.Fatalf("expected done, got %s", ticket.Status)
	}
}

func TestUpdateTicketFieldsAndBodyPreservesWorklog(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	t1, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Ticket One",
		Body:      "## Description\n\nInitial description.",
	})
	if err != nil {
		t.Fatalf("CreateTicket t1: %v", err)
	}
	t2, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Ticket Two",
		DependsOn: []string{t1.ID},
	})
	if err != nil {
		t.Fatalf("CreateTicket t2: %v", err)
	}

	// Append worklog entry to t1.
	t1, err = env.svc.AppendTicketWorklog(ctx, AppendTicketWorklogRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		Body:             "Important progress note that must never be lost.",
		ExpectedRevision: t1.Revision,
	})
	if err != nil {
		t.Fatalf("AppendTicketWorklog: %v", err)
	}

	// Agent cannot call UpdateTicketBody or UpdateTicketFields.
	_, err = env.svc.UpdateTicketBody(ctx, UpdateTicketBodyRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		Body:             "Forbidden edit",
		ExpectedRevision: t1.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	newTitle := "Updated Ticket One"
	_, err = env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		ExpectedRevision: t1.Revision,
		Title:            &newTitle,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)

	// Harness cannot introduce a dependency cycle (t1 -> t2 -> t1).
	cycleDeps := []string{t2.ID}
	_, err = env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		ExpectedRevision: t1.Revision,
		DependsOn:        &cycleDeps,
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	if de.Details["reason"] != "dependency_cycle" {
		t.Fatalf("expected dependency_cycle, got %v", de.Details["reason"])
	}

	// Harness updates fields (title, priority, assignee, labels, requires_evidence).
	prio := domain.TicketPriorityCritical
	assignee := "agent-1"
	reqEv := true
	labels := []string{"backend", "critical"}
	t1, err = env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		ExpectedRevision: t1.Revision,
		Title:            &newTitle,
		Priority:         &prio,
		Assignee:         &assignee,
		RequiresEvidence: &reqEv,
		Labels:           &labels,
	})
	if err != nil {
		t.Fatalf("UpdateTicketFields: %v", err)
	}
	if t1.Title != newTitle || t1.Priority != prio || t1.Assignee == nil || *t1.Assignee != assignee || !t1.RequiresEvidence {
		t.Fatalf("unexpected updated ticket fields: %+v", t1)
	}

	// Harness updates body; Worklog must be preserved verbatim.
	t1, err = env.svc.UpdateTicketBody(ctx, UpdateTicketBodyRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		Body:             "## Description\n\nCompletely rewritten description.",
		ExpectedRevision: t1.Revision,
	})
	if err != nil {
		t.Fatalf("UpdateTicketBody: %v", err)
	}
	if len(t1.Worklog) != 1 || !strings.Contains(t1.Worklog[0].Body, "Important progress note") {
		t.Fatalf("expected worklog preserved after UpdateTicketBody, got %+v", t1.Worklog)
	}

	// Body containing "## Worklog" heading is rejected.
	_, err = env.svc.UpdateTicketBody(ctx, UpdateTicketBodyRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		TicketID:         t1.ID,
		Body:             "## Description\n\nText\n\n## Worklog\n\nInjected",
		ExpectedRevision: t1.Revision,
	})
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
}

func TestConcurrentTicketUpdatesSerializeAndReturnConflict(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:    harnessCaller(),
		ProjectID: "scrolls",
		Title:     "Concurrent Target Ticket",
		Status:    domain.TicketStatusInProgress,
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}

	const workers = 16
	startCh := make(chan struct{})
	var wg sync.WaitGroup

	type outcome struct {
		ticket *domain.Ticket
		err    error
	}
	results := make([]outcome, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			updated, err := env.svc.AppendTicketWorklog(ctx, AppendTicketWorklogRequest{
				Caller: Caller{
					Role:  domain.RoleAgent,
					Actor: fmt.Sprintf("agent-%d", idx),
					RunID: fmt.Sprintf("run_%d", idx),
				},
				ProjectID:        "scrolls",
				TicketID:         ticket.ID,
				Body:             fmt.Sprintf("Concurrent update from worker %d", idx),
				ExpectedRevision: ticket.Revision,
			})
			results[idx] = outcome{ticket: updated, err: err}
		}(i)
	}

	close(startCh)
	wg.Wait()

	var (
		succeeded   int
		winningRev  string
		conflictErr []*domain.DomainError
	)
	for _, r := range results {
		if r.err == nil {
			succeeded++
			winningRev = r.ticket.Revision
			continue
		}
		de := assertDomainErrorCode(t, r.err, domain.ErrCodeConflict)
		conflictErr = append(conflictErr, de)
	}

	if succeeded != 1 {
		t.Fatalf("expected exactly 1 winning concurrent update, got %d", succeeded)
	}
	if len(conflictErr) != workers-1 {
		t.Fatalf("expected %d CONFLICT errors, got %d", workers-1, len(conflictErr))
	}
	for _, de := range conflictErr {
		if de.Details["current_revision"] != winningRev {
			t.Fatalf("expected CONFLICT current_revision=%q, got %v", winningRev, de.Details["current_revision"])
		}
	}

	// Verify final ticket on disk and in SQLite has exactly 1 worklog entry and winningRev.
	finalTicket, _, err := env.repo.ReadTicket("scrolls", ticket.ID)
	if err != nil {
		t.Fatalf("ReadTicket: %v", err)
	}
	if finalTicket.Revision != winningRev || len(finalTicket.Worklog) != 1 {
		t.Fatalf("unexpected final ticket state: rev=%q worklog=%d", finalTicket.Revision, len(finalTicket.Worklog))
	}
}
