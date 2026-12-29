package app

import (
	"maps"
	"reflect"
	"testing"

	"scrolls/internal/markdown"
	"scrolls/internal/storage/sqlite"
)

func TestImportTechnicalMentions(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	if _, err := env.svc.CreateProject(ctx, CreateProjectRequest{
		Caller: harnessCaller(), ID: "demo", Prefix: "TST", Title: "Demo", WorkspaceRoot: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: "demo", Title: "First"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id, body string
		reasons  map[string]int
		edges    int
	}{
		{"l01", "SHA-256, UTF-8, P-384. Цвет `#aa323a`. Папка `C:\\demo\\server`.", nil, 0},
		{"l02", "См. TST-001 и TST-999. [Отсутствует](scrolls://projects/demo/tickets/TST-998). Текст RFC-5424.", map[string]int{"missing_target": 2}, 3},
		{"l04", "## Проверка\n\n## Проверка\n\n[Повтор](#проверка-1) [Кодировка](#%D0%BF%D1%80%D0%BE%D0%B2%D0%B5%D1%80%D0%BA%D0%B0)\n\n[Адрес](https://example.org/docs/TST-999/test)\n\n```sh\ncat docs/absent.md\n```", nil, 0},
		{"l05", "`wails://localhost` `features/settings/Foo.vue:116` `docs/future/` `#f6f6f3` `#[repr(u16)]` `MinVersion: tls.VersionTLS13`", map[string]int{"unresolved_hint": 1}, 0},
		{"local", "`localhost:8080/api` `127.0.0.1:3000/docs/TST-999` `[::1]:8080/file` `src/../file.go:18:2`", nil, 0},
		{"escape", "`%2e%2e/outside.md:116` `%2E%2E%5Coutside.md:16:4`", map[string]int{"invalid_path": 2}, 0},
	} {
		t.Run(tc.id, func(t *testing.T) {
			id := "docs/check-" + tc.id
			req := ImportBatchRequest{Caller: harnessCaller(), ProjectID: "demo", DryRun: true, Docs: []ImportDocItem{
				{DocID: id, SourcePath: ptrStr(id + ".md"), Title: tc.id, Body: tc.body},
			}}
			req.Caller.RunID = "spec-" + tc.id
			preview, err := env.svc.ImportBatch(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(preview.LinkSummary.ByReason, tc.reasons) {
				t.Fatalf("preview: %+v", preview.LinkSummary)
			}
			req.DryRun, req.PlanID = false, preview.PlanID
			result, err := env.svc.ImportBatch(ctx, req)
			if err != nil || !reflect.DeepEqual(result.LinkSummary, preview.LinkSummary) {
				t.Fatalf("import: %+v, %v", result, err)
			}
			doc, err := env.db.GetEntity(ctx, "demo:doc:"+id)
			if err != nil {
				t.Fatal(err)
			}
			if len(doc.OutgoingLinks) != tc.edges || len(doc.LinkOccurrences) != preview.LinkSummary.Total {
				t.Fatalf("edges: %+v, occurrences: %+v", doc.OutgoingLinks, doc.LinkOccurrences)
			}
			if tc.id == "escape" {
				for _, l := range doc.LinkOccurrences {
					if !l.Broken || l.Reason != "invalid_path" {
						t.Errorf("editor path: %+v", l)
					}
				}
			}
			if tc.id == "l02" {
				for i, id := range []string{"TST-001", "TST-999", "TST-998"} {
					if l := doc.LinkOccurrences[i]; l.TargetUID != "demo:ticket:"+id || l.Broken != (i > 0) {
						t.Errorf("ticket %s: %+v", id, l)
					}
				}
			}
			if _, err := env.indexer.FullReindex(ctx); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := env.db.GetEntity(ctx, doc.UID)
			if err != nil || !reflect.DeepEqual(rebuilt.LinkOccurrences, doc.LinkOccurrences) || !reflect.DeepEqual(rebuilt.OutgoingLinks, doc.OutgoingLinks) {
				t.Fatalf("reindex: %+v, %v", rebuilt, err)
			}
		})
	}
	links, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: "demo", Links: []sqlite.LinkAddress{
		{Raw: "SHA-256"}, {Raw: "NEW42-123"}, {Raw: "TST-999"}, {Raw: "EPIC-003"}, {Raw: "ADR-001"}, {Raw: "scrolls://projects/demo/tickets/NEW42-123"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range links.Results {
		if i < 2 && (l.Broken || l.TargetUID != "" || l.CanonicalURI != "") || i >= 2 && (!l.Broken || l.Reason != "missing_target") {
			t.Errorf("resolve: %+v", l)
		}
	}
	inline, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: "demo", Links: []sqlite.LinkAddress{
		{Raw: "localhost:8080/api", Kind: markdown.LinkInlinePath},
		{Raw: "%2e%2e/outside.md:116", Kind: markdown.LinkInlinePath},
	}})
	if err != nil || len(inline.Results) != 2 || inline.Results[0].Broken || inline.Results[0].Reason != "unresolved_hint" ||
		!inline.Results[1].Broken || inline.Results[1].Reason != "invalid_path" {
		t.Fatalf("inline examples: %+v, %v", inline, err)
	}
}
