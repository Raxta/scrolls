package app

import (
	"bytes"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func publicationFixture(t *testing.T, env *testEnv, unchanged bool) (PublishDocBatchRequest, []*domain.Doc) {
	t.Helper()
	ctx := t.Context()
	p := createDefaultProject(t, env)
	imported, err := env.svc.ImportBatch(ctx, ImportBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Docs: []ImportDocItem{
		{DocID: "docs/a", Title: "Guide", Status: domain.DocStatusActive, ExternalSource: ptrStr("repo"), ExternalID: ptrStr("a"),
			SourcePath: ptrStr("legacy/a.md"), Tags: []string{"reports"}, Body: "## Old\nBeforePublish"},
		{DocID: "docs/b", Title: "Links", Body: "BeforePublish [ref](docs/a.md#old)"},
		{DocID: "docs/c", Title: "Static", Body: "keep"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	scope := DocBatchScope{ProjectID: p.ID, BatchID: "review"}
	stage := StageDocBatchRequest{Caller: harnessCaller(), DocBatchScope: scope}
	after := []string{"## New\nBeforePublish", "AfterPublish [ref](docs/a.md#new)", "keep"}
	for i, d := range imported.Docs {
		if unchanged {
			after[i] = d.Body
		}
		stage.Docs = append(stage.Docs, StageDocInput{UID: d.UID().String(), ExpectedRevision: d.Revision, Body: &after[i]})
	}
	if _, err := env.svc.StageDocBatch(ctx, stage); err != nil {
		t.Fatal(err)
	}
	preview := PreviewDocBatchRequest{DocBatchScope: scope}
	plan, err := env.svc.PreviewDocBatch(ctx, domain.RoleHarness, preview)
	if err != nil || !plan.Ready {
		t.Fatalf("preview: %+v %v", plan, err)
	}
	return PublishDocBatchRequest{PreviewDocBatchRequest: preview, Caller: harnessCaller(), OperationID: "publish", PlanID: plan.PlanID}, imported.Docs
}

func TestPublishDocBatch(t *testing.T) {
	for _, unchanged := range []bool{false, true} {
		env := newTestEnv(t)
		req, before := publicationFixture(t, env, unchanged)
		ctx := t.Context()
		file := attachRetireFile(t, env, &RetireDoc{DocUID: before[0].UID().String()})
		source := before[0].UID().String()
		if original, err := env.svc.GetEntityAt(ctx, req.ProjectID, source, "./a.md"); err != nil || original.UID != source {
			t.Fatalf("source path fixture: %+v %v", original, err)
		}
		events, stop := env.events.Subscribe()
		last := env.auditLog.LastID()
		out, err := env.svc.PublishDocBatch(ctx, req)
		n := 2
		if unchanged {
			n = 0
		}
		if err != nil || len(out.Docs) != n || len(events) != n || env.auditLog.LastID() != last+1 {
			t.Fatalf("publication: %+v %v, events: %d", out, err, len(events))
		}
		for i, doc := range before {
			live, _, err := env.repo.ReadDoc(doc.Project, doc.ID)
			if err != nil {
				t.Fatal(err)
			}
			if i >= n {
				if !reflect.DeepEqual(live, doc) {
					t.Fatalf("unmodified page changed: %+v", live)
				}
				assertDocHistory(t, env, doc)
				continue
			}
			assertDocHistory(t, env, doc, live)
			pair := out.Docs[i]
			versions, err := env.repo.ListDocVersions(doc.UID())
			if err != nil || versions[0].VersionID != pair.PreviousVersionID || versions[1].VersionID != pair.VersionID ||
				versions[1].OperationID != req.OperationID || versions[1].Action != domain.ActionPublishDocBatch ||
				pair.PreviousRevision != doc.Revision || pair.Revision != live.Revision {
				t.Fatalf("version pair: %+v %+v %v", versions, pair, err)
			}
			want := *doc
			want.Body, want.Revision, want.UpdatedAt = live.Body, live.Revision, live.UpdatedAt
			if !reflect.DeepEqual(live, &want) {
				t.Fatalf("metadata changed: %+v", live)
			}
			ev := <-events
			if ev.Type != audit.EventEntityUpdated || ev.EntityUID != pair.UID || ev.Payload["operation_id"] != req.OperationID ||
				ev.Actor != req.Caller.Actor || ev.RunID != req.Caller.RunID || ev.Payload["revision"] != live.Revision {
				t.Fatalf("unexpected event: %+v", ev)
			}
		}
		detail, err := env.svc.GetEntityAt(ctx, req.ProjectID, source, "./a.md")
		if err != nil || detail.UID != before[0].UID().String() || len(detail.Artifacts) != 1 || detail.Artifacts[0].UID() != file.UID() {
			t.Fatalf("address or attachment lost: %+v %v", detail, err)
		}
		retry, err := env.svc.PublishDocBatch(ctx, req)
		if err != nil || !reflect.DeepEqual(retry, out) || len(events) != 0 || env.auditLog.LastID() != last+1 {
			t.Fatalf("duplicate publication: %+v %v", retry, err)
		}
		stop()
		log, err := os.ReadFile(env.auditLog.EventsPath())
		if err != nil || bytes.Contains(log, []byte("BeforePublish")) || bytes.Contains(log, []byte("AfterPublish")) {
			t.Fatalf("unexpected audit content: %v", err)
		}
		if !unchanged {
			checkPublishedIndex(t, env.svc)
		}
	}
}

func checkPublishedIndex(t *testing.T, s *AppService) {
	t.Helper()
	ctx := t.Context()
	rows, err := s.Search(ctx, sqlite.SearchOptions{Query: "AfterPublish"})
	if err != nil || len(rows) != 1 || rows[0].UID != "scrolls:doc:docs/b" {
		t.Fatalf("new text: %+v %v", rows, err)
	}
	rows, err = s.Search(ctx, sqlite.SearchOptions{Query: "BeforePublish"})
	if err != nil || len(rows) != 1 || rows[0].UID != "scrolls:doc:docs/a" {
		t.Fatalf("stale text: %+v %v", rows, err)
	}
	d, err := s.GetEntity(ctx, "scrolls:doc:docs/b")
	if err != nil || len(d.LinkOccurrences) != 1 || d.LinkOccurrences[0].Fragment != "new" || d.LinkOccurrences[0].Broken {
		t.Fatalf("links: %+v %v", d, err)
	}
}

func TestPublishDocBatchIndexFailure(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	req, before := publicationFixture(t, env, false)
	_, err := env.db.SQL().Exec(`CREATE TRIGGER fail_batch BEFORE UPDATE ON entities WHEN NEW.local_id='docs/b' BEGIN SELECT RAISE(ABORT, 'index failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := env.svc.PublishDocBatch(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if de.Details["disk_saved"] != true || de.Details["operation_id"] != req.OperationID || len(out.Docs) != 2 || env.indexer.DirtyCount() != 1 {
		t.Fatalf("missing commit details: %+v %+v", de, out)
	}
	for i, pair := range out.Docs {
		indexed, err := env.db.GetEntity(ctx, pair.UID)
		if err != nil || indexed.Revision != before[i].Revision {
			t.Fatalf("partial SQLite commit: %+v %v", indexed, err)
		}
		live, _, err := env.repo.ReadDoc(req.ProjectID, before[i].ID)
		if err != nil || live.Revision != pair.Revision {
			t.Fatalf("partial publication: %+v %v", live, err)
		}
	}
	got, err := env.svc.GetDocPublication(ctx, domain.RoleHarness, GetDocPublicationRequest{ProjectID: req.ProjectID, OperationID: req.OperationID})
	if err != nil || !reflect.DeepEqual(got, out) {
		t.Fatalf("receipt: %+v %v", got, err)
	}
	_, err = env.svc.Search(ctx, sqlite.SearchOptions{Query: "BeforePublish"})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	_, err = env.svc.GetEntity(ctx, out.Docs[0].UID)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	_, err = env.svc.ListDocVersions(ctx, ListDocVersionsRequest{DocVersionScope: DocVersionScope{UID: out.Docs[0].UID}})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: req.ProjectID, DocID: "docs/duplicate",
		Title: "Duplicate", ExternalSource: before[0].ExternalSource, ExternalID: before[0].ExternalID})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if doc != nil {
		t.Fatal("deduplication exposed a page during recovery")
	}
	_, err = env.svc.AppendDoc(ctx, AppendDocRequest{Caller: harnessCaller(), ProjectID: req.ProjectID, DocID: before[0].ID,
		ExpectedRevision: out.Docs[0].Revision, Content: "unavailable", DryRun: true})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	for _, rescan := range []bool{true, false} {
		_, err = env.svc.ValidateProject(ctx, ValidateProjectRequest{Rescan: rescan})
		assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	}
	if _, err = env.db.SQL().Exec("DROP TRIGGER fail_batch"); err != nil {
		t.Fatal(err)
	}
	if err = env.indexer.ProcessDirty(ctx); err != nil || env.indexer.DirtyCount() != 0 {
		t.Fatalf("repair: %v", err)
	}
	checkPublishedIndex(t, env.svc)
}

func TestPublishDocBatchDirtyLinkSource(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	req, docs := publicationFixture(t, env, false)
	_, err := env.db.SQL().Exec(`CREATE TRIGGER fail_edit BEFORE UPDATE ON entities WHEN NEW.local_id='docs/b' BEGIN SELECT RAISE(ABORT, 'index failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	b := docs[1]
	updated, err := env.svc.ReplaceDocBody(ctx, ReplaceDocBodyRequest{Caller: harnessCaller(), ProjectID: req.ProjectID,
		DocID: b.ID, ExpectedRevision: b.Revision, Body: "link removed"})
	assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if _, err = env.db.SQL().Exec("DROP TRIGGER fail_edit"); err != nil {
		t.Fatal(err)
	}
	// The preview uses canonical files. The working graph still links to #old.
	req.BatchID = "one-page"
	if _, err := env.svc.StageDocBatch(ctx, StageDocBatchRequest{Caller: harnessCaller(), DocBatchScope: req.DocBatchScope,
		Docs: []StageDocInput{{UID: docs[0].UID().String(), ExpectedRevision: docs[0].Revision, Body: ptrStr("## New\nBeforePublish")}}}); err != nil {
		t.Fatal(err)
	}
	plan, err := env.svc.PreviewDocBatch(ctx, domain.RoleHarness, req.PreviewDocBatchRequest)
	if err != nil || !plan.Ready {
		t.Fatalf("fresh plan unavailable: %+v %v", plan, err)
	}
	req.PlanID = plan.PlanID
	_, err = env.svc.PublishDocBatch(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if de.Details["reason"] != "index_pending" {
		t.Fatalf("missing graph precondition: %+v", de)
	}
	assertDocHistory(t, env, docs[0])
	if err := env.indexer.ProcessDirty(ctx); err != nil {
		t.Fatal(err)
	}
	stale := req
	stale.BatchID = "review"
	stale.Decisions = []DocBatchDecision{{UID: b.UID().String(), ExpectedRevision: b.Revision, BodySHA256: "stale", Reason: "outdated"}}
	_, err = env.svc.PublishDocBatch(ctx, stale)
	de = assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["reason"] != "decision_mismatch" || de.Details["current_revision"] != updated.Revision || de.Details["entity_uid"] != b.UID().String() {
		t.Fatalf("stale decision: %+v", de)
	}
	if _, err := env.svc.PublishDocBatch(ctx, req); err != nil {
		t.Fatal(err)
	}
	if report, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{}); err != nil || !report.Valid {
		t.Fatalf("stale link: %+v %v", report, err)
	}
}

func TestPublishDocBatchAuditFailure(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	req, docs := publicationFixture(t, env, false)
	events, stop := env.events.Subscribe()
	defer stop()
	// Break the audit append after lookup and preview, before switching pages.
	clock := env.svc.nowFunc
	name := env.auditLog.EventsPath()
	env.svc.nowFunc = func() time.Time {
		if err := os.Rename(name, name+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
		return clock()
	}
	out, err := env.svc.PublishDocBatch(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	if out != nil || de.Details["disk_saved"] != false || len(events) != 0 {
		t.Fatalf("false success: %+v %+v", out, de)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name+".saved", name); err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		assertDocHistory(t, env, doc)
		live, _, err := env.repo.ReadDoc(doc.Project, doc.ID)
		if err != nil || live.Revision != doc.Revision {
			t.Fatalf("partial rollback: %+v %v", live, err)
		}
	}
	env.svc.nowFunc = clock
	if _, err := env.svc.PublishDocBatch(ctx, req); err != nil {
		t.Fatal(err)
	}
}

func TestPublishDocBatchConcurrentEdit(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	req, docs := publicationFixture(t, env, false)
	b := docs[1]
	var wg sync.WaitGroup
	var editErr, publishErr error
	wg.Go(func() {
		_, editErr = env.svc.AppendDoc(ctx, AppendDocRequest{Caller: harnessCaller(), ProjectID: req.ProjectID,
			DocID: b.ID, ExpectedRevision: b.Revision, Content: "later"})
	})
	wg.Go(func() { _, publishErr = env.svc.PublishDocBatch(ctx, req) })
	wg.Go(func() {
		for i := 0; i < 3; i++ {
			report, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{Rescan: true})
			if err != nil || !report.Valid {
				t.Errorf("partial scan: %+v %v", report, err)
			}
			d, err := env.svc.GetEntity(ctx, b.UID().String())
			if err != nil || len(d.LinkOccurrences) != 1 || d.LinkOccurrences[0].Broken ||
				!bytes.Contains([]byte(d.BodyMD), []byte("#"+d.LinkOccurrences[0].Fragment)) {
				t.Errorf("inconsistent reader: %+v %v", d, err)
			}
		}
	})
	wg.Wait()
	if editErr != nil {
		assertDomainErrorCode(t, editErr, domain.ErrCodeConflict)
		if publishErr != nil {
			t.Fatal(publishErr)
		}
		checkPublishedIndex(t, env.svc)
	} else {
		de := assertDomainErrorCode(t, publishErr, domain.ErrCodeConflict)
		if de.Details["reason"] != "revision_mismatch" || de.Details["entity_uid"] != b.UID().String() {
			t.Fatalf("wrong conflict: %+v", de)
		}
		assertDocHistory(t, env, docs[0])
	}
}
