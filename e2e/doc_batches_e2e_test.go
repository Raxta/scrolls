package e2e

import (
	"maps"
	"net/url"
	"reflect"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func TestDocBatchPreview(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	create := func(id, before, after string) args {
		d := callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs("demo", "setup", args{
			"doc_id": id, "title": id, "body": before,
		}))
		return args{"uid": d.UID().String(), "expected_revision": d.Revision, "body": after}
	}
	a := create("docs/a", "## Results\nPASS 42\n## More\nkeep", "## Results\n## More\nkeep")
	b := create("docs/b", "## Proof\n[artifact:art_evidence]", "")
	c := create("docs/c", "same", "same")
	stage := func(items ...args) app.DocBatchResult {
		return callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", writeArgs("demo", "stage", args{
			"batch_id": "reports", "docs": items,
		}))
	}
	batch := stage(c, b, a)
	input := args{"project": "demo", "batch_id": "reports"}
	plan := func() app.DocBatchPlan {
		return callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", input)
	}
	diff := args{"project": "demo", "batch_id": "reports", "uid": a["uid"], "batch_revision": batch.Revision, "limit": 1}
	var approved app.DocBatchPlan
	s.unchanged(t, func() {
		first := plan()
		if first.Ready || first.PlanID == "" || first.BatchRevision != batch.Revision || len(first.Docs) != 3 ||
			first.Docs[0].DocProposalInfo != batch.Docs[0] || first.Docs[0].Removed != 1 || !first.Docs[0].NeedsDecision ||
			first.Docs[1].Removed != 2 || !first.Docs[1].Empty || !first.Docs[1].NeedsDecision ||
			len(first.Docs[1].Links) != 1 || first.Docs[1].Links[0].Change != "removed" || first.Docs[1].Links[0].Raw != "[artifact:art_evidence]" ||
			first.Docs[2].State != "unchanged" || first.Docs[2].NeedsDecision {
			t.Fatalf("partial or unsafe review: %+v", first)
		}
		var lines []app.DocDiffLine
		for offset := 0; offset < 4; offset++ {
			diff["offset"] = offset
			d := callToolJSON[app.DocBatchDiff](t, s.harness, "diff_doc_batch", diff)
			if d.Total != 4 || d.DocProposalInfo != batch.Docs[0] || d.Removed != 1 || d.Added != 0 ||
				len(d.Hunks) != 1 || len(d.Hunks[0].Lines) != 1 || d.HasMore != (offset < 3) || d.HasMore && d.NextOffset != offset+1 {
				t.Fatalf("bad diff page: %+v", d)
			}
			lines = append(lines, d.Hunks[0].Lines[0])
		}
		if lines[1] != (app.DocDiffLine{Kind: "remove", OldLine: 2, Text: "PASS 42"}) {
			t.Fatalf("lost result: %+v", lines)
		}
		decision := func(i int, reason string) app.DocBatchDecision {
			doc := batch.Docs[i]
			return app.DocBatchDecision{UID: doc.UID, ExpectedRevision: doc.ExpectedRevision, BodySHA256: doc.BodySHA256, Reason: reason}
		}
		one, two := decision(0, "result superseded"), decision(1, "evidence moved")
		input["decisions"] = []app.DocBatchDecision{one}
		if partial := plan(); partial.Ready || partial.Docs[0].NeedsDecision || !partial.Docs[1].NeedsDecision {
			t.Fatalf("decision covered another UID: %+v", partial)
		}
		input["decisions"] = []app.DocBatchDecision{one, two}
		approved = plan()
		input["decisions"] = []app.DocBatchDecision{two, one}
		if !approved.Ready || first.PlanID == approved.PlanID || !reflect.DeepEqual(plan(), approved) {
			t.Fatalf("unstable plan: %+v", approved)
		}
		for _, invalid := range [][]app.DocBatchDecision{{one, one}, {decision(0, "  ")}, {{UID: "other", Reason: "unknown"}}} {
			input["decisions"] = invalid
			callToolExpectDomainError(t, s.harness, "preview_doc_batch", input, domain.ErrCodeValidationError)
		}
		one.Reason = "new reason"
		input["decisions"] = []app.DocBatchDecision{one, two}
		if plan().PlanID == approved.PlanID {
			t.Fatal("changed reason retained plan ID")
		}
	})
	old := a["body"]
	a["body"], a["expected_proposal_revision"] = "## Results\nCORRECTED\n## More\nkeep", batch.Docs[0].ProposalRevision
	updated := stage(a)
	s.reject(t, s.harness, "preview_doc_batch", input, domain.ErrCodeConflict)
	s.reject(t, s.harness, "diff_doc_batch", diff, domain.ErrCodeConflict)
	delete(input, "decisions")
	if plan().Docs[0].NeedsDecision {
		t.Fatal("corrected text requires an obsolete decision")
	}
	a["body"], a["expected_proposal_revision"] = old, updated.Docs[0].ProposalRevision
	reverted := stage(a)
	if reverted.Revision == batch.Revision {
		t.Fatal("old batch revision revived")
	}
	input["decisions"] = []app.DocBatchDecision{*approved.Docs[0].Decision, *approved.Docs[1].Decision}
	if plan().PlanID == approved.PlanID {
		t.Fatal("old plan revived after two corrections")
	}
	callToolJSON[domain.Doc](t, s.harness, "append_doc", writeArgs("demo", "edit", args{
		"doc_id": "docs/a", "expected_revision": a["expected_revision"], "content": "later",
	}))
	diff["batch_revision"] = reverted.Revision
	s.reject(t, s.harness, "diff_doc_batch", diff, domain.ErrCodeConflict)
	if conflict := plan(); conflict.Ready || conflict.Docs[0].State != "conflict" || conflict.Docs[0].Conflict != "revision_mismatch" {
		t.Fatalf("stale page: %+v", conflict)
	}
}

func TestPublishDocBatchMCP(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	d := callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs("demo", "setup", args{
		"doc_id": "docs/report", "title": "Report", "body": "## Results\nPrevious evidence",
	}))
	scope := args{"project": "demo", "batch_id": "review"}
	stage := writeArgs("demo", "stage", args{"batch_id": "review", "docs": []args{
		{"uid": d.UID().String(), "expected_revision": d.Revision, "body": ""},
	}})
	batch := callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", stage)
	decision := app.DocBatchDecision{UID: d.UID().String(), ExpectedRevision: d.Revision,
		BodySHA256: batch.Docs[0].BodySHA256, Reason: "evidence superseded"}
	input := writeArgs("demo", "publish", args{"batch_id": "review", "operation_id": "one"})
	lookup := args{"project": "demo", "operation_id": "one"}
	input["plan_id"] = callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", scope).PlanID
	issue := s.reject(t, s.harness, "publish_doc_batch", input, domain.ErrCodeConflict)
	if issue.Details["reason"] != "decision_required" || issue.Details["entity_uid"] != d.UID().String() {
		t.Fatalf("missing decision conflict: %+v", issue)
	}
	approved := maps.Clone(scope)
	approved["decisions"] = []app.DocBatchDecision{decision}
	input["plan_id"] = callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", approved).PlanID
	input["decisions"] = approved["decisions"]
	for key, value := range map[string]any{"dry_run": nil, "dryRun": true, "dry_run_typo": true} {
		bad := maps.Clone(input)
		bad[key] = value
		s.reject(t, s.harness, "publish_doc_batch", bad, domain.ErrCodeValidationError)
	}
	other := maps.Clone(input)
	decision.Reason = "another reason"
	other["decisions"] = []app.DocBatchDecision{decision}
	s.reject(t, s.harness, "publish_doc_batch", other, domain.ErrCodeConflict)
	if plan := preview[app.DocPublication](t, s, "publish_doc_batch", input); plan.Status != "preview" || len(plan.Docs) != 1 {
		t.Fatalf("invalid preview: %+v", plan)
	}
	s.reject(t, s.harness, "get_doc_publication", lookup, domain.ErrCodeNotFound)
	out := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", input)
	if out.Status != fsrepo.DocBatchPublished || len(out.Docs) != 1 || out.Docs[0].PreviousRevision != d.Revision ||
		out.Docs[0].PreviousVersionID == "" || out.Docs[0].VersionID == "" || s.entity(t, d.UID().String()).BodyMD != "" {
		t.Fatalf("invalid publication: %+v", out)
	}
	callToolJSON[domain.Doc](t, s.harness, "append_doc", writeArgs("demo", "edit", args{
		"doc_id": d.ID, "expected_revision": out.Docs[0].Revision, "content": "later",
	}))
	s = s.rebuild(t)
	s.unchanged(t, func() {
		saved := callToolJSON[app.DocPublication](t, s.harness, "get_doc_publication", lookup)
		retry := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", input)
		state := callToolJSON[app.DocBatchResult](t, s.harness, "get_doc_batch", scope)
		if !reflect.DeepEqual(saved, out) || !reflect.DeepEqual(retry, out) || state.Status != out.Status ||
			state.OperationID != out.OperationID || s.entity(t, d.UID().String()).BodyMD != "later" {
			t.Fatalf("receipt changed: %+v %+v %+v", saved, retry, state)
		}
	})
	s.reject(t, s.harness, "publish_doc_batch", other, domain.ErrCodeConflict)
	input["operation_id"] = "two"
	s.reject(t, s.harness, "publish_doc_batch", input, domain.ErrCodePreconditionFailed)
	s.reject(t, s.harness, "stage_doc_batch", stage, domain.ErrCodePreconditionFailed)
	s.reject(t, s.harness, "cancel_doc_batch", writeArgs("demo", "cancel", args{
		"batch_id": "review", "expected_revision": batch.Revision,
	}), domain.ErrCodePreconditionFailed)
}

func TestStageDocRestoreMCP(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	var items []args
	for _, id := range []string{"docs/a", "docs/b", "docs/static"} {
		d := callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs("demo", "setup", args{
			"doc_id": id, "title": id, "body": "A",
		}))
		body := "B"
		if id == "docs/static" {
			body = d.Body
		}
		items = append(items, args{"uid": d.UID().String(), "expected_revision": d.Revision, "body": body})
	}
	stage := writeArgs("demo", "stage", args{"batch_id": "first", "docs": items})
	callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", stage)
	first := callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", args{"project": "demo", "batch_id": "first"})
	pub := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", writeArgs("demo", "first", args{
		"batch_id": "first", "operation_id": "one", "plan_id": first.PlanID,
	}))
	s = s.rebuild(t)
	restore := writeArgs("demo", "prepare", args{"batch_id": "undo", "source_operation_id": "one"})
	s.reject(t, s.agent, "stage_doc_restore", restore, domain.ErrCodeForbidden)
	for k, v := range (args{"dry_run": nil, "dryRun": true, "uid": items[0]["uid"], "expected_revision": "", "version_id": "x"}) {
		bad := maps.Clone(restore)
		bad[k] = v
		s.reject(t, s.harness, "stage_doc_restore", bad, domain.ErrCodeValidationError)
	}
	dry := preview[app.DocBatchPlan](t, s, "stage_doc_restore", restore)
	scope := args{"project": "demo", "batch_id": "undo"}
	s.reject(t, s.harness, "get_doc_batch", scope, domain.ErrCodeNotFound)
	plan := callToolJSON[app.DocBatchPlan](t, s.harness, "stage_doc_restore", restore)
	if !plan.Ready || len(plan.Docs) != 2 || !reflect.DeepEqual(dry, plan) {
		t.Fatal("unexpected undo plan", plan)
	}
	s.unchanged(t, func() {
		retry := callToolJSON[app.DocBatchPlan](t, s.harness, "stage_doc_restore", restore)
		preview := callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", scope)
		if !reflect.DeepEqual(plan, retry) || !reflect.DeepEqual(plan, preview) {
			t.Fatal("staging changed the plan", plan, retry, preview)
		}
		for i, page := range plan.Docs {
			d := callToolJSON[app.DocBatchDiff](t, s.harness, "diff_doc_batch", args{
				"project": "demo", "batch_id": "undo", "batch_revision": plan.BatchRevision, "uid": page.UID,
			})
			if d.Added != 1 || d.Removed != 1 || d.SourceVersionID != pub.Docs[i].PreviousVersionID ||
				d.ExpectedRevision != pub.Docs[i].Revision || s.entity(t, page.UID).BodyMD != "B" {
				t.Fatalf("incorrect restore diff: %+v", d)
			}
		}
	})
	stage["batch_id"] = "undo"
	s.reject(t, s.harness, "stage_doc_batch", stage, domain.ErrCodePreconditionFailed)
	input := writeArgs("demo", "commit", args{"batch_id": "undo", "operation_id": "two", "plan_id": plan.PlanID})
	out := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", input)
	s = s.rebuild(t)
	s.reject(t, s.harness, "stage_doc_restore", restore, domain.ErrCodePreconditionFailed)
	s.unchanged(t, func() {
		retry := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", input)
		if !reflect.DeepEqual(out, retry) || len(out.Docs) != 2 {
			t.Fatal("duplicate restore", out, retry)
		}
		for i, p := range out.Docs {
			h := callToolJSON[app.DocVersionList](t, s.agent, "list_doc_versions", args{"uid": p.UID})
			orig := pub.Docs[i]
			if h.Total != 3 || h.Versions[0].VersionID != p.VersionID || h.Versions[0].DocRestoreSource != p.DocRestoreSource ||
				p.SourceVersionID != orig.PreviousVersionID || p.SourceOperationID != "one" || p.PreviousVersionID != orig.VersionID ||
				p.VersionID == p.SourceVersionID || h.Versions[1].VersionID != p.PreviousVersionID || s.entity(t, p.UID).BodyMD != "A" {
				t.Fatalf("broken history: %+v %+v", p, h)
			}
			diff := callToolJSON[app.DocVersionDiff](t, s.agent, "diff_doc_versions", args{
				"uid": p.UID, "from_version_id": p.PreviousVersionID, "to_version_id": p.VersionID,
			})
			if diff.Added != 1 || diff.Removed != 1 {
				t.Fatal("lost intermediate version", diff)
			}
		}
	})
}

func TestDocBatchPreviewExternalIncoming(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	s.project(t, archive, t.TempDir())
	target := callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs("demo", "setup", args{
		"doc_id": "docs/test", "title": "Report", "body": "## Old\nPASS",
	}))
	source := callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs(archive, "setup", args{
		"doc_id": "docs/ref", "title": "Reference", "body": "No links",
	}))
	callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", writeArgs("demo", "stage", args{
		"batch_id": "rename", "docs": []args{{"uid": target.UID().String(), "expected_revision": target.Revision, "body": "## New\nPASS"}},
	}))
	before := callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", args{"project": "demo", "batch_id": "rename"})
	// Simulate a saved source whose index update has not run yet.
	source.Body = "[test](scrolls://projects/demo/docs/test#old)"
	_, _, err := s.repo.WriteDoc(&source)
	check(t, err)
	issue := s.reject(t, s.harness, "publish_doc_batch", writeArgs("demo", "publish", args{
		"batch_id": "rename", "plan_id": before.PlanID, "operation_id": "rename",
	}), domain.ErrCodeConflict)
	if !before.Ready || issue.Details["reason"] != "missing_fragment" || issue.Details["entity_uid"] != target.UID().String() {
		t.Fatalf("incoming link changed: %+v", issue)
	}
	s.unchanged(t, func() {
		plan := callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", args{"project": "demo", "batch_id": "rename"})
		links := plan.Docs[0].Links
		if plan.Ready || len(links) != 1 || links[0].SourceUID != source.UID().String() ||
			links[0].Reason != "missing_fragment" || links[0].Change != "new_issue" {
			t.Fatalf("missing cross-project issue: %+v", plan)
		}
	})
}

func TestDocBatchResumeAndIsolation(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	create := func(id string) domain.Doc {
		return callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs("demo", "setup", args{
			"doc_id": id, "title": id, "status": "active", "body": "published",
		}))
	}
	a, b := create("docs/reports/a"), create("docs/reports/b")
	uid := a.UID().String()
	before := treeHashes(t, s.repo.ProjectsDir())
	scope := args{"project": "demo", "batch_id": "reports"}
	item := args{"uid": uid, "expected_revision": a.Revision, "body": "\r\nPrivateProposal\r\nADR-991\n"}
	chunk := func(items ...args) args {
		return writeArgs("demo", "stage", args{"batch_id": "reports", "docs": items})
	}
	rejectInvalidPreview := func(name string, in args) {
		t.Helper()
		for key, val := range map[string]any{"dry_run": nil, "dryRun": true, "dry_run_typo": true} {
			bad := maps.Clone(in)
			bad[key] = val
			s.reject(t, s.harness, name, bad, domain.ErrCodeValidationError)
		}
	}
	get := func() app.DocBatchResult {
		return callToolJSON[app.DocBatchResult](t, s.harness, "get_doc_batch", scope)
	}
	stage := func(items ...args) app.DocBatchResult {
		return callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", chunk(items...))
	}
	for _, name := range []string{"stage_doc_batch", "get_doc_batch", "preview_doc_batch", "diff_doc_batch", "cancel_doc_batch", "publish_doc_batch", "get_doc_publication"} {
		s.reject(t, s.agent, name, args{}, domain.ErrCodeForbidden)
	}
	rejectInvalidPreview("stage_doc_batch", chunk(item))
	for _, field := range []string{"name_mask", "prefix"} {
		in := chunk(item)
		in[field] = "docs/reports"
		s.reject(t, s.harness, "stage_doc_batch", in, domain.ErrCodeValidationError)
	}
	for _, field := range []string{"uid", "expected_revision", "body"} {
		in := maps.Clone(item)
		delete(in, field)
		s.reject(t, s.harness, "stage_doc_batch", chunk(in), domain.ErrCodeValidationError)
	}
	invalid := maps.Clone(item)
	invalid["body"] = nil
	s.reject(t, s.harness, "stage_doc_batch", chunk(invalid), domain.ErrCodeValidationError)
	invalid = args{"uid": b.UID().String(), "expected_revision": b.Revision, "body": false}
	badDoc := s.reject(t, s.harness, "stage_doc_batch", chunk(item, invalid), domain.ErrCodeValidationError)
	if badDoc.Details["entity_uid"] != invalid["uid"] || badDoc.Details["index"] != float64(1) || badDoc.Details["hint"] == nil {
		t.Fatalf("expected the bad document and correction hint: %+v", badDoc)
	}
	dry := preview[app.DocBatchResult](t, s, "stage_doc_batch", chunk(item))
	s.reject(t, s.harness, "get_doc_batch", scope, domain.ErrCodeNotFound)
	events, stop := s.bus.Subscribe()
	first := stage(item)
	if !reflect.DeepEqual(first, dry) || len(first.Docs) != 1 || first.Status != fsrepo.DocBatchStaged ||
		first.Docs[0].BodySHA256 != markdown.ComputeRevision([]byte("PrivateProposal\nADR-991")) {
		t.Fatalf("first chunk: %+v", first)
	}
	select {
	case ev := <-events:
		t.Fatalf("staging published an event: %+v", ev)
	default:
	}
	stop()
	s = s.rebuild(t)
	s.unchanged(t, func() {
		if !reflect.DeepEqual(first, get()) || !reflect.DeepEqual(first, stage(item)) {
			t.Fatal("lost chunk or duplicate after restart")
		}
		for _, card := range []sqlite.EntityDetail{s.entity(t, uid), getJSON[sqlite.EntityDetail](t, s, "entities/"+uid)} {
			if card.Revision != a.Revision || card.BodyMD != a.Body || len(card.OutgoingLinks) != 0 || len(card.LinkOccurrences) != 0 {
				t.Fatalf("unpublished content in entity: %+v", card)
			}
		}
		history := readHistory[app.DocVersionList](t, s, "list_doc_versions", args{"uid": uid},
			"projects/demo/doc-versions?uid="+url.QueryEscape(uid))
		if history.Total != 1 || history.Versions[0].Revision != a.Revision {
			t.Fatal(history)
		}
		if got := getJSON[struct {
			Results []sqlite.SearchResult `json:"results"`
		}](t, s, "search?q=PrivateProposal&project=demo"); len(got.Results) != 0 {
			t.Fatal("proposal leaked into search")
		}
	})
	second := args{"uid": b.UID().String(), "expected_revision": b.Revision, "body": ""}
	replacement := maps.Clone(item)
	replacement["body"] = "edited"
	s.reject(t, s.harness, "stage_doc_batch", chunk(second, replacement), domain.ErrCodeConflict)
	if !reflect.DeepEqual(first, get()) {
		t.Fatal("partially applied conflicting chunk")
	}
	both := stage(second)
	if both.Revision == first.Revision || len(both.Docs) != 2 || both.Docs[0] != first.Docs[0] || both.Docs[1].BodySHA256 != markdown.ComputeRevision(nil) {
		t.Fatal(both)
	}
	replacement["expected_proposal_revision"] = first.Docs[0].ProposalRevision
	updated := stage(replacement)
	if updated.Revision == both.Revision || updated.Docs[0].ProposalRevision == both.Docs[0].ProposalRevision {
		t.Fatal("correction reused the old plan input")
	}
	s.unchanged(t, func() {
		if !reflect.DeepEqual(stage(replacement), updated) {
			t.Fatal("retry of a correction changed the proposal")
		}
	})
	compareHashes(t, before, treeHashes(t, s.repo.ProjectsDir()))
	live := callToolJSON[domain.Doc](t, s.harness, "append_doc", writeArgs("demo", "other-edit", args{
		"doc_id": a.ID, "expected_revision": a.Revision, "content": "external edit",
	}))
	replacement["expected_proposal_revision"] = updated.Docs[0].ProposalRevision
	s.reject(t, s.harness, "stage_doc_batch", chunk(replacement), domain.ErrCodeConflict)
	replacement["expected_revision"] = live.Revision
	delete(replacement, "expected_proposal_revision")
	s.reject(t, s.harness, "stage_doc_batch", chunk(replacement), domain.ErrCodeConflict)
	replacement["expected_proposal_revision"] = updated.Docs[0].ProposalRevision
	rebased := stage(replacement)
	if rebased.Revision == updated.Revision || rebased.Docs[0].ProposalRevision == updated.Docs[0].ProposalRevision ||
		rebased.Docs[0].ExpectedRevision != live.Revision || rebased.Docs[0].BodySHA256 != updated.Docs[0].BodySHA256 {
		t.Fatalf("base revision was not part of proposal identity: %+v", rebased)
	}
	before = treeHashes(t, s.repo.ProjectsDir())
	cancel := writeArgs("demo", "cancel", args{"batch_id": "reports", "expected_revision": updated.Revision})
	s.reject(t, s.harness, "cancel_doc_batch", cancel, domain.ErrCodeConflict)
	cancel["expected_revision"] = rebased.Revision
	rejectInvalidPreview("cancel_doc_batch", cancel)
	want := preview[app.DocBatchResult](t, s, "cancel_doc_batch", cancel)
	if got := callToolJSON[app.DocBatchResult](t, s.harness, "cancel_doc_batch", cancel); !reflect.DeepEqual(got, want) ||
		got.Status != fsrepo.DocBatchCanceled || len(got.Docs) != 0 {
		t.Fatal(got)
	}
	s = s.rebuild(t)
	s.unchanged(t, func() {
		retry := callToolJSON[app.DocBatchResult](t, s.harness, "cancel_doc_batch", cancel)
		if !reflect.DeepEqual(want, get()) || !reflect.DeepEqual(want, retry) {
			t.Fatal("cancel marker lost after restart")
		}
		callToolExpectDomainError(t, s.harness, "stage_doc_batch", chunk(second), domain.ErrCodePreconditionFailed)
	})
	compareHashes(t, before, treeHashes(t, s.repo.ProjectsDir()))
}
