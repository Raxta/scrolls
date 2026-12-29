package markdown

import (
	"reflect"
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func TestNormalizeLinkPath(t *testing.T) {
	for _, tc := range []struct{ raw, source, path, fragment string }{
		{`..\Измерения\.\after.json.gz#%D1%82%D0%B5%D1%81%D1%82`, `Docs\API\readme.md`, "Docs/Измерения/after.json.gz", "тест"},
		{"../dir%2Ffile%23one%20two.png#a+b%23", "docs/x.md", "dir/file#one two.png", "a+b#"},
		{"/Docs//A.py", "a/b/c.md", "Docs/A.py", ""},
		{`\Docs\A.sh`, "", "Docs/A.sh", ""},
		{"%252e%252e/100%25.csv#%2520", "a%20b/src.md", "a%20b/%2e%2e/100%.csv", "%20"},
		{"#раздел-1", "docs/api.md", "docs/api.md", "раздел-1"},
		{"#раздел-2", "", "", "раздел-2"},
		{"./a/../b.md", "", "b.md", ""},
	} {
		got, fragment, err := NormalizeLinkPath(tc.raw, tc.source)
		if err != nil || got != tc.path || fragment != tc.fragment {
			t.Errorf("%q from %q: got (%q, %q, %v)", tc.raw, tc.source, got, fragment, err)
		}
	}
	for _, raw := range []string{"../../x", `..\%2E.%5Cx`, "/../escape", "//host/share", `\\server\x`, "C:/x", "file:///etc/passwd", "https://host/x", "%00", "a%FF", "bad%", "file#%xx", ""} {
		_, _, err := NormalizeLinkPath(raw, "docs/file.md")
		if de, ok := domain.AsDomainError(err); !ok || de.Details["reason"] != "invalid_path" {
			t.Errorf("expected invalid_path for %q, got %v", raw, err)
		}
	}
}

func TestExtractLinksPositionsAndWorklog(t *testing.T) {
	body := strings.Join([]string{
		"🔎 См. EXT-027, EXT-027.",
		"## Worklog",
		"",
		"### 2026-12-25T12:00:00Z | actor: ADR-999 | run: EXT-998",
		"- [artifact:art_a-B_1] shot.png",
		"Файл `docs/Вид.png`.",
		"",
		"### 2026-12-25T13:00:00Z | actor: tester | run: run_2",
		"[ADR-005](../docs/A.md#%D1%8F) и ![EXT-027](img.png)",
	}, "\r\n")
	got := ExtractLinks(body, "tickets/base.md")
	want := []struct {
		raw              string
		kind             LinkKind
		line, col, index int
	}{
		{"EXT-027", LinkShortID, 1, 7, -1},
		{"EXT-027", LinkShortID, 1, 16, -1},
		{"[artifact:art_a-B_1]", LinkArtifact, 5, 3, 0},
		{"`docs/Вид.png`", LinkInlinePath, 6, 6, 0},
		{"[ADR-005](../docs/A.md#%D1%8F)", LinkMarkdown, 9, 1, 1},
		{"![EXT-027](img.png)", LinkImage, 9, 34, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d links, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		link := got[i]
		section := "body"
		if w.index >= 0 {
			section = "worklog"
		}
		if link.Raw != w.raw || link.Kind != w.kind || link.Line != w.line || link.Column != w.col || link.Section != section || link.WorklogIndex != w.index {
			t.Errorf("occurrence %d: %+v, want %+v", i, link, w)
		}
	}
	if got[2].LocalID != "art_a-B_1" || got[2].Type != domain.EntityTypeArtifact || got[4].NormalizedPath != "docs/A.md" || got[4].Fragment != "я" || got[5].NormalizedPath != "tickets/img.png" {
		t.Errorf("unexpected targets: %+v", got)
	}
}

func TestExtractLinksReservedRanges(t *testing.T) {
	md := strings.Join([]string{
		"https://host/docs/ADR-999?q=EXT-001#frag, scrolls://projects/demo-active/adr/ADR-025.",
		"[EXT-999](https://host/docs/ADR-999) [ADR-000](scrolls://projects/b/tickets/EXT-002)",
		"`scrolls://projects/other/epics/EPIC-005` <scrolls://projects/p/docs/a/b#part>",
		"scrolls://projects/p/artifacts/art_one scrolls://projects/p/views/adr-list",
		"scrolls://projects/b/bogus/ADR-001 EPIC-003",
	}, "\n")
	links := ExtractLinks(md, "")
	if len(links) != 10 || !links[0].External || links[0].Target != "https://host/docs/ADR-999?q=EXT-001#frag" ||
		!links[2].External || links[2].Kind != LinkMarkdown || links[5].Fragment != "part" ||
		links[7].ViewID != "adr-list" || links[8].Reason != "invalid_path" {
		t.Fatalf("unexpected links: %+v", links)
	}
	want := []Mention{
		{Project: "demo-active", Type: domain.EntityTypeADR, Target: "ADR-025"},
		{Project: "b", Type: domain.EntityTypeTicket, Target: "EXT-002"},
		{Project: "other", Type: domain.EntityTypeEpic, Target: "EPIC-005"},
		{Project: "p", Type: domain.EntityTypeDoc, Target: "docs/a/b"},
		{Project: "p", Type: domain.EntityTypeArtifact, Target: "art_one"},
		{Type: domain.EntityTypeEpic, Target: "EPIC-003"},
	}
	if got := ExtractMentions(md, "LOCAL"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestExtractLinksSkipsCodeAndCommands(t *testing.T) {
	md := strings.Join([]string{
		"````go", "```", "ADR-001 [link](docs/hidden.md)", "````",
		"> ~~~sh", "> [artifact:art_bad]", "> ~~~",
		"", "    EXT-001 docs/ignored", "\tADR-002", "",
		"$ tool docs/ignored ADR-003", "git show docs/no.md", "- cat docs/ignored",
		"`go test ./docs/...` `echo ADR-004` `curl https://host/docs/ADR-005`",
		"``code `ADR-006` ``",
		"См. `docs/future/` и [отчёт](docs/missing.md). ADR-007",
	}, "\n")
	got := ExtractLinks(md, "")
	if len(got) != 3 || got[0].Kind != LinkInlinePath || got[0].Target != "docs/future/" || got[1].Kind != LinkMarkdown || got[2].Target != "ADR-007" {
		t.Fatalf("unexpected links: %+v", got)
	}
}

func TestExtractLinksKeepsFileNames(t *testing.T) {
	files := []string{
		"direct.csv", "direct.py", "direct.sh", "latency.md", "latency.csv", "after.json.gz",
		"docs/screenshot.png", `Docs\Вид.PNG`, "docs/direct", "image/proof.png", "text/report.txt",
		"tools/build", "direct.PNG", ".gitignore", ".hidden.md", "report-01.custom", "example.org/guide.md",
	}
	md := "`" + strings.Join(files, "` `") + "`"
	got := ExtractLinks(md, "")
	if len(got) != len(files) {
		t.Fatalf("unexpected links: %+v", got)
	}
	for i, file := range files {
		if got[i].Target != file || got[i].NormalizedPath != strings.ReplaceAll(file, `\`, "/") || got[i].Type != "" {
			t.Errorf("file %q: %+v", file, got[i])
		}
	}
	if mentions := ExtractMentions(md+" docs/after.json.gz docs/foo.png ![label](docs/latency.md)", ""); len(mentions) != 0 {
		t.Errorf("file hints produced graph edges: %+v", mentions)
	}
}

func TestExtractLinksSkipsTechnicalNotation(t *testing.T) {
	for _, value := range []string{
		"/mcp/harness", "/mcp/agent", "/api/v1/events", "GET /api/v1/health", "POST /admin/reindex",
		"tools/list", "tools/call", "resources/templates/list", "notifications/initialized",
		"image/png", "application/json", "text/plain", "15/17", "done / canceled", `\n`, ".", "..",
		"GOOS=windows/linux/darwin", "linux/amd64", `ADR-\d+`, "docs/[a-z0-9/_-]+",
		"modernc.org/sqlite", "github.com/modelcontextprotocol/go-sdk", "gopkg.in/yaml.v3",
		"projects/<project>/aliases.yaml", "epics/{id}", "internal/*_test.go", "docs/...",
		"embed.FS", "os.Rename", "entity.updated", "artifact.added", "reindex.completed",
		"details.reason", "result.content[0].text", "docs[].addresses", "Node.js", ".md", ".json.gz",
	} {
		if got := ExtractLinks("См. `"+value+"`.", ""); len(got) != 0 {
			t.Errorf("%q produced %+v", value, got)
		}
	}
	worklog := "## Worklog\n\nNode.js, embed.FS, entity.updated, tools/list, text/plain, 15/17 и report.csv."
	if got := ExtractLinks(worklog, ""); len(got) != 1 || got[0].Target != "report.csv" {
		t.Fatalf("unexpected Worklog links: %+v", got)
	}
}

func TestWorklogGoPackagePatterns(t *testing.T) {
	md := "## Worklog\n\n### 2026-12-27T23:05:50Z | actor: reviewer | run: check\n" +
		"Три отдельных повтора и полный go test -p 1 ./... -count=1 -timeout=20m с Chrome прошли без изменения лимита. " +
		"Прошли go vet ./..., 16 тестов веб-интерфейса, сборка и проверка типов. " +
		"Проверены ./internal/..., ./internal/markdown/links.go, [явный путь](./...)."
	got := ExtractLinks(md, "")
	if len(got) != 2 || got[0].Kind != LinkPath || got[0].Target != "./internal/markdown/links.go" ||
		got[1].Kind != LinkMarkdown || got[1].Target != "./..." {
		t.Fatalf("unexpected Worklog links: %+v", got)
	}
}

func TestTechnicalNotationDoesNotHideDestinations(t *testing.T) {
	for _, tc := range []struct {
		md, target string
		kind       LinkKind
		reason     string
	}{
		{"`embed.FS` [тип](embed.FS)", "embed.FS", LinkMarkdown, ""},
		{"[API](/mcp/harness)", "/mcp/harness", LinkMarkdown, ""},
		{"![файл](image/png)", "image/png", LinkImage, ""},
		{"`./entity.updated`", "./entity.updated", LinkInlinePath, ""},
		{"`docs/отчёт 1.custom#итог`", "docs/отчёт 1.custom#итог", LinkInlinePath, ""},
		{"`../a.md#b`", "../a.md#b", LinkInlinePath, ""},
		{"`C:\\bad.md`", `C:\bad.md`, LinkInlinePath, "invalid_path"},
		{"`https://example.org/api/*`", "https://example.org/api/*", LinkExternal, ""},
		{"`scrolls://projects/demo/docs/guide`", "scrolls://projects/demo/docs/guide", LinkScrolls, ""},
		{"`ADR-002`", "ADR-002", LinkShortID, ""},
		{"`#section`", "#section", LinkInlinePath, ""},
	} {
		got := ExtractLinks(tc.md, "docs/base.md")
		if len(got) != 1 || got[0].Target != tc.target || got[0].Kind != tc.kind || got[0].Reason != tc.reason {
			t.Errorf("%q: %+v", tc.md, got)
		}
	}
}

func TestExtractLinksMarkdownDestinations(t *testing.T) {
	md := "[**ADR-1** and [text]](a(b).md#part \"title\") ![](<Img A.png>) [ref][id]\n\n[id]: ../other.md\n\n[local](#раздел) [invalid](../../bad)"
	links := ExtractLinks(md, "docs/file.md")
	if len(links) != 5 || links[0].NormalizedPath != "docs/a(b).md" || links[0].Fragment != "part" ||
		links[1].NormalizedPath != "docs/Img A.png" || links[2].Raw != "[ref][id]" || links[2].NormalizedPath != "other.md" ||
		links[3].Fragment != "раздел" || links[3].NormalizedPath != "docs/file.md" || links[4].Reason != "invalid_path" {
		t.Fatalf("unexpected links: %+v", links)
	}
}

func TestWorklogPathHintsAndArtifactLabels(t *testing.T) {
	header := "### 2026-12-25T12:00:00Z | actor: tester | run: run_1"
	body := strings.Join([]string{
		"## Worklog", header,
		"[artifact:art_first] export-dialog.png",
		"docs/validation/ext-018/export-dialog.png, direct.csv, scripts/build.sh, after.json.gz.",
		"`docs/decisions/android-client.md` [решение](../decisions/android-client.md)",
		"    " + header,
		"    [artifact:art_code]",
		"~~~", "[artifact:art_fenced]", "~~~",
		"echo [artifact:art_cmd]",
		"[artifact:art_last]",
	}, "\n")
	want := []string{"art_first", "docs/validation/ext-018/export-dialog.png", "direct.csv", "scripts/build.sh", "after.json.gz",
		"docs/decisions/android-client.md", "docs/decisions/android-client.md", "art_last"}
	got := ExtractLinks(body, "docs/tickets/T-001.md")
	if len(got) != len(want) {
		t.Fatalf("unexpected Worklog links: %+v", got)
	}
	for i, link := range got {
		if link.WorklogIndex != 0 || (link.NormalizedPath != want[i] && link.LocalID != want[i]) {
			t.Errorf("link %d: got %+v, want %q", i, link, want[i])
		}
	}
	_, raw, _ := SplitTicketBody(body)
	entries, err := ParseWorklogEntries(raw)
	if err != nil || len(entries) != 1 || !reflect.DeepEqual(entries[0].ArtifactIDs, []string{"art_first", "art_last"}) {
		t.Fatalf("unexpected Worklog entries: %+v, %v", entries, err)
	}
}
