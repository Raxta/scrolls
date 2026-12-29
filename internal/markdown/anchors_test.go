package markdown

import (
	"reflect"
	"strings"
	"testing"
)

func TestExplicitAnchors(t *testing.T) {
	body := strings.Join([]string{
		`<a name="test-a01"></a> <A ID = 'Тест:02'></A>`,
		`<a id="test-a01"></a>`,
		`## Test-a01`,
		`## Test-a01`,
		`<a id="test-a01-1"></a>`,
		`<a name="bad" onclick="alert(1)"></a>`,
		`<a id="bad spaces"></a>`,
		`\<a id="escaped"></a>`,
		"`<a id='code'></a>`",
		"", "    <a id='indented'></a>",
		"", "~~~html", `<a id="example"></a>`, "~~~",
		`<a id="ADR-003"></a>`,
	}, "\r\n")
	want := []Heading{
		{Slug: "test-a01", Line: 1}, {Slug: "Тест:02", Line: 1},
		{2, "Test-a01", "test-a01-1", 4}, {Slug: "ADR-003", Line: 16},
	}
	if got := ExtractHeadings(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets: %+v", got)
	}
	if links := ExtractLinks(body, ""); len(links) != 0 {
		t.Fatalf("anchor generated links: %+v", links)
	}
}
