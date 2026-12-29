package app

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

func TestDocBatchValidation(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	p := createDefaultProject(t, env)
	create := func(id string, status domain.DocStatus) StageDocInput {
		doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: p.ID, DocID: id, Status: status, Title: id})
		if err != nil {
			t.Fatal(err)
		}
		return StageDocInput{UID: doc.UID().String(), ExpectedRevision: doc.Revision, Body: ptrStr("next")}
	}
	a := create("docs/a", domain.DocStatusDraft)
	b := create("docs/b", domain.DocStatusActive)
	old := create("docs/old", domain.DocStatusDeprecated)
	scope := DocBatchScope{ProjectID: p.ID, BatchID: "review"}
	req := StageDocBatchRequest{Caller: harnessCaller(), DocBatchScope: scope}
	for _, tc := range []struct {
		name   string
		modify func(*StageDocInput)
		code   domain.ErrorCode
	}{
		{"duplicate", func(d *StageDocInput) { *d = a }, domain.ErrCodeValidationError},
		{"other project", func(d *StageDocInput) { d.UID = "other:doc:docs/b" }, domain.ErrCodeValidationError},
		{"non-document", func(d *StageDocInput) { d.UID = "scrolls:ticket:SCROLLS-001" }, domain.ErrCodeValidationError},
		{"mask", func(d *StageDocInput) { d.UID = "scrolls:doc:docs/*" }, domain.ErrCodeValidationError},
		{"absent", func(d *StageDocInput) { d.UID = "scrolls:doc:docs/missing" }, domain.ErrCodeNotFound},
		{"deprecated", func(d *StageDocInput) { *d = old }, domain.ErrCodeImmutableEntity},
		{"no revision", func(d *StageDocInput) { d.ExpectedRevision = "" }, domain.ErrCodeValidationError},
		{"stale page", func(d *StageDocInput) { d.ExpectedRevision = "stale" }, domain.ErrCodeConflict},
		{"no body", func(d *StageDocInput) { d.Body = nil }, domain.ErrCodeValidationError},
		{"oversize", func(d *StageDocInput) { d.Body = ptrStr(strings.Repeat("x", MaxStageBytes)) }, domain.ErrCodeValidationError},
		{"missing proposal", func(d *StageDocInput) { d.ExpectedProposalRevision = "stale" }, domain.ErrCodeConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := b
			tc.modify(&item)
			req.Docs = []StageDocInput{a, item}
			_, err := env.svc.StageDocBatch(ctx, req)
			de := assertDomainErrorCode(t, err, tc.code)
			if de.Details["entity_uid"] != item.UID || de.Details["index"] != 1 || de.Details["hint"] == nil {
				t.Fatalf("missing document or remedy: %+v", de.Details)
			}
			_, err = env.svc.GetDocBatch(ctx, domain.RoleHarness, scope)
			assertDomainErrorCode(t, err, domain.ErrCodeNotFound)
		})
	}
	req.Docs = []StageDocInput{a}
	req.Caller = agentCaller()
	_, err := env.svc.StageDocBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	_, err = env.svc.GetDocBatch(ctx, domain.RoleAgent, scope)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	cancel := CancelDocBatchRequest{Caller: agentCaller(), DocBatchScope: scope}
	_, err = env.svc.CancelDocBatch(ctx, cancel)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	req.Caller = harnessCaller()
	staged, err := env.svc.StageDocBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, ExpectedRevision: p.Revision, Status: domain.ProjectStatusArchived}); err != nil {
		t.Fatal(err)
	}
	req.Docs = []StageDocInput{b}
	_, err = env.svc.StageDocBatch(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	cancel.Caller, cancel.ExpectedRevision = harnessCaller(), staged.Revision
	_, err = env.svc.CancelDocBatch(ctx, cancel)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if got, err := env.svc.GetDocBatch(ctx, domain.RoleHarness, scope); err != nil || !reflect.DeepEqual(got, staged) {
		t.Fatalf("archived batch changed: %+v %v", got, err)
	}
}

func TestDocBatchConcurrentCorrections(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	p := createDefaultProject(t, env)
	scope := DocBatchScope{ProjectID: p.ID, BatchID: "two"}
	create := func(id string) StageDocInput {
		d, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: p.ID, DocID: id, Title: id})
		if err != nil {
			t.Fatal(err)
		}
		return StageDocInput{UID: d.UID().String(), ExpectedRevision: d.Revision, Body: ptrStr("initial")}
	}
	a, b := create("docs/a"), create("docs/b")
	stage := func(doc StageDocInput) error {
		_, err := env.svc.StageDocBatch(ctx, StageDocBatchRequest{Caller: harnessCaller(), DocBatchScope: scope, Docs: []StageDocInput{doc}})
		return err
	}
	run := func(first, second func() error, wantConflicts int) {
		t.Helper()
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for _, f := range []func() error{first, second} {
			wg.Go(func() { errs <- f() })
		}
		wg.Wait()
		close(errs)
		conflicts := 0
		for err := range errs {
			if err != nil {
				assertDomainErrorCode(t, err, domain.ErrCodeConflict)
				conflicts++
			}
		}
		if conflicts != wantConflicts {
			t.Fatalf("got %d conflicts, want %d", conflicts, wantConflicts)
		}
	}
	run(func() error { return stage(b) }, func() error { return stage(a) }, 0)
	batch, err := env.svc.GetDocBatch(ctx, domain.RoleHarness, scope)
	if err != nil || len(batch.Docs) != 2 || batch.Docs[0].UID != a.UID || batch.Docs[1].UID != b.UID {
		t.Fatalf("lost chunk: %+v %v", batch, err)
	}
	a.ExpectedProposalRevision = batch.Docs[0].ProposalRevision
	left, right := a, a
	left.Body, right.Body = ptrStr("left"), ptrStr("right")
	run(func() error { return stage(left) }, func() error { return stage(right) }, 1)
	saved, err := env.repo.ReadDocBatch(p.ID, scope.BatchID)
	if err != nil || saved.Revision == batch.Revision || (saved.Docs[0].Body != "left" && saved.Docs[0].Body != "right") {
		t.Fatalf("unexpected correction: %+v %v", saved, err)
	}
	a.ExpectedProposalRevision = saved.Docs[0].ProposalRevision
	if err := stage(a); err != nil {
		t.Fatal(err)
	}
	reverted, err := env.svc.GetDocBatch(ctx, domain.RoleHarness, scope)
	if err != nil || reverted.Revision == batch.Revision || reverted.Docs[0].ProposalRevision == batch.Docs[0].ProposalRevision {
		t.Fatalf("old revision revived: %+v %v", reverted, err)
	}
	assertDomainErrorCode(t, stage(left), domain.ErrCodeConflict)
	if _, err := env.svc.CancelDocBatch(ctx, CancelDocBatchRequest{Caller: harnessCaller(), DocBatchScope: scope, ExpectedRevision: reverted.Revision}); err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.readStagedDocBatch(p.ID, scope.BatchID)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if canceled, err := env.repo.ReadDocBatch(p.ID, scope.BatchID); err != nil || canceled.Status != fsrepo.DocBatchCanceled || len(canceled.Docs) != 0 {
		t.Fatalf("canceled batch retained proposals: %+v %v", canceled, err)
	}
}
