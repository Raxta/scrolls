package markdown

import (
	"bytes"
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func TestSourcePathCodec(t *testing.T) {
	const dates = "created_at: 2026-12-25T12:00:00Z\nupdated_at: 2026-12-25T12:00:00Z\n"
	const external = "external_source: legacy\nexternal_id: arbitrary-42\n"
	for _, tc := range []struct{ kind, id, fields, body string }{
		{"ticket", "S-001", "priority: high\nassignee: null\nrequires_evidence: false\nlabels: []\ndepends_on: []\nrelated_adrs: []\n", "Body\n\n## Worklog"},
		{"adr", "ADR-001", "supersedes: null\nsuperseded_by: null\n", "Body"},
		{"doc", "docs/doc", "tags: []\nrelated_adrs: []\n", "Body"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			status := "draft"
			if tc.kind == "ticket" {
				status = "backlog"
			}
			if tc.kind == "adr" {
				status = "proposed"
			}
			prefix := "---\ntype: " + tc.kind + "\nid: " + tc.id + "\nproject: demo\ntitle: Example\nstatus: " + status + "\n" + tc.fields + external
			suffix := dates + "---\n\n" + tc.body + "\n"
			for _, source := range []string{"", "source_path: Docs/Отчёт.md\n"} {
				raw := []byte(prefix + source + suffix)
				_, entity, err := ParseAny(raw)
				if err != nil {
					t.Fatal(err)
				}
				var formatted []byte
				var revision string
				var parsed *string
				switch e := entity.(type) {
				case *domain.Ticket:
					parsed, revision = e.SourcePath, e.Revision
					formatted, err = FormatTicket(e)
				case *domain.ADR:
					parsed, revision = e.SourcePath, e.Revision
					formatted, err = FormatADR(e)
				case *domain.Doc:
					parsed, revision = e.SourcePath, e.Revision
					formatted, err = FormatDoc(e)
				}
				if (source == "") != (parsed == nil) || (parsed != nil && *parsed != "Docs/Отчёт.md") {
					t.Errorf("source_path mismatch for %q", source)
				}
				if err != nil || !bytes.Equal(raw, formatted) || revision != ComputeRevision(formatted) {
					t.Errorf("round trip failed: %v\n%s\nwant:\n%s", err, formatted, raw)
				}
			}
			for _, bad := range []string{"../bad", "/bad", "C:/file", "a/../../bad", "''", "dir/"} {
				if _, _, err := ParseAny([]byte(prefix + "source_path: " + bad + "\n" + suffix)); err == nil {
					t.Errorf("accepted invalid source_path %q", bad)
				}
			}
		})
	}
}

func TestSourcePathWithoutExternalRef(t *testing.T) {
	raw := "---\ntype: doc\nid: docs/a\nproject: demo\ntitle: A\nstatus: draft\nsource_path: docs\\a\\..\\B.md\ncreated_at: 2026-12-25T12:00:00Z\nupdated_at: 2026-12-25T12:00:00Z\n---\n"
	d, err := ParseDoc([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := FormatDoc(d)
	if err != nil || !strings.Contains(string(formatted), "\nsource_path: docs/B.md\n") {
		t.Fatalf("format source_path: %s %v", formatted, err)
	}
	d.SourcePath = strPtr("../escape")
	if _, err := FormatDoc(d); err == nil {
		t.Fatal("accepted invalid source_path on write")
	}
}
