package e2e

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/sqlite"
)

type fixFile struct {
	Path string `json:"rel_source"`
	Body string
}

type fixFixture struct {
	Project, Prefix, Ticket, ADR string
	Index                        string `json:"index_doc"`
	Owner                        string `json:"owner_uid"`
	Pointer, Gallery             args
	Attachments                  []fixFile
}

type fixCase struct {
	ID, Fixture string
	Request     struct {
		Name      string
		Arguments json.RawMessage
	}
}

func (c fixCase) params(t *testing.T, values map[string]string) args {
	t.Helper()
	raw := string(c.Request.Arguments)
	for key, value := range values {
		raw = strings.ReplaceAll(raw, "${"+key+"}", value)
	}
	if strings.Contains(raw, "${") {
		t.Fatalf("%s: incomplete parameters: %s", c.ID, raw)
	}
	var a args
	check(t, json.Unmarshal([]byte(raw), &a))
	return a
}

type fixStand struct {
	*stand
	values map[string]string
	files  map[string]domain.ArtifactMeta
}

func setupFixStand(t *testing.T, f fixFixture, archived bool) *fixStand {
	t.Helper()
	s := startStand(t, t.TempDir())
	ws := t.TempDir()
	p := callToolJSON[domain.Project](t, s.harness, "create_project", args{
		"id": f.Project, "prefix": f.Prefix, "workspace_root": ws, "title": "Demo", "actor": "acceptance", "run_id": "setup",
	})
	pointer, gallery := maps.Clone(f.Pointer), maps.Clone(f.Gallery)
	pointer["title"], gallery["title"] = "Android pointer", "Gallery"
	attachment := gallery["attachment"].(args)
	delete(gallery, "attachment")
	imported := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(p.ID, "seed", args{
		"tickets": []args{{"title": "Attachments"}},
		"adrs":    []args{{"title": "Android decision"}},
		"docs":    []args{{"doc_id": f.Index, "title": "Decisions"}, pointer, gallery},
	}))
	if imported.Tickets[0].ID != f.Ticket || imported.ADRs[0].ID != f.ADR || len(imported.Docs) != 3 {
		t.Fatal("fixture IDs do not match")
	}
	files := map[string]domain.ArtifactMeta{}
	collect := func(owner string, input []fixFile) {
		t.Helper()
		g := app.ArtifactBatchGroup{EntityUID: owner, ExpectedRevision: s.entity(t, owner).Revision}
		for _, file := range input {
			put(t, ws, file.Path, []byte(file.Body))
			g.Items = append(g.Items, artifacts.BatchItem{Path: file.Path, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(file.Body))), Required: true})
		}
		result := s.collect(t, writeArgs(p.ID, "files-"+owner, args{"mode": "copy", "groups": []app.ArtifactBatchGroup{g}}))
		if !result.Complete || result.CopiedCount != len(input) {
			t.Fatal(result)
		}
		for _, file := range s.entity(t, owner).Artifacts {
			files[file.RelSource] = file
			t.Logf("%s %s %s %s", owner, file.RelSource, file.ArtifactID, file.SHA256)
		}
		for _, item := range g.Items {
			f := files[item.Path]
			if f.SHA256 != item.SHA256 || f.CanonicalEntityUID() != owner || f.ArtifactID == "" {
				t.Fatal(f)
			}
		}
	}
	collect(f.Owner, f.Attachments)
	galleryUID := imported.Docs[2].UID().String()
	collect(galleryUID, []fixFile{{attachment["rel_source"].(string), attachment["body"].(string)}})
	if archived {
		p = callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(p.ID, "archive", args{"status": "archived", "expected_revision": p.Revision}))
	}
	return &fixStand{s, map[string]string{
		"registry_revision": callToolJSON[app.ListAliasesResult](t, s.harness, "list_aliases", args{"project": p.ID}).Revision,
		"pointer_revision":  s.entity(t, imported.Docs[1].UID().String()).Revision,
		"project_revision":  s.entity(t, p.UID().String()).Revision,
		"gallery_revision":  s.entity(t, galleryUID).Revision,
	}, files}
}

// The original acceptance suite uses some of the same IDs for different requests.
func TestScrollsFixesV1(t *testing.T) {
	var suite struct {
		Version  int
		Fixtures struct{ Active fixFixture }
		Cases    []fixCase
	}
	data, err := os.ReadFile("testdata/scrolls-fixes-v1.json")
	check(t, err)
	check(t, json.Unmarshal(data, &suite))
	if suite.Version != 1 || len(suite.Cases) != 19 {
		t.Fatal("unexpected fixture version or case count")
	}
	cases := map[string]fixCase{}
	for _, c := range suite.Cases {
		cases[c.ID] = c
	}
	for _, group := range []struct {
		name, ids string
	}{
		{"active", "L01 L02 L03 L04 L05 L06 L07 L08 D01 D02 D03 D04 D05 D06"},
		{"archived", "A01 A02 A03"},
		{"indexed", "V01 V02"},
	} {
		t.Run(group.name, func(t *testing.T) {
			s := setupFixStand(t, suite.Fixtures.Active, group.name == "archived")
			for _, id := range strings.Fields(group.ids) {
				c := cases[id]
				if c.Fixture != group.name {
					t.Fatalf("missing or misplaced case %s", id)
				}
				if group.name == "indexed" {
					continue
				}
				if !t.Run(id, func(t *testing.T) {
					// D06 can also be selected on its own with go test -run.
					if id == "D06" && s.values["pointer_sha256"] == "" {
						probe := cases["D02"]
						s.checkPlan(t, probe.ID, probe.Request.Name, probe.params(t, s.values))
					}
					a := c.params(t, s.values)
					tool := c.Request.Name
					if tool != "resolve_links" && a["dry_run"] != true {
						t.Fatalf("%s must be a preview", id)
					}
					switch tool {
					case "import_batch":
						summary := preview[app.ImportBatchResult](t, s.stand, tool, a).LinkSummary
						want := map[string]int{}
						switch id {
						case "L02":
							want["missing_target"] = 2
						case "L03":
							want["missing_fragment"] = 1
						case "L05":
							want["unresolved_hint"] = 1
						}
						resolved := map[string]int{"L02": 1, "L03": 2, "L04": 3, "L07": 1}
						if !maps.Equal(summary.ByReason, want) || summary.Resolved != resolved[id] {
							t.Fatal(summary)
						}
						t.Logf("%s: %+v", id, summary)
					case "resolve_links":
						s.unchanged(t, func() {
							result := callToolJSON[app.ResolveLinksResult](t, s.harness, tool, a)
							s.checkFiles(t, id, result.Results)
						})
					case "retire_docs":
						s.checkPlan(t, id, tool, a)
						if id == "D06" {
							s.applyAndUndo(t, a)
						}
					default:
						t.Fatalf("unexpected tool %s", tool)
					}
				}) {
					t.FailNow()
				}
			}
			switch group.name {
			case "archived":
				if card := s.entity(t, "demo:project:demo"); card.Status != "archived" || card.Revision != s.values["project_revision"] {
					t.Fatal("archive changed")
				}
			case "indexed":
				s.checkIndexed(t, cases)
			}
		})
	}
}

func (s *fixStand) checkFiles(t *testing.T, id string, links []sqlite.LinkOccurrence) {
	t.Helper()
	if len(links) != 4 {
		t.Fatal(links)
	}
	if id == "L06" {
		for i, state := range []string{"chat", "general"} {
			if links[i].TargetUID != s.files["docs/design/index.html"].UID().String() || links[i].Broken || links[i].Fragment != state {
				t.Fatal(links)
			}
		}
		if links[2].Reason != "invalid_path" || links[3].Reason != "missing_target" || !links[2].Broken || !links[3].Broken {
			t.Fatal(links)
		}
	} else {
		const stem = "docs/validation/ext-068/direct"
		csv, py := s.files[stem+".csv"].UID().String(), s.files[stem+".py"].UID().String()
		if links[0].TargetUID != csv || links[3].TargetUID != csv || links[1].TargetUID != py || csv == py || links[0].Broken || links[1].Broken || links[3].Broken ||
			links[2].Reason != "ambiguous_target" || len(links[2].Candidates) != 2 || !slices.Contains(links[2].Candidates, csv) || !slices.Contains(links[2].Candidates, py) {
			t.Fatal(links)
		}
	}
	t.Logf("%s: %+v", id, links)
}

func logFixResult(t *testing.T, id string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	check(t, err)
	t.Logf("%s %s", id, data)
}

func (s *fixStand) checkPlan(t *testing.T, id, tool string, a args) {
	t.Helper()
	if id == "D03" || id == "A03" {
		logFixResult(t, id, s.reject(t, s.harness, tool, a, domain.ErrCodeConflict))
		return
	}
	if id == "A01" {
		de := s.reject(t, s.harness, tool, a, domain.ErrCodePreconditionFailed)
		if de.Details["reason"] != "project_archived" {
			t.Fatal(de)
		}
		logFixResult(t, id, de)
		return
	}
	result := preview[app.RetireDocsResult](t, s.stand, tool, a)
	logFixResult(t, id, result)
	if id == "D01" {
		if len(result.Docs) != 2 || result.State != "blocked" {
			t.Fatal(result)
		}
		found := map[string]bool{}
		for _, doc := range result.Docs {
			found[doc.DocUID] = true
			if !slices.Contains(doc.Blockers, "missing_target") {
				t.Fatal(doc)
			}
		}
		if !found["demo:doc:docs/decisions/android-client"] || !found["demo:doc:docs/repro-gallery"] {
			t.Fatal(found)
		}
		return
	}
	if len(result.Docs) != 1 || result.PlanChecksum == "" {
		t.Fatal(result)
	}
	doc := result.Docs[0]
	switch id {
	case "D02", "A02":
		if !slices.Equal(doc.Blockers, []string{"unique_content"}) || doc.BodySHA256 == "" || doc.ReviewHint == "" || len(doc.Addresses) == 0 || doc.Incoming == nil {
			t.Fatal(doc)
		}
		s.values["pointer_sha256"] = doc.BodySHA256
		s.values["blocked_checksum"] = result.PlanChecksum
	case "D04", "D05":
		if len(doc.Artifacts) != 1 || slices.Contains(doc.Blockers, "missing_owner") != (id == "D04") {
			t.Fatal(doc)
		}
		file := doc.Artifacts[0]
		saved := s.files[file.RelSource]
		if file.ArtifactID != saved.ArtifactID || file.SHA256 != saved.SHA256 || file.SizeBytes != saved.SizeBytes || file.PreviousOwnerUID != saved.CanonicalEntityUID() ||
			id == "D05" && (file.NewOwnerUID != "demo:project:demo" || doc.State != "planned") {
			t.Fatal(file)
		}
	case "D06":
		if result.PlanChecksum == s.values["blocked_checksum"] || result.State != "planned" || result.Partial || doc.ContentReview == nil || doc.BodySHA256 != s.values["pointer_sha256"] {
			t.Fatal(result)
		}
		s.values["approved_checksum"] = result.PlanChecksum
	default:
		t.Fatal(id)
	}
}

func (s *fixStand) applyAndUndo(t *testing.T, a args) {
	t.Helper()
	delete(a, "dry_run")
	a["expected_plan_checksum"] = s.values["approved_checksum"]
	done := callToolJSON[app.RetireDocsResult](t, s.harness, "retire_docs", a)
	if done.State != "applied" {
		t.Fatal(done)
	}
	s.stand = s.rebuild(t)
	doc := done.Docs[0]
	snapshot := callToolJSON[domain.Doc](t, s.harness, "get_retired_doc", args{"operation_id": done.OperationID})
	if snapshot.UID().String() != doc.DocUID || snapshot.Revision != doc.ExpectedRevision || fmt.Sprintf("%x", sha256.Sum256([]byte(snapshot.Body))) != doc.BodySHA256 {
		t.Fatal(snapshot)
	}
	checkBookmark := func(expected string) {
		card := s.entity(t, doc.OldURI)
		if card.UID != expected {
			t.Fatal(card.UID)
		}
		if os.Getenv("SCROLLS_BROWSER") != "" {
			cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", "retired-bookmark.mjs"), s.server.URL, doc.DocUID, doc.OldURI, expected, card.Title)
			out, err := cmd.CombinedOutput()
			t.Log(string(out))
			check(t, err)
		}
	}
	checkBookmark(doc.TargetUID)
	undo := writeArgs("demo", "undo", args{"operation_id": done.OperationID})
	restored := callToolJSON[app.RollbackRetiredDocsResult](t, s.harness, "rollback_retired_docs", undo)
	logFixResult(t, "rollback", restored)
	if restored.State != "rolled_back" || restored.Documents[doc.DocUID] != doc.ExpectedRevision {
		t.Fatal(restored)
	}
	checkBookmark(doc.DocUID)
}

func (s *fixStand) checkIndexed(t *testing.T, cases map[string]fixCase) {
	var docs []any
	for _, id := range []string{"L01", "L02", "L03", "L04", "L05"} {
		a := cases[id].params(t, s.values)
		docs = append(docs, a["docs"].([]any)...)
	}
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs("demo", "save", args{"docs": docs}))
	if len(saved.Docs) != 5 {
		t.Fatal(saved.Docs)
	}
	for i, d := range saved.Docs {
		if d.Body != docs[i].(args)["body"] {
			t.Fatalf("%s: stored body changed", d.ID)
		}
	}
	verify := func(errors int) {
		t.Helper()
		s.unchanged(t, func() {
			expected := map[string]int{}
			if errors > 0 {
				expected["demo:ticket:TST-998"] = 1
				expected["demo:ticket:TST-999"] = errors - 2
				expected["demo:doc:docs/check-l03"] = 1
			}
			fromCards := map[fixIssue]int{}
			for _, d := range saved.Docs {
				card := s.entity(t, d.UID().String())
				reply, err := s.harness.ReadResource(t.Context(), &sdkmcp.ReadResourceParams{URI: "scrolls://projects/demo/" + d.ID})
				check(t, err)
				if len(reply.Contents) != 1 {
					t.Fatal(reply)
				}
				var resource sqlite.EntityDetail
				check(t, json.Unmarshal([]byte(reply.Contents[0].Text), &resource))
				if card.UID != resource.UID || card.Revision == "" || card.Revision != resource.Revision || !reflect.DeepEqual(resource.LinkOccurrences, card.LinkOccurrences) {
					t.Fatal(card, resource)
				}
				if d.ID == "docs/check-l02" && (len(card.LinkOccurrences) == 0 || card.LinkOccurrences[0].TargetUID != "demo:ticket:TST-001" || card.LinkOccurrences[0].Broken) {
					t.Fatal(card)
				}
				if (d.ID == "docs/check-l01" || d.ID == "docs/check-l05") && len(card.OutgoingLinks) != 0 {
					t.Fatal(card)
				}
				for _, link := range card.LinkOccurrences {
					if !link.Broken {
						continue
					}
					issue := fixIssue{card.UID, link.TargetUID, link.TargetType, link.Fragment, link.Reason, link.Raw, link.Line, link.Column}
					lines := strings.Split(card.BodyMD, "\n")
					if issue.line < 1 || issue.line > len(lines) || issue.col < 1 || link.Severity != "error" ||
						!(d.ID == "docs/check-l02" && link.Reason == "missing_target" && link.TargetType == "ticket" ||
							d.ID == "docs/check-l03" && link.Reason == "missing_fragment" && link.TargetType == "doc" && link.Fragment == "test-a03") {
						t.Fatal(issue)
					}
					line := []rune(lines[issue.line-1])
					if issue.col > len(line) || !strings.HasPrefix(string(line[issue.col-1:]), issue.raw) {
						t.Fatalf("wrong source position: %+v", issue)
					}
					fromCards[issue]++
				}
			}
			for _, id := range []string{"V01", "V02"} {
				t.Run(id, func(t *testing.T) {
					got, counts := s.issuePages(t, cases[id], errors)
					if !maps.Equal(got, fromCards) || !maps.Equal(counts, expected) {
						t.Fatalf("%s: %v vs %v, targets %v", id, got, fromCards, counts)
					}
				})
			}
		})
	}
	verify(3)
	change := func(doc domain.Doc, body string) domain.Doc {
		return callToolJSON[domain.Doc](t, s.harness, "replace_doc_body", writeArgs("demo", "repair", args{"doc_id": doc.ID, "expected_revision": doc.Revision, "body": body}))
	}
	// A repeated target on another line adds an occurrence, not a unique target.
	second := change(*saved.Docs[1], saved.Docs[1].Body+"\n\nTST-999")
	verify(4)
	change(second, strings.NewReplacer("TST-998", "TST-001", "TST-999", "TST-001").Replace(second.Body))
	change(*saved.Docs[2], saved.Docs[2].Body+"\n\n## test-a03")
	verify(0)
}

type fixIssue struct {
	source, target, kind, fragment, reason, raw string
	line, col                                   int
}

func (s *fixStand) issuePages(t *testing.T, c fixCase, errors int) (map[fixIssue]int, map[string]int) {
	t.Helper()
	a := c.params(t, s.values)
	occurrences := map[fixIssue]int{}
	targets := map[string]int{}
	var totals app.DiagnosticPage
	seen := 0
	for n := 1; ; n++ {
		var page app.DiagnosticPage
		switch c.Request.Name {
		case "validate_project":
			report := callToolJSON[app.ProjectValidationReport](t, s.harness, c.Request.Name, a)
			if report.Valid != (errors == 0) || !report.RescannedDisk || len(report.SkippedChecks) > 0 {
				t.Fatal(report)
			}
			page = report.DiagnosticPage
		case "list_broken_links":
			page = callToolJSON[app.DiagnosticPage](t, s.harness, c.Request.Name, a)
			if page.Total != errors || page.Occurrences != errors || page.Sources != min(2, errors) || page.UniqueTargets != min(3, errors) {
				t.Fatal(page)
			}
		default:
			t.Fatal(c.Request.Name)
		}
		summary := page
		summary.Issues, summary.NextCursor, summary.Truncated = nil, "", false
		if n == 1 {
			totals = summary
		}
		if !reflect.DeepEqual(summary, totals) || page.Errors != errors || len(page.Issues) != min(2, page.Total-seen) {
			t.Fatalf("%s page %d: %+v", c.ID, n, page)
		}
		seen += len(page.Issues)
		for _, issue := range page.Issues {
			if issue.Severity != "error" {
				continue
			}
			if !issue.Broken || issue.Code != issue.Reason {
				t.Fatal(issue)
			}
			uid, err := domain.ParseEntityUID(issue.TargetUID)
			check(t, err)
			occurrences[fixIssue{issue.SourceUID, issue.TargetUID, string(uid.Type), issue.Fragment, issue.Reason, issue.RawText, issue.Line, issue.Column}]++
			targets[issue.TargetUID]++
		}
		if !page.Truncated {
			if seen != page.Total || page.NextCursor != "" {
				t.Fatal(page)
			}
			t.Logf("%s %s: %d pages, %d errors, %d distinct error targets, %d warnings, %d info", c.ID, c.Request.Name, n, errors, len(targets), page.Warnings, page.Info)
			return occurrences, targets
		}
		if seen >= page.Total || page.NextCursor == "" || page.NextCursor == a["cursor"] {
			t.Fatalf("invalid cursor: %+v", page)
		}
		a["cursor"] = page.NextCursor
	}
}
