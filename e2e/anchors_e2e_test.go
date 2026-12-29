package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

// Exercise the same targets via MCP and the embedded Web UI on a temporary server.
func TestMarkdownTargets(t *testing.T) {
	s := startStand(t, t.TempDir())
	ws := t.TempDir()
	callToolJSON[domain.Project](t, s.harness, "create_project", args{
		"id": "demo", "prefix": "TST", "title": "Demo", "workspace_root": ws, "actor": "acceptance", "run_id": "setup",
	})
	const anchors = `[A01](#test-a01) [A02](#test-a02) [Нет](#test-a03)

<a name="test-a01"></a>

<a id="test-a02"></a>

~~~html
<a id="test-a03"></a>
~~~

<script>window.unsafe = true</script> <a id="unsafe" onclick="window.unsafe = true"></a>`
	const headings = "## Проверка\n\n## Проверка\n\n[Повтор](#проверка-1) [Кодировка](#%D0%BF%D1%80%D0%BE%D0%B2%D0%B5%D1%80%D0%BA%D0%B0)" +
		"\n\n## Раздел — `get_entity`!\n\n[Код](#раздел-getentity)"
	const file = "docs/design/index.html"
	gap := strings.Repeat("Paragraph.\n\n", 32)
	collisions := "[Heading first](#раздел) [Anchor first](#other)\n\n" +
		gap + "## Раздел\n\n<a id=\"other\"></a>\n\n" +
		gap + "<a id=\"раздел\"></a>\n\n## Other"
	body := headings + "\n\n[Chat](/" + file + "#chat) [General](/" + file + "#general)"
	a := writeArgs("demo", "targets", args{
		"docs": []args{
			{"doc_id": "docs/check-l03", "title": "L03", "body": anchors},
			{"doc_id": "docs/check-l04", "title": "L04", "body": headings},
			{"doc_id": "docs/collisions", "title": "Collisions", "body": collisions},
		},
		"tickets": []args{{"title": "Ticket", "body": body}},
		"adrs":    []args{{"title": "Decision", "body": headings}},
		"epics":   []args{{"title": "Epic", "body": goal + "\n\n" + headings}},
	})
	plan := preview[app.ImportBatchResult](t, s, "import_batch", a)
	if plan.LinkSummary.ByReason["missing_fragment"] != 1 {
		t.Fatalf("preview: %+v", plan.LinkSummary)
	}
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
	put(t, ws, file, []byte("<!doctype html><title>Demo</title><script>window.unsafe = true</script>"))
	files := callToolJSON[app.CollectTicketArtifactsResult](t, s.harness, "collect_ticket_artifacts", writeArgs("demo", "html", args{
		"ticket_id": "TST-001", "expected_revision": saved.Tickets[0].Revision, "mode": "copy", "items": []args{{"path": file}},
	}))
	html := files.Artifacts[0]
	_, err := s.idx.FullReindex(t.Context())
	check(t, err)
	logJSON := func(name string, value any) {
		data, err := json.Marshal(value)
		check(t, err)
		t.Logf("%s: %s", name, data)
	}
	const doc = "demo:doc:docs/check-l03"
	const ticket = "demo:ticket:TST-001"
	const collisionDoc = "demo:doc:docs/collisions"
	matches := s.entity(t, collisionDoc).LinkOccurrences
	logJSON("Collisions get_entity.link_occurrences", matches)
	for i, id := range []string{"раздел", "other"} {
		if len(matches) != 2 || matches[i].Broken || matches[i].Fragment != id || matches[i].TargetUID != collisionDoc {
			t.Fatal(matches)
		}
	}
	links := s.entity(t, doc).LinkOccurrences
	logJSON("L03 get_entity.link_occurrences", links)
	if len(links) != 3 {
		t.Fatal(links)
	}
	for i, id := range []string{"test-a01", "test-a02", "test-a03"} {
		l := links[i]
		if l.TargetUID != doc || l.Fragment != id || l.Broken != (i == 2) || i == 2 && l.Reason != "missing_fragment" {
			t.Fatal(l)
		}
	}
	for _, uid := range []string{"demo:doc:docs/check-l04", ticket, "demo:adr:ADR-001", "demo:epic:EPIC-001"} {
		links := s.entity(t, uid).LinkOccurrences
		logJSON("L04 "+uid+" get_entity.link_occurrences", links)
		for i, id := range []string{"проверка-1", "проверка", "раздел-getentity"} {
			if len(links) <= i || links[i].Broken || links[i].Fragment != id || links[i].TargetUID != uid {
				t.Fatalf("%s: %+v", uid, links)
			}
		}
	}
	resolve := func() app.ResolveLinksResult {
		return callToolJSON[app.ResolveLinksResult](t, s.agent, "resolve_links", args{
			"project": "demo", "source_uid": ticket, "links": []args{
				{"raw": file + "#chat", "kind": "workspace_path"},
				{"raw": file + "#general", "kind": "workspace_path"},
				{"raw": "../../../../outside.md", "kind": "markdown_link"},
				{"raw": "scrolls://projects/demo/adr/ADR-999"},
				{"raw": "scrolls://projects/demo/docs/check-l04#%25D0%25BF"},
			},
		})
	}
	got := resolve()
	logJSON("L06 resolve_links + double encoding", got)
	if len(got.Results) != 5 || got.Results[2].Reason != "invalid_path" || got.Results[3].Reason != "missing_target" ||
		got.Results[4].Reason != "missing_fragment" || got.Results[4].Fragment != "%D0%BF" {
		t.Fatal(got)
	}
	for i, state := range []string{"chat", "general"} {
		if l := got.Results[i]; l.Broken || l.TargetUID != html.UID().String() || l.Fragment != state {
			t.Fatal(l)
		}
	}
	t.Run("browser", func(t *testing.T) {
		if os.Getenv("SCROLLS_BROWSER") == "" {
			t.Skip("set SCROLLS_BROWSER to run browser navigation")
		}
		cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", "anchors.mjs"), s.server.URL, html.UID().String())
		out, err := cmd.CombinedOutput()
		t.Log(string(out))
		check(t, err)
	})
	check(t, os.Remove(filepath.Join(s.repo.DataDir(), html.BlobPath)))
	_, err = s.idx.FullReindex(t.Context())
	check(t, err)
	missing := resolve()
	logJSON("L06 resolve_links after blob removal", missing)
	for _, l := range missing.Results[:2] {
		if !l.Broken || l.Reason != "missing_blob" {
			t.Fatal(l)
		}
	}
}
