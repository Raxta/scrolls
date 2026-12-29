package e2e

import (
	"path"
	"slices"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func TestReviewedRetirement(t *testing.T) {
	for _, tc := range []struct{ source, address string }{
		{"archive/original.md", "archive/original.md"},
		{"archive/a%20b.md", "archive/a%2520b.md"},
		{"archive/a#b.md", "archive/a%23b.md"},
	} {
		t.Run(path.Base(tc.source), func(t *testing.T) {
			checkReviewedRetirement(t, tc.source, tc.address)
		})
	}
}

func checkReviewedRetirement(t *testing.T, source, bookmark string) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	const (
		body   = "[Decision](scrolls://projects/demo/adr/ADR-001)\n\nOriginalSnapshotNote"
		reason = "Checked the additional paragraph"
	)
	batch := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs("demo", "import", args{
		"adrs": []args{{"title": "Decision", "external_source": "repo", "external_id": "original-decision"}},
		"docs": []args{{"doc_id": "docs/old", "title": "Old", "body": body, "aliases": []string{"archive/former.md"},
			"external_source": "repo", "external_id": "navigation/old", "source_path": source}},
	}))
	doc := batch.Docs[0]
	uid := doc.UID().String()
	target := batch.ADRs[0].UID().String()
	checkScope := func(dest string) {
		t.Helper()
		for _, address := range []string{bookmark, "archive/former.md"} {
			s.reject(t, s.harness, "get_entity", args{"project": "demo", "uid": address}, domain.ErrCodeNotFound)
			got := callToolJSON[sqlite.EntityDetail](t, s.harness, "get_entity", args{"uid": address, "project": "demo", "source_uid": target})
			if got.UID != dest {
				t.Fatalf("bookmark %s led to %s, expected %s", address, got.UID, dest)
			}
		}
	}
	checkScope(uid)
	item := args{"doc_uid": uid, "expected_revision": doc.Revision, "target_uid": target}
	request := writeArgs("demo", "preserve", args{"docs": []args{item}, "expected_aliases_revision": batch.AliasesRevision})
	blocked := preview[app.RetireDocsResult](t, s, "retire_docs", request)
	if blocked.State != "blocked" || blocked.Docs[0].State != "blocked" {
		t.Fatal(blocked)
	}
	item["content_review"] = args{"decision": "preserve_snapshot", "expected_body_sha256": blocked.Docs[0].BodySHA256, "reason": reason}
	plan := preview[app.RetireDocsResult](t, s, "retire_docs", request)
	if plan.Partial || len(plan.Docs[0].Incoming) != 0 || !slices.Contains(plan.Docs[0].Addresses, bookmark) {
		t.Fatalf("unexpected plan for external bookmark: %+v", plan.Docs[0])
	}
	read := args{"operation_id": plan.OperationID}
	s.reject(t, s.harness, "get_retired_doc", read, domain.ErrCodeNotFound)
	request["expected_plan_checksum"] = plan.PlanChecksum
	done := callToolJSON[app.RetireDocsResult](t, s.harness, "retire_docs", request)
	if done.OperationID != plan.OperationID || done.State != "applied" || done.Docs[0].State != "applied" {
		t.Fatal(done)
	}
	s.reject(t, s.harness, "retire_docs", request, domain.ErrCodeConflict)
	s = s.rebuild(t)
	s.reject(t, s.agent, "get_retired_doc", read, domain.ErrCodeForbidden)
	history, err := s.repo.ListDocVersions(doc.UID())
	check(t, err)
	id := history[0].VersionID
	rejectHistory(t, s, "get_doc_version", args{"uid": uid, "version_id": id},
		"projects/demo/doc-versions/"+id+"?uid="+uid, domain.ErrCodeNotFound, 404)
	s.reject(t, s.harness, "get_retired_doc", args{"operation_id": done.OperationID, "doc_uid": "demo:doc:docs/other"}, domain.ErrCodeNotFound)
	checkSnapshot := func() {
		t.Helper()
		s.unchanged(t, func() {
			got := callToolJSON[domain.Doc](t, s.harness, "get_retired_doc", read)
			if got.UID() != doc.UID() || got.Revision != doc.Revision || got.Body != body || got.SourcePath == nil || *got.SourcePath != *doc.SourcePath {
				t.Fatalf("unexpected snapshot: %+v", got)
			}
		})
	}
	checkSnapshot()
	if s.count(t, `SELECT count(*) FROM audit_events WHERE action='retire_docs' AND actor='acceptance' AND role='harness' AND run_id='preserve'
		AND json_extract(details_json,'$.operation_id')=? AND json_extract(details_json,'$.plan_checksum')=?
		AND json_extract(details_json,'$.review_reasons."demo:doc:docs/old"')=? AND json_extract(details_json,'$.doc_revisions."demo:doc:docs/old"')=?
		AND instr(details_json,'OriginalSnapshotNote')=0`, done.OperationID, plan.PlanChecksum, reason, doc.Revision) != 1 {
		t.Fatal("retirement audit lost the decision or exposed the saved text")
	}
	checkActive := func(expected int, dest string) {
		t.Helper()
		checkScope(dest)
		hits, err := s.db.SearchFTS(t.Context(), sqlite.SearchOptions{Project: "demo", Query: "OriginalSnapshotNote"})
		check(t, err)
		if len(hits) != expected || s.count(t, "SELECT count(*) FROM entities WHERE uid=?", uid) != expected {
			t.Fatalf("unexpected live documents or search results: %+v", hits)
		}
		for _, address := range []string{plan.Docs[0].OldURI, doc.ID, doc.ID + ".md"} {
			got := callToolJSON[sqlite.EntityDetail](t, s.harness, "get_entity", args{"uid": address, "project": "demo"})
			if got.UID != dest {
				t.Fatalf("%s led to %s, expected %s", address, got.UID, dest)
			}
		}
	}
	checkActive(0, target)
	undo := writeArgs("demo", "rollback", args{"operation_id": done.OperationID})
	for range 2 {
		restored := callToolJSON[app.RollbackRetiredDocsResult](t, s.harness, "rollback_retired_docs", undo)
		if restored.State != "rolled_back" || restored.Documents[uid] != doc.Revision {
			t.Fatal(restored)
		}
	}
	if s.count(t, "SELECT count(*) FROM audit_events WHERE action='rollback_retired_docs'") != 1 {
		t.Fatal("rollback was committed twice")
	}
	checkActive(1, uid)
	callToolJSON[domain.Doc](t, s.harness, "append_doc", writeArgs("demo", "later", args{
		"doc_id": doc.ID, "expected_revision": doc.Revision, "content": "Subsequent edit",
	}))
	checkSnapshot()
	check(t, s.repo.WriteFileAtomic(path.Join("projects/demo/_retired", done.OperationID, doc.ID+".md"), []byte("changed")))
	s.reject(t, s.harness, "get_retired_doc", read, domain.ErrCodeConflict)
}
