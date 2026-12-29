package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

const epicBody = "## Цель\n\nСвязать устройства.\n\n## Границы\n\nAndroid\n\n## Критерии завершения\n\nПривязка подтверждена."

func createTestEpic(t *testing.T, env *testEnv, deps ...string) *domain.Epic {
	t.Helper()
	e, err := env.svc.CreateEpic(t.Context(), CreateEpicRequest{Caller: harnessCaller(), ProjectID: "scrolls", Title: "Android", Body: epicBody, DependsOn: deps})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func epicTicket(t *testing.T, env *testEnv, epic *domain.Epic, status domain.TicketStatus) *domain.Ticket {
	t.Helper()
	ticket, err := env.svc.CreateTicket(t.Context(), CreateTicketRequest{Caller: harnessCaller(), ProjectID: epic.Project, Title: "Pair devices", EpicID: &epic.ID, Status: status})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func epicContext(t *testing.T, env *testEnv, e *domain.Epic) *sqlite.EpicContext {
	t.Helper()
	result, err := env.svc.GetEpicContext(t.Context(), GetEpicContextRequest{ProjectID: e.Project, EpicID: e.ID})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func setEpicStatus(t *testing.T, env *testEnv, e *domain.Epic, status domain.EpicStatus) *domain.Epic {
	t.Helper()
	result, err := env.svc.UpdateEpicStatus(t.Context(), UpdateEpicStatusRequest{
		Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, ExpectedRevision: e.Revision, Status: status, Reason: "scope changed",
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Epic
}

func TestEpicProgressAndExplicitCompletion(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	e := setEpicStatus(t, env, createTestEpic(t, env), domain.EpicStatusActive)
	for range 15 {
		epicTicket(t, env, e, domain.TicketStatusDone)
	}
	review := epicTicket(t, env, e, domain.TicketStatusReview)
	working := epicTicket(t, env, e, domain.TicketStatusInProgress)
	got := epicContext(t, env, e)
	summary := got.Epic
	if summary.Total != 17 || summary.Open != 2 || summary.Done != 15 || summary.Progress == nil || *summary.Progress != 15.0/17 ||
		len(summary.ByStatus) != len(domain.AllTicketStatuses()) || summary.ByStatus["review"] != 1 || summary.ByStatus["in_progress"] != 1 ||
		got.BlockingTickets.Total != 2 || got.Goal != "Связать устройства." || got.CompletionCriteria != "Привязка подтверждена." {
		t.Fatalf("context = %+v", got)
	}
	closeReq := UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, ExpectedRevision: e.Revision, Status: domain.EpicStatusDone}
	_, err := env.svc.UpdateEpicStatus(ctx, closeReq)
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if !slices.Equal(de.Details["blocking_uids"].([]string), []string{review.UID().String(), working.UID().String()}) {
		t.Fatal(de.Details)
	}
	var last *domain.Ticket
	for _, ticket := range []*domain.Ticket{review, working} {
		last, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{
			Caller: harnessCaller(), ProjectID: e.Project, TicketID: ticket.ID, ExpectedRevision: ticket.Revision, Status: domain.TicketStatusDone,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	project, err := env.svc.GetProjectContext(ctx, e.Project)
	if err != nil || len(project.ActiveEpics) != 1 || project.ActiveEpics[0].Done != 17 || project.ActiveEpics[0].Revision != e.Revision {
		t.Fatalf("project = %+v, %v", project, err)
	}
	card, err := env.svc.GetEntity(ctx, last.UID().String())
	if err != nil || card.Epic == nil || card.Epic.UID != e.UID().String() || card.Epic.URI != "scrolls://projects/scrolls/epics/EPIC-001" || *card.Epic.Progress != 1 {
		t.Fatalf("ticket = %+v, %v", card, err)
	}
	e = setEpicStatus(t, env, e, domain.EpicStatusDone)
	reopen := UpdateTicketStatusRequest{Caller: harnessCaller(), ProjectID: e.Project, TicketID: last.ID, ExpectedRevision: last.Revision, Status: domain.TicketStatusInProgress}
	_, err = env.svc.UpdateTicketStatus(ctx, reopen)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	_, err = env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{Caller: harnessCaller(), ProjectID: e.Project, TicketID: last.ID, ExpectedRevision: last.Revision, EpicIDSet: true})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	_, err = env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: e.Project, Title: "Late", EpicID: &e.ID, DryRun: true})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	setEpicStatus(t, env, e, domain.EpicStatusActive)
	if _, err = env.svc.UpdateTicketStatus(ctx, reopen); err != nil {
		t.Fatal(err)
	}
}

func TestEpicEmptyAndCanceledProgress(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	e := setEpicStatus(t, env, createTestEpic(t, env), domain.EpicStatusActive)
	for n := 0; n <= 1; n++ {
		got := epicContext(t, env, e).Epic
		if got.Total != n || got.Canceled != n || got.Open != 0 || got.Progress != nil {
			t.Fatal(got)
		}
		_, err := env.svc.UpdateEpicStatus(t.Context(), UpdateEpicStatusRequest{
			Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, ExpectedRevision: e.Revision, Status: domain.EpicStatusDone,
		})
		de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
		if de.Details["reason"] != "done_ticket_required" {
			t.Fatal(de)
		}
		if n == 0 {
			epicTicket(t, env, e, domain.TicketStatusCanceled)
		}
	}
	for range 2 {
		epicTicket(t, env, e, domain.TicketStatusDone)
	}
	got := epicContext(t, env, e).Epic
	if got.Total != 3 || got.Canceled != 1 || got.Done != 2 || got.Progress == nil || *got.Progress != 1 {
		t.Fatal(got)
	}
	setEpicStatus(t, env, e, domain.EpicStatusDone)
}

func TestEpicConcurrentCloseAndAssignment(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	e := setEpicStatus(t, env, createTestEpic(t, env), domain.EpicStatusActive)
	epicTicket(t, env, e, domain.TicketStatusDone)
	task, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: e.Project, Title: "Late task"})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, err := env.svc.UpdateEpicStatus(ctx, UpdateEpicStatusRequest{
			Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID,
			ExpectedRevision: e.Revision, Status: domain.EpicStatusDone,
		})
		results <- err
	}()
	go func() {
		<-start
		_, err := env.svc.UpdateTicketFields(ctx, UpdateTicketFieldsRequest{
			Caller: harnessCaller(), ProjectID: e.Project, TicketID: task.ID,
			ExpectedRevision: task.Revision, EpicID: &e.ID,
		})
		results <- err
	}()
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil {
		t.Fatalf("neither mutation succeeded: %v, %v", first, second)
	}
	assertDomainErrorCode(t, second, domain.ErrCodePreconditionFailed)
	got := epicContext(t, env, e).Epic
	if !(got.Status == "done" && got.Open == 0 || got.Status == "active" && got.Open == 1) {
		t.Fatal(got)
	}
}

func TestEpicClosureWaitsForIndexRecovery(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	e := setEpicStatus(t, env, createTestEpic(t, env), domain.EpicStatusActive)
	epicTicket(t, env, e, domain.TicketStatusDone)
	if _, err := env.db.SQL().ExecContext(ctx, `CREATE TRIGGER fail_ticket BEFORE INSERT ON entities
		WHEN NEW.type='ticket' BEGIN SELECT RAISE(ABORT, 'test index failure'); END`); err != nil {
		t.Fatal(err)
	}
	task, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: e.Project, Title: "Late task", EpicID: &e.ID})
	assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	closeReq := UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, ExpectedRevision: e.Revision, Status: domain.EpicStatusDone}
	_, err = env.svc.UpdateEpicStatus(ctx, closeReq)
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "index_pending" {
		t.Fatal(de)
	}
	if _, err := env.db.SQL().ExecContext(ctx, "DROP TRIGGER fail_ticket"); err != nil {
		t.Fatal(err)
	}
	if err := env.indexer.ProcessDirty(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.UpdateEpicStatus(ctx, closeReq)
	de = assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if !slices.Equal(de.Details["blocking_uids"].([]string), []string{task.UID().String()}) {
		t.Fatal(de.Details)
	}
}

func TestEpicDependenciesAndCancel(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	first := createTestEpic(t, env)
	second := createTestEpic(t, env, first.ID)
	third := createTestEpic(t, env, second.ID)
	for _, deps := range [][]string{{first.ID}, {third.ID}, {second.ID, second.UID().String()}, {"other:epic:EPIC-001"}} {
		_, err := env.svc.UpdateEpic(ctx, UpdateEpicRequest{Caller: harnessCaller(), ProjectID: first.Project, EpicID: first.ID,
			ExpectedRevision: first.Revision, DependsOn: &deps})
		assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	}
	_, err := env.svc.UpdateEpicStatus(ctx, UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: second.Project, EpicID: second.ID, ExpectedRevision: second.Revision, Status: domain.EpicStatusActive})
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if !slices.Equal(de.Details["blocking_uids"].([]string), []string{first.UID().String()}) {
		t.Fatal(de.Details)
	}
	ticket := epicTicket(t, env, second, domain.TicketStatusReady)
	started, err := env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{Caller: agentCaller(), ProjectID: second.Project, TicketID: ticket.ID, ExpectedRevision: ticket.Revision, Status: domain.TicketStatusInProgress})
	if err != nil || len(started.DependsOn) != 0 {
		t.Fatalf("agent start = %+v, %v", started, err)
	}
	cancel := UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: second.Project, EpicID: second.ID, ExpectedRevision: second.Revision, Status: domain.EpicStatusCanceled}
	_, err = env.svc.UpdateEpicStatus(ctx, cancel)
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	cancel.Reason = "deferred"
	canceled, err := env.svc.UpdateEpicStatus(ctx, cancel)
	if err != nil || !slices.Equal(canceled.OpenTicketUIDs, []string{ticket.UID().String()}) || !slices.Equal(canceled.DependentEpicUIDs, []string{third.UID().String()}) {
		t.Fatalf("cancel = %+v, %v", canceled, err)
	}
	if _, err = env.svc.UpdateTicketStatus(ctx, UpdateTicketStatusRequest{Caller: harnessCaller(), ProjectID: second.Project, TicketID: ticket.ID, ExpectedRevision: started.Revision, Status: domain.TicketStatusDone}); err != nil {
		t.Fatal(err)
	}
	first = setEpicStatus(t, env, first, domain.EpicStatusActive)
	epicTicket(t, env, first, domain.TicketStatusDone)
	first = setEpicStatus(t, env, first, domain.EpicStatusDone)
	second = setEpicStatus(t, env, canceled.Epic, domain.EpicStatusActive)
	second = setEpicStatus(t, env, second, domain.EpicStatusDone)
	_, err = env.svc.UpdateEpicStatus(ctx, UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: first.Project, EpicID: first.ID, ExpectedRevision: first.Revision, Status: domain.EpicStatusActive, Reason: "more work"})
	de = assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if !slices.Equal(de.Details["blocking_uids"].([]string), []string{second.UID().String()}) {
		t.Fatal(de.Details)
	}
}

func TestEpicDryRunRightsAndAudit(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	events, unsub := env.events.Subscribe()
	defer unsub()
	source, key := "legacy", "android"
	create := CreateEpicRequest{Caller: agentCaller(), ProjectID: "scrolls", Title: "Android", ExternalSource: &source, ExternalID: &key, DryRun: true}
	_, err := env.svc.CreateEpic(ctx, create)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	_, err = env.svc.UpdateEpic(ctx, UpdateEpicRequest{Caller: agentCaller()})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	_, err = env.svc.UpdateEpicStatus(ctx, UpdateEpicStatusRequest{Caller: agentCaller()})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	_, err = env.svc.AssignTicketsEpic(ctx, AssignTicketsEpicRequest{Caller: agentCaller()})
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	for _, raw := range []string{`{"epic_id":"EPIC-001"}`, `{"epic_id":null}`} {
		var draft CreateTicketRequest
		if err := json.Unmarshal([]byte(raw), &draft); err != nil {
			t.Fatal(err)
		}
		draft.Caller, draft.ProjectID, draft.Title = agentCaller(), "scrolls", "Draft"
		_, err = env.svc.CreateTicket(ctx, draft)
		assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	}
	create.Caller = harnessCaller()
	preview, err := env.svc.CreateEpic(ctx, create)
	if err != nil || preview.Revision == "" || env.repo.CurrentEpicSeq("scrolls") != 0 || env.repo.CurrentTicketSeq("scrolls") != 0 {
		t.Fatalf("dry run: %+v, %v", preview, err)
	}
	_, err = env.svc.GetEntity(ctx, preview.UID().String())
	assertDomainErrorCode(t, err, domain.ErrCodeNotFound)
	create.DryRun = false
	e, err := env.svc.CreateEpic(ctx, create)
	if err != nil || e.ID != preview.ID || e.Status != "planned" {
		t.Fatalf("create: %+v, %v", e, err)
	}
	again, err := env.svc.CreateEpic(ctx, create)
	if err != nil || again.Revision != e.Revision || env.repo.CurrentEpicSeq("scrolls") != 1 {
		t.Fatalf("duplicate: %+v, %v", again, err)
	}
	activate := UpdateEpicStatusRequest{Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, Status: domain.EpicStatusActive, ExpectedRevision: e.Revision, DryRun: true}
	_, err = env.svc.UpdateEpicStatus(ctx, activate)
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "epic_description_required" {
		t.Fatal(de)
	}
	body := "Цель — связать телефон с ПК. Готово, когда подтверждена привязка."
	req := UpdateEpicRequest{Caller: harnessCaller(), ProjectID: e.Project, EpicID: e.ID, Body: &body, ExpectedRevision: e.Revision, DryRun: true}
	if _, err = env.svc.UpdateEpic(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.DryRun = false
	updated, err := env.svc.UpdateEpic(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.UpdateEpic(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	_, err = env.svc.UpdateEpicStatus(ctx, activate)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	activate.ExpectedRevision = updated.Revision
	if _, err = env.svc.UpdateEpicStatus(ctx, activate); err != nil {
		t.Fatal(err)
	}
	if got := epicContext(t, env, e); got.Epic.Status != "planned" || got.Goal != "связать телефон с ПК." || got.CompletionCriteria != "подтверждена привязка." {
		t.Fatal(got)
	}
	active := setEpicStatus(t, env, updated, domain.EpicStatusActive)
	logs, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: e.UID().String(), Ascending: true})
	if err != nil || len(logs) != 3 || logs[0].NewRev != e.Revision || logs[1].PrevRev != e.Revision || logs[2].NewRev != active.Revision {
		t.Fatalf("logs = %+v, %v", logs, err)
	}
	for i, want := range []audit.EventType{audit.EventEntityCreated, audit.EventEntityUpdated, audit.EventEntityUpdated} {
		select {
		case event := <-events:
			if event.Type != want || event.EntityUID != e.UID().String() || event.Payload["revision"] != logs[i].NewRev {
				t.Fatal(event)
			}
		default:
			t.Fatal("missing event")
		}
	}
	if len(events) != 0 {
		t.Fatal("unexpected events")
	}
}

func TestEpicAssignments(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	a, b := createTestEpic(t, env), createTestEpic(t, env)
	one := epicTicket(t, env, a, domain.TicketStatusBlocked)
	two := epicTicket(t, env, a, domain.TicketStatusDone)
	path, err := fsrepo.EntityRelPath(one.UID())
	if err != nil {
		t.Fatal(err)
	}
	before, err := env.repo.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before = append(before, []byte("\nLegacy worklog, keep verbatim.\n")...)
	if err := env.repo.WriteFileAtomic(path, before); err != nil {
		t.Fatal(err)
	}
	if err := env.indexer.ReindexFile(ctx, path); err != nil {
		t.Fatal(err)
	}
	one.Revision = markdown.ComputeRevision(before)
	target := b.UID().String()
	req := AssignTicketsEpicRequest{Caller: harnessCaller(), ProjectID: a.Project, Assignments: []TicketEpicAssignment{
		{TicketUID: one.UID().String(), ExpectedRevision: one.Revision, EpicID: &target},
		{TicketUID: two.UID().String(), ExpectedRevision: "stale", EpicID: nil},
	}}
	_, err = env.svc.AssignTicketsEpic(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.Assignments[1].ExpectedRevision = two.Revision
	req.DryRun = true
	result, err := env.svc.AssignTicketsEpic(ctx, req)
	if err != nil || len(result) != 2 || *result[0].EpicID != b.ID || result[1].EpicID != nil {
		t.Fatalf("preview = %+v, %v", result, err)
	}
	req.DryRun = false
	saved := req.Assignments[1]
	for _, uid := range []string{one.UID().String(), a.UID().String(), "other:ticket:SCROLLS-001", "invalid"} {
		req.Assignments[1].TicketUID = uid
		_, err = env.svc.AssignTicketsEpic(ctx, req)
		assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	}
	req.Assignments[1] = saved
	after, err := env.repo.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || epicContext(t, env, a).Epic.Total != 2 || epicContext(t, env, b).Epic.Total != 0 {
		t.Fatalf("batch made a partial write: %v", err)
	}
	result, err = env.svc.AssignTicketsEpic(ctx, req)
	if err != nil || len(result) != 2 || result[0].Revision == one.Revision || result[1].Revision == two.Revision {
		t.Fatalf("move = %+v, %v", result, err)
	}
	if got := epicContext(t, env, b).Epic; got.Blocked != 1 || got.Open != 1 || got.Total != 1 || *got.Progress != 0 || epicContext(t, env, a).Epic.Total != 0 {
		t.Fatal(got)
	}
	project, err := env.svc.GetProjectContext(ctx, a.Project)
	if err != nil || project.UnassignedEpicTicketCount != 1 {
		t.Fatalf("project = %+v, %v", project, err)
	}

	var patch UpdateTicketFieldsRequest
	if err := json.Unmarshal([]byte(`{"title":"Renamed"}`), &patch); err != nil {
		t.Fatal(err)
	}
	patch.Caller, patch.ProjectID, patch.TicketID, patch.ExpectedRevision = harnessCaller(), a.Project, one.ID, result[0].Revision
	updated, err := env.svc.UpdateTicketFields(ctx, patch)
	if err != nil || updated.EpicID == nil || *updated.EpicID != b.ID {
		t.Fatalf("omitted epic = %+v, %v", updated, err)
	}
	patch = UpdateTicketFieldsRequest{}
	if err := json.Unmarshal([]byte(`{"epic_id":null}`), &patch); err != nil {
		t.Fatal(err)
	}
	patch.Caller, patch.ProjectID, patch.TicketID, patch.ExpectedRevision = agentCaller(), a.Project, one.ID, updated.Revision
	_, err = env.svc.UpdateTicketFields(ctx, patch)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	patch.Caller = harnessCaller()
	updated, err = env.svc.UpdateTicketFields(ctx, patch)
	if err != nil || updated.EpicID != nil || updated.Status != one.Status || epicContext(t, env, b).Epic.Total != 0 {
		t.Fatalf("clear = %+v, %v", updated, err)
	}
	after, err = env.repo.ReadFile(path)
	if err != nil || !bytes.HasSuffix(after, []byte("## Worklog\n\nLegacy worklog, keep verbatim.\n")) {
		t.Fatalf("worklog changed: %s, %v", after, err)
	}
	patch.ExpectedRevision, patch.EpicID = updated.Revision, &a.ID
	updated, err = env.svc.UpdateTicketFields(ctx, patch)
	if err != nil || *updated.EpicID != a.ID {
		t.Fatalf("set = %+v, %v", updated, err)
	}
	a = setEpicStatus(t, env, a, domain.EpicStatusCanceled)
	req.Assignments[0] = TicketEpicAssignment{TicketUID: two.UID().String(), ExpectedRevision: result[1].Revision, EpicID: &b.ID}
	req.Assignments[1] = TicketEpicAssignment{TicketUID: one.UID().String(), ExpectedRevision: updated.Revision, EpicID: &b.ID}
	_, err = env.svc.AssignTicketsEpic(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	req.Assignments = req.Assignments[:1]
	req.Assignments[0].EpicID = &a.ID
	_, err = env.svc.AssignTicketsEpic(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if epicContext(t, env, b).Epic.Total != 0 || epicContext(t, env, a).Epic.Total != 1 {
		t.Fatal("closed epic membership changed")
	}
}

func TestEpicContextPagesSourcesAndArtifacts(t *testing.T) {
	env := newTestEnv(t)
	createDefaultProject(t, env)
	ctx := t.Context()
	h := harnessCaller()
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: h, ProjectID: "scrolls", DocID: "docs/pair", Title: "Pair", Status: domain.DocStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	adr, err := env.svc.CreateADR(ctx, CreateADRRequest{Caller: h, ProjectID: "scrolls", Title: "Pairing", Status: domain.ADRStatusAccepted})
	if err != nil {
		t.Fatal(err)
	}
	dep := createTestEpic(t, env)
	e, err := env.svc.CreateEpic(ctx, CreateEpicRequest{Caller: h, ProjectID: "scrolls", Title: "Android", DependsOn: []string{dep.ID},
		RelatedADRs: []string{adr.UID().String()}, RelatedDocs: []string{doc.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: h, ProjectID: "scrolls", Title: "Pair", EpicID: &e.ID, RelatedADRs: []string{adr.ID},
		Body: "[Guide](scrolls://projects/scrolls/docs/pair)", Worklog: []WorklogEntryInput{{Body: "Only in the Worklog"}}})
	if err != nil {
		t.Fatal(err)
	}
	other := epicTicket(t, env, e, domain.TicketStatusReview)
	if _, err = env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: agentCaller(), ProjectID: "scrolls", Title: "Draft", Body: e.ID}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(env.workspaceDir, "proof.txt"), []byte("binary omitted"), 0644); err != nil {
		t.Fatal(err)
	}
	owners := []string{ticket.UID().String(), doc.UID().String(), adr.UID().String()}
	for _, owner := range owners {
		_, err = env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{Caller: h, EntityUID: owner, Mode: artifacts.ModeCopy, Items: []artifacts.CollectItem{{Path: "proof.txt"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	req := GetEpicContextRequest{ProjectID: e.Project, EpicID: e.ID, Limit: 1}
	page, err := env.svc.GetEpicContext(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if page.Tickets.Total != 2 || len(page.Tickets.Items) != 1 || page.Tickets.NextCursor == "" || page.BlockingTickets.Total != 2 || page.Dependencies.Total != 1 || page.Dependencies.Items[0].UID != dep.UID().String() ||
		page.Docs.Total != 1 || page.Docs.Items[0].Status != "active" || page.ADRs.Total != 1 || page.ADRs.Items[0].Status != "accepted" {
		t.Fatalf("page = %+v", page)
	}
	sources := []string{e.UID().String(), ticket.UID().String()}
	if !slices.Equal(page.Docs.Items[0].SourceUIDs, sources) || !slices.Equal(page.ADRs.Items[0].SourceUIDs, sources) {
		t.Fatalf("source paths = %+v, %+v", page.Docs, page.ADRs)
	}
	req.Cursors.Tickets = page.Tickets.NextCursor
	seen := map[string]bool{}
	hash := ""
	for i := 0; i < 3; i++ {
		if page.Artifacts.Total != 3 || len(page.Artifacts.Items) != 1 {
			t.Fatalf("artifacts = %+v", page.Artifacts)
		}
		a := page.Artifacts.Items[0]
		if !strings.HasPrefix(a.UID, "scrolls:artifact:") || seen[a.UID] || !slices.Contains(owners, a.OwnerUID) || a.SHA256 == "" || (hash != "" && a.SHA256 != hash) {
			t.Fatal(a)
		}
		want := sources
		if a.OwnerUID == ticket.UID().String() {
			want = sources[1:]
		}
		if !slices.Equal(a.SourceUIDs, want) {
			t.Fatal(a)
		}
		seen[a.UID], hash = true, a.SHA256
		raw, err := json.Marshal(page)
		if err != nil || bytes.Contains(raw, []byte("Only in the Worklog")) || bytes.Contains(raw, []byte("binary omitted")) {
			t.Fatalf("context: %s, %v", raw, err)
		}
		if i == 2 {
			break
		}
		req.Cursors.Artifacts = page.Artifacts.NextCursor
		page, err = env.svc.GetEpicContext(ctx, req)
		if err != nil || page.Tickets.Total != 2 || page.Tickets.Items[0].UID != other.UID().String() || page.Tickets.NextCursor != "" {
			t.Fatalf("continued = %+v, %v", page, err)
		}
	}
	if page.Artifacts.NextCursor != "" {
		t.Fatal("cursor after last artifact")
	}
	req.Cursors.Tickets = other.UID().String()
	req.Cursors.Docs = doc.UID().String()
	end, err := env.svc.GetEpicContext(ctx, req)
	if err != nil || end.Tickets.Total != 2 || len(end.Tickets.Items) != 0 || end.Docs.Total != 1 || len(end.Docs.Items) != 0 {
		t.Fatalf("totals after last UID = %+v, %v", end, err)
	}
	if _, err = env.svc.FullReindex(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got := epicContext(t, env, e); got.Artifacts.Total != 3 || got.Epic.Total != 2 {
		t.Fatal(got)
	}
}
