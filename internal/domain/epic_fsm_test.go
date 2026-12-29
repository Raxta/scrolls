package domain

import (
	"fmt"
	"slices"
	"testing"
)

func assertEpicBlocked(t *testing.T, err error, reason string, want ...string) {
	t.Helper()
	de, ok := AsDomainError(err)
	if !ok || de.Code != ErrCodePreconditionFailed || de.Details["reason"] != reason {
		t.Fatalf("got %v, want PRECONDITION_FAILED with reason %q", err, reason)
	}
	got, ok := de.Details["blocking_uids"].([]string)
	if !ok || got == nil || !slices.Equal(got, want) {
		t.Fatalf("blocking_uids = %#v, want %v", de.Details["blocking_uids"], want)
	}
}

func TestEpicCreate(t *testing.T) {
	project := &Project{ID: "demo"}
	epic := Epic{Project: "demo", Title: "Android", Status: EpicStatusPlanned}
	if err := ValidateEpicCreate(RoleHarness, project, epic); err != nil {
		t.Fatal(err)
	}
	assertErrorCode(t, ValidateEpicCreate(RoleAgent, project, epic), ErrCodeForbidden, "agent")
	assertErrorCode(t, ValidateEpicCreate(RoleHarness, nil, epic), ErrCodeNotFound, "missing project")
	assertErrorCode(t, ValidateEpicCreate(RoleHarness, &Project{ID: "other"}, epic), ErrCodeNotFound, "wrong project")
	for _, status := range []EpicStatus{EpicStatusActive, EpicStatusDone, EpicStatusCanceled} {
		epic.Status = status
		assertErrorCode(t, ValidateEpicCreate(RoleHarness, project, epic), ErrCodeInvalidTransition, "create %s", status)
	}
	epic.Status = EpicStatusPlanned
	epic.Title = " \t\n"
	assertErrorCode(t, ValidateEpicCreate(RoleHarness, project, epic), ErrCodeValidationError, "blank title")
	epic.Title, epic.Status = "Android", "unknown"
	assertErrorCode(t, ValidateEpicCreate(RoleHarness, project, epic), ErrCodeValidationError, "invalid status")
}

func TestEpicTransitions(t *testing.T) {
	allowed := map[[2]EpicStatus]bool{
		{EpicStatusPlanned, EpicStatusActive}:   true,
		{EpicStatusPlanned, EpicStatusCanceled}: true,
		{EpicStatusActive, EpicStatusDone}:      true,
		{EpicStatusActive, EpicStatusCanceled}:  true,
		{EpicStatusDone, EpicStatusActive}:      true,
		{EpicStatusCanceled, EpicStatusActive}:  true,
	}
	statuses := []EpicStatus{EpicStatusPlanned, EpicStatusActive, EpicStatusDone, EpicStatusCanceled}
	for _, from := range statuses {
		for _, to := range statuses {
			ctx := EpicTransitionContext{
				Role: RoleHarness, Epic: Epic{Project: "demo", Status: from, Body: "Link devices. Pairing works."}, To: to,
				Reason: "scope changed", Goal: "Link devices", CompletionCriteria: "Pairing works",
				TicketStatuses: map[string]TicketStatus{"D-1": TicketStatusDone, "D-2": TicketStatusCanceled},
			}
			err := ValidateEpicTransition(ctx)
			if !allowed[[2]EpicStatus{from, to}] {
				assertErrorCode(t, err, ErrCodeInvalidTransition, "%s -> %s", from, to)
			} else if err != nil {
				t.Errorf("%s -> %s: %v", from, to, err)
			} else if to == EpicStatusCanceled || from.IsClosed() {
				ctx.Reason = " \t"
				assertErrorCode(t, ValidateEpicTransition(ctx), ErrCodeValidationError, "%s -> %s without reason", from, to)
			}
			ctx.Role = RoleAgent
			assertErrorCode(t, ValidateEpicTransition(ctx), ErrCodeForbidden, "agent %s -> %s", from, to)
		}
	}
}

func TestEpicActivationAndReopening(t *testing.T) {
	ctx := EpicTransitionContext{
		Role: RoleHarness, Epic: Epic{Project: "demo", Status: EpicStatusPlanned}, To: EpicStatusActive,
		Goal: "Link devices", CompletionCriteria: "Pairing works",
	}
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_description_required")
	ctx.Epic.Body, ctx.Goal = "Pairing works.", " "
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_description_required")
	ctx.Epic.Body = "Link devices."
	ctx.Goal, ctx.CompletionCriteria = "Link devices", "\n"
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_description_required")
	ctx.Epic.Body = "Link devices. Pairing works."
	ctx.CompletionCriteria = "Pairing works"
	ctx.Epic.DependsOn = []string{"EPIC-2", "EPIC-1"}
	ctx.DependencyStatuses = map[string]EpicStatus{"EPIC-2": EpicStatusCanceled}
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "unmet_dependencies", "demo:epic:EPIC-1", "demo:epic:EPIC-2")

	ctx.To, ctx.Reason = EpicStatusCanceled, "scope changed"
	ctx.TicketStatuses = map[string]TicketStatus{"D-1": TicketStatusInProgress}
	if err := ValidateEpicTransition(ctx); err != nil || ctx.TicketStatuses["D-1"] != TicketStatusInProgress {
		t.Fatalf("cancel with open tickets and unmet dependencies: %v", err)
	}
	ctx.To = EpicStatusActive
	for _, from := range []EpicStatus{EpicStatusDone, EpicStatusCanceled} {
		ctx.Epic.Status = from
		ctx.DependencyStatuses = map[string]EpicStatus{"EPIC-1": EpicStatusActive, "EPIC-2": EpicStatusDone}
		ctx.DependentStatuses = map[string]EpicStatus{"EPIC-3": EpicStatusDone, "EPIC-4": EpicStatusActive}
		assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_reopen_blocked", "demo:epic:EPIC-1", "demo:epic:EPIC-3")
		ctx.DependencyStatuses["EPIC-1"] = EpicStatusDone
		assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_reopen_blocked", "demo:epic:EPIC-3")
		ctx.DependentStatuses["EPIC-3"] = EpicStatusActive
		if err := ValidateEpicTransition(ctx); err != nil {
			t.Errorf("reopen %s: %v", from, err)
		}
	}
}

func TestEpicCompletion(t *testing.T) {
	ctx := EpicTransitionContext{
		Role: RoleHarness, Epic: Epic{Project: "demo", Status: EpicStatusActive}, To: EpicStatusDone,
		TicketStatuses: map[string]TicketStatus{},
	}
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "done_ticket_required")
	ctx.TicketStatuses["D-01"] = TicketStatusCanceled
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "done_ticket_required")
	for i := 1; i <= 15; i++ {
		ctx.TicketStatuses[fmt.Sprintf("D-%02d", i)] = TicketStatusDone
	}
	ctx.TicketStatuses["D-16"] = TicketStatusReview
	ctx.TicketStatuses["D-17"] = TicketStatusInProgress
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_completion_blocked", "demo:ticket:D-16", "demo:ticket:D-17")
	ctx.Epic.DependsOn = []string{"EPIC-1"}
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_completion_blocked", "demo:epic:EPIC-1", "demo:ticket:D-16", "demo:ticket:D-17")
	ctx.TicketStatuses["D-16"] = TicketStatusDone
	ctx.TicketStatuses["D-17"] = TicketStatusCanceled
	assertEpicBlocked(t, ValidateEpicTransition(ctx), "epic_completion_blocked", "demo:epic:EPIC-1")
	ctx.DependencyStatuses = map[string]EpicStatus{"EPIC-1": EpicStatusDone}
	if err := ValidateEpicTransition(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEpicDependencyUpdate(t *testing.T) {
	graph := map[string][]string{"EPIC-2": {"EPIC-3"}, "EPIC-3": {"EPIC-1"}}
	epic := Epic{ID: "EPIC-1", Project: "demo", Status: EpicStatusPlanned}
	for _, deps := range [][]string{{"EPIC-1"}, {"EPIC-2"}, {"EPIC-4", "EPIC-4"}, {"other:epic:EPIC-4"}, {"D-1"}} {
		epic.DependsOn = deps
		assertErrorCode(t, ValidateEpicDependencyUpdate(epic, graph, nil), ErrCodeValidationError, "deps %v", deps)
	}
	epic.DependsOn = []string{"EPIC-4"}
	assertErrorCode(t, ValidateEpicDependencyUpdate(epic, graph, nil), ErrCodeNotFound, "missing dependency")
	statuses := map[string]EpicStatus{"EPIC-4": EpicStatusActive}
	if err := ValidateEpicDependencyUpdate(epic, graph, statuses); err != nil {
		t.Fatal(err)
	}
	for _, status := range []EpicStatus{EpicStatusActive, EpicStatusDone} {
		epic.Status = status
		assertEpicBlocked(t, ValidateEpicDependencyUpdate(epic, graph, statuses), "unmet_dependencies", "demo:epic:EPIC-4")
	}
	if _, changed := graph[epic.ID]; changed {
		t.Fatal("dependency validation changed the graph")
	}
}

func TestTicketEpicMembership(t *testing.T) {
	first, second := "EPIC-1", "EPIC-2"
	statuses := map[string]EpicStatus{first: EpicStatusPlanned, second: EpicStatusActive}
	ticket := Ticket{Project: "demo", Status: TicketStatusBacklog}
	if err := ValidateTicketCreate(RoleAgent, ticket, nil); err != nil {
		t.Fatal(err)
	}
	ticket.EpicID = &first
	err := ValidateTicketCreate(RoleAgent, ticket, nil)
	if de, ok := AsDomainError(err); !ok || de.Code != ErrCodeForbidden || de.Details["reason"] != "role_not_allowed" {
		t.Fatalf("agent draft with epic_id: %#v", err)
	}
	assertErrorCode(t, ValidateTicketEpicChange(RoleAgent, "demo", nil, nil, nil), ErrCodeForbidden, "explicit null")
	assertErrorCode(t, ValidateTicketEpicChange(RoleAgent, "demo", &first, &first, statuses), ErrCodeForbidden, "agent no-op")
	assertErrorCode(t, ValidateTicketCreate(RoleHarness, ticket, nil), ErrCodeNotFound, "missing target")
	if err := ValidateTicketCreate(RoleHarness, ticket, statuses); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTicketEpicChange(RoleHarness, "demo", &first, &second, statuses); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTicketEpicChange(RoleHarness, "demo", &first, nil, statuses); err != nil {
		t.Fatal(err)
	}
	for _, closed := range []EpicStatus{EpicStatusDone, EpicStatusCanceled} {
		statuses[first] = closed
		assertEpicBlocked(t, ValidateTicketCreate(RoleHarness, ticket, statuses), "epic_closed", "demo:epic:EPIC-1")
		assertEpicBlocked(t, ValidateTicketEpicChange(RoleHarness, "demo", &first, nil, statuses), "epic_closed", "demo:epic:EPIC-1")
		assertEpicBlocked(t, ValidateTicketEpicChange(RoleHarness, "demo", &first, &second, statuses), "epic_closed", "demo:epic:EPIC-1")
		assertEpicBlocked(t, ValidateTicketEpicChange(RoleHarness, "demo", &second, &first, statuses), "epic_closed", "demo:epic:EPIC-1")
		if err := ValidateTicketEpicChange(RoleHarness, "demo", &first, &first, statuses); err != nil {
			t.Fatalf("unchanged epic: %v", err)
		}
	}
	statuses[second] = EpicStatusDone
	assertEpicBlocked(t, ValidateTicketEpicChange(RoleHarness, "demo", &second, &first, statuses),
		"epic_closed", "demo:epic:EPIC-1", "demo:epic:EPIC-2")
}

func TestClosedEpicTicketTransitions(t *testing.T) {
	epic := &Epic{ID: "EPIC-1", Project: "demo"}
	ctx := TicketTransitionContext{Role: RoleHarness, Epic: epic, From: TicketStatusDone, To: TicketStatusInProgress}
	for _, closed := range []EpicStatus{EpicStatusDone, EpicStatusCanceled} {
		epic.Status = closed
		assertEpicBlocked(t, ValidateTicketTransition(ctx), "epic_closed", "demo:epic:EPIC-1")
	}
	epic.Status = EpicStatusActive
	if err := ValidateTicketTransition(ctx); err != nil {
		t.Fatalf("ticket after reopening epic: %v", err)
	}
	epic.Status = EpicStatusDone
	ctx.From = TicketStatusCanceled
	assertEpicBlocked(t, ValidateTicketTransition(ctx), "epic_closed", "demo:epic:EPIC-1")
	epic.Status = EpicStatusCanceled
	ctx.Role, ctx.From, ctx.To = RoleAgent, TicketStatusInProgress, TicketStatusReview
	assertErrorCode(t, ValidateTicketTransition(ctx), ErrCodePreconditionFailed, "worklog still required")
	ctx.WorklogCount = 1
	if err := ValidateTicketTransition(ctx); err != nil {
		t.Fatalf("agent submits ticket for review: %v", err)
	}
	ctx.Role, ctx.From, ctx.To = RoleHarness, TicketStatusReview, TicketStatusDone
	if err := ValidateTicketTransition(ctx); err != nil {
		t.Fatalf("finish open ticket of canceled epic: %v", err)
	}
}
