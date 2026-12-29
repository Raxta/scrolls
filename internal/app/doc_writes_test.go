package app

import (
	"testing"

	"scrolls/internal/domain"
)

func TestDocHistoryPreviewNoChangeAndPermissions(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	p := createDefaultProject(t, env)
	req := CreateDocRequest{Caller: agentCaller(), ProjectID: p.ID, DocID: "docs/history", Title: "Guide", Body: "## Notes\n\nText", DryRun: true}
	if _, err := env.svc.CreateDoc(ctx, req); err != nil {
		t.Fatal(err)
	}
	if ok, err := env.repo.Exists("projects/scrolls/_versions"); err != nil || ok {
		t.Fatalf("preview wrote history: %v", err)
	}
	req.DryRun = false
	first, err := env.svc.CreateDoc(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	last := env.auditLog.LastID()
	edit := ReplaceDocBodyRequest{Caller: agentCaller(), ProjectID: p.ID, DocID: first.ID, ExpectedRevision: first.Revision, Body: "\n## Notes\r\n\r\nText\n"}
	unchanged, err := env.svc.ReplaceDocBody(ctx, edit)
	if err != nil || unchanged.Revision != first.Revision || !unchanged.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("unchanged document: %+v %v", unchanged, err)
	}
	edit.Body, edit.DryRun = "Changed", true
	preview, err := env.svc.ReplaceDocBody(ctx, edit)
	if err != nil || preview.Revision == first.Revision || env.auditLog.LastID() != last {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	assertDocHistory(t, env, first)
	edit.DryRun = false
	second, err := env.svc.ReplaceDocBody(ctx, edit)
	if err != nil {
		t.Fatal(err)
	}
	active, err := env.svc.SetDocStatus(ctx, SetDocStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, DocID: first.ID,
		Status: domain.DocStatusActive, ExpectedRevision: second.Revision})
	if err != nil {
		t.Fatal(err)
	}
	edit.ExpectedRevision = active.Revision
	_, err = env.svc.ReplaceDocBody(ctx, edit)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	for _, status := range []domain.ProjectStatus{domain.ProjectStatusPaused, domain.ProjectStatusArchived} {
		p, err = env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, Status: status, ExpectedRevision: p.Revision})
		if err != nil {
			t.Fatal(err)
		}
		caller := agentCaller()
		if status == domain.ProjectStatusArchived {
			caller = harnessCaller()
		}
		_, err = env.svc.AppendDoc(ctx, AppendDocRequest{Caller: caller, ProjectID: p.ID, DocID: first.ID, Content: "denied", ExpectedRevision: active.Revision})
		assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	}
	assertDocHistory(t, env, first, second, active)
}

func TestDocHistoryImportAndBinding(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	p := createDefaultProject(t, env)
	req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Docs: []ImportDocItem{
		{DocID: "docs/guide", Title: "Guide", Body: "Details", ExternalSource: ptrStr("legacy"), ExternalID: ptrStr("guide")},
	}}
	out, err := env.svc.ImportBatch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	created := out.Docs[0]
	if _, err := env.svc.ImportBatch(ctx, req); err != nil {
		t.Fatal(err)
	}
	assertDocHistory(t, env, created)
	bind := ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Bindings: []ImportBinding{{
		UID: created.UID().String(), ExpectedRevision: created.Revision, SourcePath: ptrStr("legacy/guide.md"),
	}}, DryRun: true}
	if _, err := env.svc.ImportBatch(ctx, bind); err != nil {
		t.Fatal(err)
	}
	assertDocHistory(t, env, created)
	bind.DryRun = false
	bound, err := env.svc.ImportBatch(ctx, bind)
	if err != nil || bound.Docs[0].Revision == created.Revision || bound.Docs[0].SourcePath == nil {
		t.Fatalf("binding: %+v %v", bound, err)
	}
	bind.Bindings[0].ExpectedRevision = bound.Docs[0].Revision
	if _, err := env.svc.ImportBatch(ctx, bind); err != nil {
		t.Fatal(err)
	}
	assertDocHistory(t, env, created, bound.Docs[0])
	deprecated, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: p.ID,
		DocID: "docs/old", Title: "Old", Status: domain.DocStatusDeprecated})
	if err != nil {
		t.Fatal(err)
	}
	bind.Bindings[0] = ImportBinding{UID: deprecated.UID().String(), ExpectedRevision: deprecated.Revision, SourcePath: ptrStr("old.md")}
	_, err = env.svc.ImportBatch(ctx, bind)
	assertDomainErrorCode(t, err, domain.ErrCodeImmutableEntity)
	assertDocHistory(t, env, deprecated)
}

func TestDocHistoryIndexFailureAndRetry(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	p := createDefaultProject(t, env)
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: agentCaller(), ProjectID: p.ID, DocID: "docs/dirty", Title: "Draft"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.db.Close(); err != nil {
		t.Fatal(err)
	}
	req := AppendDocRequest{Caller: agentCaller(), ProjectID: p.ID, DocID: doc.ID, ExpectedRevision: doc.Revision, Content: "Once"}
	saved, err := env.svc.AppendDoc(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if saved == nil || de.Details["disk_saved"] != true || de.Details["new_revision"] != saved.Revision {
		t.Fatalf("missing commit details: %+v", de)
	}
	_, err = env.svc.AppendDoc(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	assertDocHistory(t, env, doc, saved)
	restored, err := reopenRetirement(t, env).GetEntity(ctx, doc.UID().String())
	if err != nil || restored.Revision != saved.Revision {
		t.Fatalf("recovery: %+v %v", restored, err)
	}
}
