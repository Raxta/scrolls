package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

const reportCount = 100

type reportFixture struct {
	uid, id, original, base, proposed string
	raw                               []byte
	file                              domain.ArtifactMeta
}

func seedReports(t *testing.T, s *stand, ws string) []reportFixture {
	t.Helper()
	s.project(t, "demo", ws)
	id := func(i int) string { return fmt.Sprintf("docs/validation/ext-067/run-%03d/report", i+1) }
	docs := make([]args, reportCount)
	for i := range docs {
		body := fmt.Sprintf("## Results\nPASS %03d\n## Limits\nStaging only. [Next](scrolls://projects/demo/%s#results)", i+1, id((i+1)%reportCount))
		if i == 1 {
			body += "\n## Duplicate\nStaleCheck duplicates PASS 002."
		}
		docs[i] = args{"doc_id": id(i), "status": "active", "title": fmt.Sprintf("Validation report %03d", i+1), "body": body}
	}
	imported := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs("demo", "seed", args{"docs": docs}))
	if imported.CreatedCount != reportCount {
		t.Fatalf("created %d documents", imported.CreatedCount)
	}
	pages := make([]reportFixture, reportCount)
	var groups []app.ArtifactBatchGroup
	for i := range pages {
		doc, raw, err := s.repo.ReadDoc("demo", id(i))
		check(t, err)
		uid := doc.UID().String()
		body, _, _ := strings.Cut(doc.Body, "\n## Duplicate")
		if i < reportCount-1 {
			body += "\nMergedCheck OK"
		}
		pages[i] = reportFixture{uid: uid, id: id(i), raw: raw, original: doc.Body, base: doc.Body, proposed: body}
		path := id(i) + ".txt"
		put(t, ws, path, []byte(doc.Body))
		groups = append(groups, app.ArtifactBatchGroup{EntityUID: uid, ExpectedRevision: doc.Revision, Items: []artifacts.BatchItem{{Path: path, Required: true}}})
	}
	files := s.collect(t, writeArgs("demo", "evidence", args{"mode": "copy", "groups": groups}))
	if !files.Complete || files.CopiedCount != reportCount {
		t.Fatalf("copied %d files, complete=%v", files.CopiedCount, files.Complete)
	}
	for i, p := range pages {
		card := s.entity(t, p.uid)
		if card.Revision != markdown.ComputeRevision(p.raw) || len(card.Artifacts) != 1 ||
			card.Artifacts[0].CanonicalEntityUID() != p.uid || card.Artifacts[0].SHA256 != markdown.ComputeRevision([]byte(p.original)) {
			t.Fatalf("invalid baseline for %s: %+v", p.uid, card)
		}
		pages[i].file = card.Artifacts[0]
	}
	return pages
}

func reportEvidence(t *testing.T, name string, data any) {
	t.Helper()
	if dir := os.Getenv("SCROLLS_REPORT_EVIDENCE"); dir != "" {
		check(t, os.MkdirAll(dir, 0755))
		b, err := json.MarshalIndent(data, "", "  ")
		check(t, err)
		check(t, os.WriteFile(filepath.Join(dir, name+".json"), append(b, '\n'), 0644))
	}
}

func reportSizes(t *testing.T, s *stand, phase string) {
	t.Helper()
	for _, dir := range []string{"projects/demo/docs", "projects/demo/_versions", "_proposals", "_artifacts", "_audit"} {
		var size int64
		files := 0
		check(t, filepath.WalkDir(filepath.Join(s.repo.DataDir(), dir), func(_ string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			size += info.Size()
			files++
			return nil
		}))
		t.Logf("%s %s: %d files, %d bytes", phase, dir, files, size)
	}
}

func checkReports(t *testing.T, s *stand, pages []reportFixture, pub, undo app.DocPublication) {
	t.Helper()
	if len(pub.Docs) != reportCount-1 {
		t.Fatalf("publication changed %d pages", len(pub.Docs))
	}
	events, err := s.db.ListAuditEvents(t.Context(), sqlite.ListAuditOptions{Project: "demo", Action: string(domain.ActionPublishDocBatch), Ascending: true})
	check(t, err)
	receipts := []app.DocPublication{pub}
	source := ""
	if len(undo.Docs) > 0 {
		receipts = append(receipts, undo)
		if len(undo.Docs) > 1 {
			source = pub.OperationID
		}
	}
	if len(events) != len(receipts) {
		t.Fatalf("expected %d audit events, got %d", len(receipts), len(events))
	}
	for i, event := range events {
		receipt := receipts[i]
		raw, err := json.Marshal(event.Details["docs"])
		check(t, err)
		var pairs []app.DocVersionPair
		check(t, json.Unmarshal(raw, &pairs))
		if event.Details["operation_id"] != receipt.OperationID || event.Actor != receipt.Actor || event.RunID != receipt.RunID || !slices.Equal(pairs, receipt.Docs) {
			t.Fatalf("audit mismatch: %s", receipt.OperationID)
		}
	}
	versions := 0
	for i, p := range pages {
		body, rev := p.original, markdown.ComputeRevision(p.raw)
		var pairs []app.DocVersionPair
		if i < len(pub.Docs) {
			pairs = append(pairs, pub.Docs[i])
			body, rev = p.proposed, pub.Docs[i].Revision
		}
		if i < len(undo.Docs) {
			r := undo.Docs[i]
			if r.SourceVersionID != pub.Docs[i].PreviousVersionID || r.PreviousVersionID != pub.Docs[i].VersionID ||
				r.VersionID == r.SourceVersionID || r.SourceOperationID != source {
				t.Fatalf("bad restoration source: %+v", r)
			}
			pairs = append(pairs, r)
			body, rev = p.base, r.Revision
		}
		card := s.entity(t, p.uid)
		next := pages[(i+1)%reportCount]
		if card.UID != p.uid || card.FilePath != "projects/demo/"+p.id+".md" || card.Revision != rev ||
			card.BodyMD != body || len(card.Artifacts) != 1 || !reflect.DeepEqual(card.Artifacts[0], p.file) ||
			len(card.LinkOccurrences) != 1 || card.LinkOccurrences[0].Broken || card.LinkOccurrences[0].Fragment != "results" ||
			card.LinkOccurrences[0].TargetUID != next.uid || card.LinkOccurrences[0].CanonicalURI != "scrolls://projects/demo/"+next.id {
			t.Fatalf("unexpected report: %+v", card)
		}
		blob, err := s.vault.ResolveBlobPath(p.file.BlobPath)
		check(t, err)
		raw, err := os.ReadFile(blob)
		check(t, err)
		if string(raw) != p.original {
			t.Fatalf("evidence changed: %s", p.uid)
		}
		h := callToolJSON[app.DocVersionList](t, s.agent, "list_doc_versions", args{"uid": p.uid})
		want := 1 + len(pairs)
		if p.original != p.base {
			want++
		}
		if h.Total != want || len(h.Versions) != want || h.Versions[0].Revision != rev {
			t.Fatalf("history for %s: %+v", p.uid, h)
		}
		versions += h.Total
		for j, v := range h.Versions {
			if v.UID != p.uid || v.Current != (j == 0) {
				t.Fatalf("wrong head: %+v", v)
			}
			if j < len(pairs) {
				pair := pairs[len(pairs)-j-1]
				prev := h.Versions[j+1]
				if pair.UID != p.uid || v.VersionID != pair.VersionID || v.Revision != pair.Revision ||
					v.PreviousVersionID != prev.VersionID || prev.VersionID != pair.PreviousVersionID || prev.Revision != pair.PreviousRevision ||
					v.DocRestoreSource != pair.DocRestoreSource || v.OperationID != receipts[len(pairs)-j-1].OperationID {
					t.Fatalf("receipt differs from history: %+v %+v", pair, v)
				}
			}
			detail := getJSON[app.DocVersionDetail](t, s, "projects/demo/doc-versions/"+v.VersionID+"?uid="+url.QueryEscape(p.uid))
			if detail.UID != p.uid || markdown.ComputeRevision([]byte(detail.Markdown)) != v.Revision ||
				j == want-1 && !bytes.Equal([]byte(detail.Markdown), p.raw) ||
				j == want-2 && p.original != p.base && detail.Doc.Body != p.base ||
				v.OperationID == pub.OperationID && detail.Doc.Body != p.proposed {
				t.Fatalf("lost snapshot: %+v", v)
			}
		}
	}
	checkReportSearch(t, s, "MergedCheck", pages[len(undo.Docs):len(pub.Docs)])
	if len(undo.Docs) > 1 {
		checkReportSearch(t, s, "StaleCheck", pages[1:2])
	} else {
		checkReportSearch(t, s, "StaleCheck", nil)
	}
	for _, rescan := range []bool{false, true} {
		report := callToolJSON[app.ProjectValidationReport](t, s.harness, "validate_project", args{
			"project": "demo", "rescan": rescan, "check_links": true, "check_artifact_links": true, "check_cross_project_links": true,
		})
		if !report.Valid || report.Total != 0 || report.TotalArtifacts != reportCount || len(report.SkippedChecks) != 0 || report.DirtyQueueCount != 0 {
			t.Fatalf("validation: %+v", report)
		}
		t.Logf("rescan=%v: valid, %d versions, %d artifacts, %d audit events", rescan, versions, report.TotalArtifacts, report.TotalAuditEvents)
	}
}

func checkReportSearch(t *testing.T, s *stand, q string, want []reportFixture) {
	t.Helper()
	hits := getJSON[struct{ Results []sqlite.SearchResult }](t, s, "search?q="+q+"&project=demo&limit=100").Results
	slices.SortFunc(hits, func(a, b sqlite.SearchResult) int { return strings.Compare(a.UID, b.UID) })
	if len(hits) != len(want) {
		t.Fatalf("search %s: got %d, want %d", q, len(hits), len(want))
	}
	for i, p := range want {
		if hits[i].UID != p.uid {
			t.Fatalf("wrong search result for %s: %s", q, hits[i].UID)
		}
	}
}

func checkReportRecovery(t *testing.T, root, mode string, pages []reportFixture, pub app.DocPublication) {
	t.Helper()
	repo, err := fsrepo.New(root)
	check(t, err)
	op := &fsrepo.DocOperation{
		Change:   fsrepo.DocVersionChange{Timestamp: time.Now().UTC(), Actor: "acceptance", RunID: mode, OperationID: mode, Action: domain.ActionPublishDocBatch},
		AuditUID: "demo:project:demo", AuditAction: string(domain.ActionPublishDocBatch),
	}
	files := make([]fsrepo.ImportFile, len(pages))
	for i, p := range pages {
		doc, before, err := repo.ReadDoc("demo", p.id)
		check(t, err)
		doc.Body, doc.UpdatedAt = "UncommittedCheck", op.Change.Timestamp
		after, err := markdown.FormatDoc(doc)
		check(t, err)
		files[i] = fsrepo.ImportFile{UID: doc.UID(), Path: "projects/demo/" + p.id + ".md", Original: before, Data: after}
	}
	half := len(files) / 2
	if mode == "snapshot" {
		// Occupy the next snapshot path without changing any registered snapshot.
		f := files[half]
		plan, err := repo.PlanDocVersion(f.UID, f.Original, f.Data, op.Change)
		check(t, err)
		blocked, err := repo.ResolvePath("projects/demo/_versions/" + f.UID.LocalID + ".history/" + plan.Version.VersionID + ".snapshot")
		check(t, err)
		check(t, os.Mkdir(blocked, 0755))
		err = repo.ApplyDocChanges(files, op, func() error {
			t.Fatal("snapshot failure reached commit")
			return nil
		})
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) || pathErr.Path != blocked || len(op.Plans) != half {
			t.Fatalf("expected failure preparing snapshot %d: %v", half+1, err)
		}
		check(t, os.Remove(blocked))
	} else {
		func() {
			defer func() {
				if got := recover(); got != "interrupted" {
					t.Fatalf("expected interruption before audit, got %v", got)
				}
			}()
			err := repo.ApplyDocChanges(files, op, func() error {
				// Recreate the point after all manifests and half of the live
				// files were installed, before writing the audit receipt.
				for _, f := range files[half:] {
					check(t, repo.WriteFileAtomic(f.Path, f.Original))
				}
				panic("interrupted")
			})
			t.Fatalf("unexpected return from publication: %v", err)
		}()
	}
	pending, err := repo.Exists(fsrepo.PendingDocPath("demo"))
	check(t, err)
	if pending != (mode == "mid-install") {
		t.Fatalf("unexpected journal before restart: %v", pending)
	}
	for i, f := range files {
		raw, err := repo.ReadFile(f.Path)
		check(t, err)
		want := f.Original
		if pending && i < half {
			want = f.Data
		}
		if !bytes.Equal(raw, want) {
			t.Fatalf("unexpected bytes before restart: %s", f.UID)
		}
	}
	t.Logf("before restart: %d prepared snapshots, pending=%v", len(op.Plans), pending)
	recovered := startStand(t, root)
	reindex, err := recovered.idx.FullReindex(t.Context())
	check(t, err)
	if left, err := repo.Exists(fsrepo.PendingDocPath("demo")); err != nil || left || reindex.ValidationErrors != 0 {
		t.Fatalf("recovery incomplete: pending=%v, reindex=%+v, error=%v", left, reindex, err)
	}
	checkReportSearch(t, recovered, "UncommittedCheck", nil)
	checkReports(t, recovered, pages, pub, app.DocPublication{})
}

func TestDocBatch100Reports(t *testing.T) {
	start := time.Now()
	s := startStand(t, t.TempDir())
	ws := t.TempDir()
	pages := seedReports(t, s, ws)
	workspace := treeHashes(t, ws)
	before := treeHashes(t, s.repo.ProjectsDir())
	t.Logf("seeded %d reports in %v", len(pages), time.Since(start))
	input := args{"project": "demo", "batch_id": "reports"}
	stage := func(items []args) app.DocBatchResult {
		return callToolJSON[app.DocBatchResult](t, s.harness, "stage_doc_batch", writeArgs("demo", "stage", args{"batch_id": "reports", "docs": items}))
	}
	items := make([]args, len(pages))
	for i, p := range pages {
		items[i] = args{"uid": p.uid, "expected_revision": markdown.ComputeRevision(p.raw), "body": p.proposed}
	}
	items[0]["body"] = strings.Replace(pages[0].proposed, "PASS 001\n", "", 1)
	for end := 25; end <= len(items); end += 25 {
		batch := stage(items[end-25 : end])
		if len(batch.Docs) != end {
			t.Fatal("wrong chunk size")
		}
		if end == 50 {
			s = s.rebuild(t)
			got := callToolJSON[app.DocBatchResult](t, s.harness, "get_doc_batch", input)
			if !reflect.DeepEqual(got, batch) {
				t.Fatal("lost proposals on restart")
			}
		}
	}
	compareHashes(t, before, treeHashes(t, s.repo.ProjectsDir()))
	checkReportSearch(t, s, "MergedCheck", nil)
	reportSizes(t, s, "staged")
	plan := func() app.DocBatchPlan {
		return callToolJSON[app.DocBatchPlan](t, s.harness, "preview_doc_batch", input)
	}
	first := plan()
	if first.Ready || len(first.Docs) != reportCount || first.Docs[reportCount-1].State != "unchanged" {
		t.Fatal("unsafe preview")
	}
	s.unchanged(t, func() {
		for i, removed := range [][]string{{"PASS 001"}, {"## Duplicate", "StaleCheck duplicates PASS 002."}} {
			page := first.Docs[i]
			d := callToolJSON[app.DocBatchDiff](t, s.harness, "diff_doc_batch", args{
				"project": "demo", "batch_id": "reports", "batch_revision": first.BatchRevision, "uid": page.UID,
			})
			if !page.NeedsDecision || len(page.Sections) != 1 || page.Sections[0].Change != []string{"emptied", "removed"}[i] || d.HasMore || d.Removed != len(removed) || d.Added != 1 {
				t.Fatalf("missing removal: %+v %+v", page, d)
			}
			var lost, added []string
			for _, h := range d.Hunks {
				for _, line := range h.Lines {
					switch line.Kind {
					case "remove":
						lost = append(lost, line.Text)
					case "add":
						added = append(added, line.Text)
					}
				}
			}
			if !slices.Equal(lost, removed) || !slices.Equal(added, []string{"MergedCheck OK"}) {
				t.Fatalf("unexpected diff: %+v", d)
			}
			reportEvidence(t, fmt.Sprintf("diff-%03d", i+1), d)
		}
	})
	items[0]["body"], items[0]["expected_proposal_revision"] = pages[0].proposed, first.Docs[0].ProposalRevision
	stage(items[:1])
	remove := first.Docs[1]
	input["decisions"] = []app.DocBatchDecision{{UID: remove.UID, ExpectedRevision: remove.ExpectedRevision, BodySHA256: remove.BodySHA256, Reason: "Duplicate of PASS 002 in Results."}}
	reviewed := plan()
	if !reviewed.Ready || reviewed.Docs[0].Removed != 0 || reviewed.Docs[1].Decision == nil {
		t.Fatal("incorrect review")
	}
	publish := writeArgs("demo", "publish", maps.Clone(input))
	publish["operation_id"], publish["plan_id"] = "publish-reports", reviewed.PlanID
	s.reject(t, s.agent, "publish_doc_batch", publish, domain.ErrCodeForbidden)
	p := &pages[2]
	edit := callToolJSON[domain.Doc](t, s.agent, "append_doc", writeArgs("demo", "reviewer", args{
		"doc_id": p.id, "expected_revision": items[2]["expected_revision"], "content": "Retain this caveat.",
	}))
	if issue := s.reject(t, s.harness, "publish_doc_batch", publish, domain.ErrCodeConflict); issue.Details["entity_uid"] != p.uid || issue.Details["reason"] != "revision_mismatch" {
		t.Fatal(issue)
	}
	p.base, p.proposed = edit.Body, edit.Body+"\nMergedCheck OK"
	items[2] = args{"uid": p.uid, "expected_revision": edit.Revision, "expected_proposal_revision": reviewed.Docs[2].ProposalRevision, "body": p.proposed}
	stage(items[2:3])
	final := plan()
	if !final.Ready || final.PlanID == reviewed.PlanID {
		t.Fatal("stale plan")
	}
	reportEvidence(t, "plan", final)
	publish["plan_id"] = final.PlanID
	start = time.Now()
	// Discard the first reply. Reconnect with no SQLite state and use the same request.
	callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", publish)
	t.Logf("published in %v", time.Since(start))
	s = s.rebuild(t)
	pub := callToolJSON[app.DocPublication](t, s.harness, "get_doc_publication", args{"project": "demo", "operation_id": "publish-reports"})
	s.unchanged(t, func() {
		retry := callToolJSON[app.DocPublication](t, s.harness, "publish_doc_batch", publish)
		if !reflect.DeepEqual(pub, retry) || pub.PlanID != final.PlanID {
			t.Fatal("receipt changed")
		}
	})
	checkReports(t, s, pages, pub, app.DocPublication{})
	reportSizes(t, s, "published")
	if os.Getenv("SCROLLS_BROWSER") != "" {
		cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", "doc-reports.mjs"), s.server.URL, pub.Docs[1].UID)
		out, err := cmd.CombinedOutput()
		t.Log(string(out))
		check(t, err)
	}
	for _, mode := range []string{"snapshot", "mid-install", "single", "conflict", "undo"} {
		t.Run(mode, func(t *testing.T) {
			// Each scenario starts from the same canonical data without the SQLite cache.
			root := t.TempDir()
			for _, dir := range []string{fsrepo.DirProjects, fsrepo.DirArtifacts, fsrepo.DirAudit, fsrepo.DirProposals} {
				check(t, os.CopyFS(filepath.Join(root, dir), os.DirFS(filepath.Join(s.repo.DataDir(), dir))))
			}
			if mode == "snapshot" || mode == "mid-install" {
				checkReportRecovery(t, root, mode, pages, pub)
				return
			}
			branch := startStand(t, root)
			request := writeArgs("demo", mode, args{"batch_id": mode})
			n := len(pub.Docs)
			if mode == "single" {
				n = 1
				d := pub.Docs[0]
				request["uid"], request["version_id"], request["expected_revision"] = d.UID, d.PreviousVersionID, d.Revision
			} else {
				request["source_operation_id"] = pub.OperationID
			}
			if mode == "conflict" {
				d := pub.Docs[n-1]
				edit := callToolJSON[domain.Doc](t, branch.agent, "append_doc", writeArgs("demo", "later", args{
					"doc_id": pages[n-1].id, "expected_revision": d.Revision, "content": "Later change.",
				}))
				issue := branch.reject(t, branch.harness, "stage_doc_restore", request, domain.ErrCodeConflict)
				if issue.Details["entity_uid"] != d.UID || branch.entity(t, d.UID).Revision != edit.Revision {
					t.Fatal(issue)
				}
				return
			}
			restore := callToolJSON[app.DocBatchPlan](t, branch.harness, "stage_doc_restore", request)
			if !restore.Ready || len(restore.Docs) != n {
				t.Fatal("unexpected restore plan")
			}
			start := time.Now()
			undo := callToolJSON[app.DocPublication](t, branch.harness, "publish_doc_batch", writeArgs("demo", mode, args{
				"batch_id": mode, "plan_id": restore.PlanID, "operation_id": "restore-" + mode,
			}))
			t.Logf("restored %d in %v", len(undo.Docs), time.Since(start))
			if len(undo.Docs) != n {
				t.Fatal("incomplete undo")
			}
			branch = branch.rebuild(t)
			checkReports(t, branch, pages, pub, undo)
			if mode == "undo" {
				reportSizes(t, branch, "restored")
				reportEvidence(t, "undo", undo)
			}
		})
	}
	compareHashes(t, workspace, treeHashes(t, ws))
}
