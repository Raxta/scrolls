package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

func TestSourcePathBinding(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	const relative = "../../diagnostics.md#ожидание-при-проверке-доступа-к-звонку"
	const report = "[Метрики и поля\nжурнала](" + relative + ")"
	const base = "docs/probe/tickets/group-calls/GC-031.md"
	const guide = "### Ожидание при проверке доступа к звонку\n\nРезультат."
	doc := args{"doc_id": "docs/repro-guide", "title": "Инструкция", "source_path": "docs/probe/diagnostics.md", "body": guide}
	dry := preview[app.ImportBatchResult](t, s, "import_batch", writeArgs(active, "l07", args{"docs": []args{
		doc, {"doc_id": "docs/repro-report", "title": "Отчёт", "source_path": base, "body": report},
	}}))
	if dry.LinkSummary.Resolved != 1 || dry.LinkSummary.Unresolved != 0 {
		t.Fatal(dry.LinkSummary)
	}
	doc["body"] = guide + "\n\n[Назад](tickets/group-calls/GC-046.md#результат-и-проверка)"
	ticket := args{"title": "Отчёт", "body": "## Результат и проверка", "worklog": []args{
		{"timestamp": created, "actor": "tester", "run_id": "legacy", "body": report},
	}}
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "legacy", args{"docs": []args{doc}, "tickets": []args{ticket}}))
	uid := saved.Tickets[0].UID().String()
	guideUID := saved.Docs[0].UID().String()
	card := s.entity(t, uid)
	logBytes := func() []byte {
		data, err := s.repo.ReadFile(card.FilePath)
		check(t, err)
		_, log, ok := bytes.Cut(data, []byte("## Worklog\n"))
		if !ok || !bytes.Contains(log, []byte(report)) {
			t.Fatalf("missing original worklog: %q", data)
		}
		return log
	}
	before := logBytes()
	link := card.LinkOccurrences[0]
	if !link.Broken || link.Reason != "invalid_path" || link.Section != "worklog" || link.Raw != report || link.WorklogIndex != 0 {
		t.Fatal(link)
	}
	for _, part := range []string{uid, "import_batch.bindings", "source_path", "expected_revision", card.Revision} {
		if !strings.Contains(link.PathHint, part) {
			t.Fatal(link)
		}
	}
	page := callToolJSON[app.DiagnosticPage](t, s.agent, "list_broken_links", args{"project": active, "source_uid": uid})
	if len(page.Issues) != 1 || page.Issues[0].PathHint != link.PathHint || s.resolve(t, active, uid, relative)[0].PathHint != link.PathHint {
		t.Fatal(page)
	}
	for _, l := range s.resolve(t, active, uid, "/%2e%2e/outside", "//server/../x", "../bad%zz") {
		if l.Reason != "invalid_path" || strings.Contains(l.PathHint, "import_batch") {
			t.Fatal(l)
		}
	}
	t.Run("browser", func(t *testing.T) {
		if os.Getenv("SCROLLS_BROWSER") == "" {
			t.Skip("set SCROLLS_BROWSER to check link diagnostics")
		}
		cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", "source-paths.mjs"), s.server.URL, active, uid, card.Revision)
		out, err := cmd.CombinedOutput()
		t.Log(string(out))
		check(t, err)
	})
	binding := args{"uid": uid, "source_path": base, "expected_revision": strings.Repeat("0", 64), "aliases": []string{"docs/probe/tickets/group-calls/GC-046.md"}}
	req := writeArgs(active, "bind", args{"bindings": []args{binding}, "expected_aliases_revision": saved.AliasesRevision})
	s.reject(t, s.harness, "import_batch", req, domain.ErrCodeConflict)
	binding["expected_revision"] = card.Revision
	plan := preview[app.ImportBatchResult](t, s, "import_batch", req)
	req["plan_id"] = plan.PlanID
	callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", req)
	verify := func() {
		if !bytes.Equal(before, logBytes()) {
			t.Fatal("binding changed Worklog bytes")
		}
		for from, to := range map[string]string{uid: guideUID, guideUID: uid} {
			item := s.entity(t, from)
			if len(item.LinkOccurrences) != 1 || item.LinkOccurrences[0].TargetUID != to || item.LinkOccurrences[0].Broken || item.LinkOccurrences[0].PathHint != "" ||
				len(item.IncomingLinks) != 1 || item.IncomingLinks[0].SourceUID != to {
				t.Fatalf("%s: %+v, incoming: %+v", from, item.LinkOccurrences, item.IncomingLinks)
			}
		}
		outside := s.resolve(t, active, uid, "../../../../../outside.md")[0]
		if outside.Reason != "invalid_path" || !strings.Contains(outside.PathHint, base) || strings.Contains(outside.PathHint, "import_batch") {
			t.Fatal(outside)
		}
	}
	verify()
	s = s.rebuild(t)
	verify()
}

func TestWorkspaceEscapeHint(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	const raw = "docs/../../outside.md"
	ticket := args{"title": "Workspace", "worklog": []args{
		{"timestamp": created, "actor": "tester", "run_id": "legacy", "body": "`" + raw + "` " + raw},
	}}
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "workspace", args{"tickets": []args{ticket}}))
	uid := saved.Tickets[0].UID().String()
	verify := func() {
		card := s.entity(t, uid)
		page := callToolJSON[app.DiagnosticPage](t, s.agent, "list_broken_links", args{"project": active, "source_uid": uid})
		got := callToolJSON[app.ResolveLinksResult](t, s.agent, "resolve_links", args{"project": active, "source_uid": uid, "links": []args{
			{"raw": raw, "kind": "inline_path"}, {"raw": raw, "kind": "workspace_path"},
		}})
		if len(card.LinkOccurrences) != 2 || len(page.Issues) != 2 || len(got.Results) != 2 {
			t.Fatal(card.LinkOccurrences, page.Issues, got.Results)
		}
		for i, link := range got.Results {
			if link.Reason != "invalid_path" || !strings.Contains(link.PathHint, "leaves the repository root") ||
				strings.Contains(link.PathHint, "import_batch") || link.PathHint != card.LinkOccurrences[i].PathHint ||
				link.Kind != card.LinkOccurrences[i].Kind || link.PathHint != page.Issues[i].PathHint {
				t.Fatal(link, card.LinkOccurrences[i], page.Issues[i])
			}
		}
	}
	verify()
	callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "workspace-bind", args{"bindings": []args{
		{"uid": uid, "expected_revision": saved.Tickets[0].Revision, "source_path": "docs/group/ticket.md"},
	}}))
	verify()
}

func TestExtensionlessViewPaths(t *testing.T) {
	s := startStand(t, t.TempDir())
	ws := t.TempDir()
	p := s.project(t, active, ws)
	const stem = "docs/validation/ext-068/direct"
	const csv = stem + ".csv"
	const py = stem + ".py"
	put(t, ws, csv, []byte("col\nvalue"))
	put(t, ws, py, []byte("print(1)"))
	out := s.collect(t, batchArgs(p, artifacts.BatchItem{Path: csv}, artifacts.BatchItem{Path: py}))
	if out.CopiedCount != 2 {
		t.Fatal(out)
	}
	var ids []string
	for _, file := range out.Groups[0].Items {
		ids = append(ids, active+":artifact:"+file.ArtifactID)
	}
	verify := func(view string) {
		links := s.resolve(t, active, "", csv, py, stem, strings.ReplaceAll(csv, "/", `\`))
		if links[0].TargetUID != ids[0] || links[1].TargetUID != ids[1] || links[3].TargetUID != ids[0] || ids[0] == ids[1] {
			t.Fatal(links)
		}
		l := links[2]
		if view == "" {
			if l.Reason != "ambiguous_target" || len(l.Candidates) != 2 || !slices.Contains(l.Candidates, ids[0]) || !slices.Contains(l.Candidates, ids[1]) {
				t.Fatal(l)
			}
		} else if l.CanonicalURI != view || l.Broken || l.ResolvedBy != "alias" {
			t.Fatal(l)
		}
	}
	verify("")
	s = s.rebuild(t)
	verify("")
	const uri = "scrolls://projects/" + active + "/views/direct"
	callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", writeArgs(active, "view", args{
		"expected_revision": "", "views": []fsrepo.View{{ViewID: "direct", Kind: "gallery", UIDs: ids}},
		"aliases": []app.AliasChange{{Raw: stem, ViewURI: uri}},
	}))
	verify(uri)
	s = s.rebuild(t)
	verify(uri)
}

func TestScopedTicketAlias(t *testing.T) {
	s := startStand(t, t.TempDir())
	const external = "EXT-027"
	for _, project := range []string{active, archive} {
		p := s.project(t, project, t.TempDir())
		saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(project, "scoped", args{
			"tickets": []args{history(external, project)},
			"docs": []args{
				{"title": "Local", "doc_id": "docs/local", "external_source": project, "external_id": "local", "body": external},
				{"title": "Legacy", "doc_id": "docs/legacy", "external_source": active, "external_id": "legacy", "body": external},
				{"title": "Pointer", "doc_id": "docs/decisions/android-client", "source_path": "docs/decisions/android-client.md"},
			},
			"adrs": []args{{"title": "Android"}},
		}))
		s.reject(t, s.harness, "register_aliases", writeArgs(project, "occupied", args{
			"expected_revision": "", "aliases": []app.AliasChange{{Raw: "docs/decisions/android-client.md", TargetUID: saved.ADRs[0].UID().String()}},
		}), domain.ErrCodeConflict)
		if project == archive {
			callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(project, "close", args{"status": "archived", "expected_revision": p.Revision}))
		}
	}
	other := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "second", args{"tickets": []args{history(external, "second"), {"title": "Unrelated"}}}))
	target := other.Tickets[0].UID().String()
	if l := s.resolve(t, active, "", external)[0]; l.Reason != "ambiguous_target" || len(l.Candidates) != 2 {
		t.Fatal(l)
	}
	s.reject(t, s.harness, "register_aliases", writeArgs(active, "unrelated", args{
		"expected_revision": "", "aliases": []app.AliasChange{{Raw: external, TargetUID: other.Tickets[1].UID().String()}},
	}), domain.ErrCodeConflict)
	callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", writeArgs(active, "scope", args{
		"expected_revision": "", "aliases": []app.AliasChange{{Raw: external, ScopeSource: "*", TargetUID: target}},
	}))
	verify := func() {
		if l := s.resolve(t, active, "", external)[0]; l.ResolvedBy != "alias" || l.TargetUID != target {
			t.Fatal(l)
		}
		for project, number := range map[string]string{active: "APP-001", archive: "OLD-001"} {
			card := s.entity(t, project+":doc:docs/local")
			if len(card.LinkOccurrences) != 1 || card.LinkOccurrences[0].ResolvedBy != "external_id" || card.LinkOccurrences[0].TargetUID != project+":ticket:"+number {
				t.Fatal(card.LinkOccurrences)
			}
		}
		legacy := s.entity(t, archive+":doc:docs/legacy")
		if len(legacy.LinkOccurrences) != 0 || len(legacy.OutgoingLinks) != 0 {
			t.Fatal(legacy.LinkOccurrences, legacy.OutgoingLinks)
		}
	}
	verify()
	s = s.rebuild(t)
	verify()
}
