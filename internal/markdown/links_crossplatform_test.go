package markdown

import (
	"net/url"
	"strings"
	"testing"
)

func TestLinkPathsAcrossPlatforms(t *testing.T) {
	headings := ExtractHeadings("## Проверка\n\n## Проверка\n")
	if len(headings) != 2 || headings[1].Slug != "проверка-1" {
		t.Fatal(headings)
	}
	for os, sep := range map[string]string{"Linux": "/", "Windows": `\`} {
		t.Run(os, func(t *testing.T) {
			path := func(s string) string { return strings.ReplaceAll(s, "/", sep) }
			source := path("docs/tickets/EXT-027.md")
			for _, file := range []string{"direct.csv", "direct.py", "direct.sh", "latency.md", "latency.csv", "after.json.gz"} {
				raw := path("../Замеры/"+file) + "#" + url.PathEscape(headings[1].Slug)
				links := ExtractLinks("[см.]("+raw+")", source)
				if len(links) != 1 || links[0].NormalizedPath != "docs/Замеры/"+file || links[0].Fragment != "проверка-1" || links[0].Reason != "" {
					t.Fatalf("%s: %+v", raw, links)
				}
			}
			for _, bad := range []string{"../../../outside.md", "../../%2E%2E/outside.md", "//host/share", "C:/outside.md"} {
				if l := ParseLink(path(bad), LinkMarkdown, source); l.Reason != "invalid_path" {
					t.Fatalf("%s: %+v", bad, l)
				}
			}
			png := path("docs/validation/ext-018/export-dialog.png")
			body := "## Worklog\n\n### 2025-01-01T10:00:00Z | actor: qa | run: test\n\n" +
				"\x60" + png + "\x60 [artifact:art_png]\n\n~~~sh\ncat " + path("docs/ignore.md") + "\n~~~\nhttps://example.invalid/docs/ADR-001"
			links := ExtractLinks(body, source)
			if len(links) != 3 || links[0].NormalizedPath != "docs/validation/ext-018/export-dialog.png" || links[0].WorklogIndex != 0 || links[1].LocalID != "art_png" || !links[2].External {
				t.Fatalf("unexpected Worklog: %+v", links)
			}
		})
	}
}
