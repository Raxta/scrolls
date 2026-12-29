package app

import (
	"path"
	"reflect"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

func publishRestore(plan *DocBatchPlan) PublishDocBatchRequest {
	return PublishDocBatchRequest{Caller: harnessCaller(), OperationID: plan.BatchID, PlanID: plan.PlanID,
		PreviewDocBatchRequest: PreviewDocBatchRequest{DocBatchScope: plan.DocBatchScope}}
}

func TestStageDocRestoreSingleVersion(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	_, docs := publicationFixture(t, env, false)
	a := docs[0]
	uid := a.UID().String()
	file := attachRetireFile(t, env, &RetireDoc{DocUID: uid})
	b, err := env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{Caller: harnessCaller(), ProjectID: a.Project, DocID: a.ID,
		ExpectedRevision: a.Revision, Body: "## Old\nEdited"})
	if err != nil {
		t.Fatal(err)
	}
	versions, err := env.repo.ListDocVersions(a.UID())
	if err != nil || len(versions) != 2 {
		t.Fatal(versions, err)
	}
	req := StageDocRestoreRequest{Caller: agentCaller(), DocBatchScope: DocBatchScope{ProjectID: a.Project, BatchID: "initial"},
		UID: uid, VersionID: versions[0].VersionID, ExpectedRevision: b.Revision}
	_, err = env.svc.StageDocRestore(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	req.Caller = harnessCaller()
	old, err := env.svc.StageDocRestore(ctx, req)
	if err != nil || !old.Ready {
		t.Fatal(old, err)
	}
	current, err := env.svc.SetDocStatus(ctx, SetDocStatusRequest{Caller: req.Caller, ProjectID: a.Project, DocID: a.ID,
		ExpectedRevision: b.Revision, Status: domain.DocStatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.PublishDocBatch(ctx, publishRestore(old))
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.ExpectedRevision = current.Revision
	_, err = env.svc.StageDocRestore(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.BatchID = "fresh"
	plan, err := env.svc.StageDocRestore(ctx, req)
	if err != nil || !plan.Ready || plan.PlanID == old.PlanID || plan.Docs[0].SourceVersionID != req.VersionID {
		t.Fatalf("new plan: %+v %v", plan, err)
	}
	out, err := env.svc.PublishDocBatch(ctx, publishRestore(plan))
	if err != nil || len(out.Docs) != 1 || out.Docs[0].SourceVersionID != req.VersionID || out.Docs[0].SourceOperationID != "" {
		t.Fatalf("restore: %+v %v", out, err)
	}
	live, _, err := env.repo.ReadDoc(a.Project, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := *current
	want.Revision, want.UpdatedAt, want.Body = out.Docs[0].Revision, live.UpdatedAt, a.Body
	if !reflect.DeepEqual(live, &want) {
		t.Fatalf("current metadata lost: %+v", live)
	}
	detail, err := env.svc.GetEntityAt(ctx, req.ProjectID, uid, "./a.md")
	if err != nil || detail.UID != uid || len(detail.Artifacts) != 1 || detail.Artifacts[0].UID() != file.UID() {
		t.Fatalf("address or owner lost: %+v %v", detail, err)
	}
	req.BatchID, req.ExpectedRevision = "unchanged", live.Revision
	same, err := env.svc.StageDocRestore(ctx, req)
	if err != nil || !same.Ready || same.Docs[0].State != "unchanged" {
		t.Fatal(same, err)
	}
	noOp, err := env.svc.PublishDocBatch(ctx, publishRestore(same))
	if err != nil || len(noOp.Docs) != 0 {
		t.Fatal(noOp, err)
	}
	_, err = env.svc.StageDocRestore(ctx, StageDocRestoreRequest{Caller: req.Caller,
		DocBatchScope: DocBatchScope{ProjectID: a.Project, BatchID: "empty"}, SourceOperationID: noOp.OperationID})
	if de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed); de.Details["reason"] != "no_changes" {
		t.Fatal(de)
	}
	assertDocHistory(t, env, a, b, current, live)
}

func TestStageDocRestoreLateEdit(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	pub, docs := publicationFixture(t, env, false)
	now := env.svc.now()
	env.svc.nowFunc = func() time.Time { return now }
	out, err := env.svc.PublishDocBatch(ctx, pub)
	if err != nil {
		t.Fatal(err)
	}
	req := StageDocRestoreRequest{Caller: pub.Caller, SourceOperationID: pub.OperationID,
		DocBatchScope: DocBatchScope{ProjectID: pub.ProjectID, BatchID: "undo"}}
	plan, err := env.svc.StageDocRestore(ctx, req)
	if err != nil || !plan.Ready || len(plan.Docs) != 2 {
		t.Fatal(plan, err)
	}
	b := out.Docs[1]
	edited, err := env.svc.AppendDoc(ctx, AppendDocRequest{Caller: pub.Caller, ProjectID: pub.ProjectID,
		DocID: docs[1].ID, Content: "later", ExpectedRevision: b.Revision})
	if err != nil {
		t.Fatal(err)
	}
	checkConflict := func(reason string) {
		t.Helper()
		_, err := env.svc.PublishDocBatch(ctx, publishRestore(plan))
		de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
		if de.Details["entity_uid"] != b.UID || de.Details["reason"] != reason {
			t.Fatalf("unexpected conflict: %+v", de)
		}
		req.BatchID = "new"
		_, err = env.svc.StageDocRestore(ctx, req)
		assertDomainErrorCode(t, err, domain.ErrCodeConflict)
		_, err = env.svc.GetDocBatch(ctx, domain.RoleHarness, req.DocBatchScope)
		assertDomainErrorCode(t, err, domain.ErrCodeNotFound)
		first, err := env.repo.ListDocVersions(docs[0].UID())
		if err != nil || len(first) != 2 || first[1].VersionID != out.Docs[0].VersionID {
			t.Fatal("partial undo", first, err)
		}
	}
	checkConflict("revision_mismatch")
	again, err := env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{Caller: pub.Caller, ProjectID: pub.ProjectID,
		DocID: docs[1].ID, Body: "AfterPublish [ref](docs/a.md#new)", ExpectedRevision: edited.Revision})
	if err != nil || again.Revision != b.Revision {
		t.Fatal(again, err)
	}
	checkConflict("version_mismatch")
}

func TestStageDocRestoreCorruptSnapshot(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	pub, docs := publicationFixture(t, env, false)
	out, err := env.svc.PublishDocBatch(ctx, pub)
	if err != nil {
		t.Fatal(err)
	}
	req := StageDocRestoreRequest{Caller: pub.Caller, SourceOperationID: pub.OperationID,
		DocBatchScope: DocBatchScope{ProjectID: pub.ProjectID, BatchID: "undo"}}
	plan, err := env.svc.StageDocRestore(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	p := path.Join(fsrepo.DirProjects, pub.ProjectID, fsrepo.DirDocVersions, docs[1].ID+".history", out.Docs[1].PreviousVersionID+".snapshot")
	if err := env.repo.WriteFileAtomic(p, []byte("corrupted")); err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.PublishDocBatch(ctx, publishRestore(plan))
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	req.BatchID = "another"
	_, err = env.svc.StageDocRestore(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	for i, pair := range out.Docs {
		live, _, err := env.repo.ReadDoc(pub.ProjectID, docs[i].ID)
		if err != nil || live.Revision != pair.Revision {
			t.Fatal("partial undo", live, err)
		}
	}
}

func TestStageDocRestoreRetiredPage(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	retire := retirementFixture(t, env, 1)
	uid := retire.Docs[0].DocUID
	history, err := env.svc.ListDocVersions(ctx, ListDocVersionsRequest{DocVersionScope: DocVersionScope{UID: uid}})
	if err != nil {
		t.Fatal(err)
	}
	original, backup, err := env.repo.ReadDoc(retire.ProjectID, "docs/legacy/p0")
	if err != nil {
		t.Fatal(err)
	}
	req := StageDocRestoreRequest{Caller: retire.Caller, DocBatchScope: DocBatchScope{ProjectID: retire.ProjectID, BatchID: "restore"},
		UID: uid, VersionID: history.Versions[0].VersionID, ExpectedRevision: original.Revision}
	plan, err := env.svc.StageDocRestore(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	previewRetirement(t, env.svc, &retire)
	if _, err := env.svc.RetireDocs(ctx, retire); err != nil {
		t.Fatal(err)
	}
	req.BatchID = "another"
	checkReserved := func(reason string) {
		t.Helper()
		_, err := env.svc.PublishDocBatch(ctx, publishRestore(plan))
		if de := assertDomainErrorCode(t, err, domain.ErrCodeConflict); de.Details["reason"] != reason {
			t.Fatalf("publish conflict: %+v", de)
		}
		_, err = env.svc.StageDocRestore(ctx, req)
		if de := assertDomainErrorCode(t, err, domain.ErrCodeConflict); de.Details["reason"] != reason {
			t.Fatalf("restore conflict: %+v", de)
		}
	}
	checkReserved("missing_document")
	rel, err := fsrepo.EntityRelPath(original.UID())
	if err != nil {
		t.Fatal(err)
	}
	if err := env.repo.WriteFileAtomic(rel, backup); err != nil {
		t.Fatal(err)
	}
	checkReserved("retired_document")
	if live, _, err := env.repo.ReadDoc(original.Project, original.ID); err != nil || live.Revision != original.Revision {
		t.Fatal("overwrote the backup", live, err)
	}
	got, err := env.svc.GetEntity(ctx, uid)
	if err != nil || got.UID != retire.Docs[0].TargetUID {
		t.Fatalf("lost redirect: %+v %v", got, err)
	}
}
