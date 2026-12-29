package sqlite

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

func TestWorklogScopedMentionsAndLateAliases(t *testing.T) {
	ctx := t.Context()
	idx, repo := graphFixture(t, "demo", "other")
	source := graphTicket("demo", "DEMO-001")
	source.ExternalSource, source.ExternalID = strPtr("legacy"), strPtr("first")
	source.Worklog = []domain.WorklogEntry{{Timestamp: graphTime, Actor: "tester", RunID: "r",
		Body: "RFC-123 FUTURE-42 NEW-42\n" +
			"`old/path.md` `src/manual.md` `files/DEMO-995.png` [artifact:art_img]\n" +
			"![DEMO-996](scrolls://projects/demo/artifacts/art_img) [DEMO-997](scrolls://projects/other/tickets/OTHER-001)\n" +
			"https://example.org/docs/DEMO-998?q=DEMO-999 wails://localhost/DEMO-999\n" +
			"`#aabbcc` `cfg=docs/fake.md` `$HOME/docs/test.md` `E:\\tools\\run.cmd` `cat docs/DEMO-991.md`"}}
	target := graphTicket("demo", "DEMO-002")
	target.ExternalSource, target.ExternalID = strPtr("legacy"), strPtr("RFC-123")
	for _, ticket := range []*domain.Ticket{source, target, graphTicket("other", "OTHER-001")} {
		if _, _, err := repo.WriteTicket(ticket); err != nil {
			t.Fatal(err)
		}
	}
	doc := graphDoc("demo", "guide", "")
	doc.SourcePath = strPtr("src/manual.md")
	if _, _, err := repo.WriteDoc(doc); err != nil {
		t.Fatal(err)
	}
	writeArtifactFixture(t, repo.DataDir(), graphFile("demo", "art_img", "files/DEMO-995.png"), true)
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	_, rel, err := repo.WriteAliases("demo", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("legacy", "FUTURE-42", target.UID().String()),
		graphAlias("other", "NEW-42", target.UID().String()),
		graphAlias("legacy", "old/path.md", doc.UID().String()),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, rel); err != nil {
		t.Fatal(err)
	}
	got, err := idx.db.GetEntity(ctx, source.UID().String())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"external_id", "alias", "alias", "source_path", "rel_source", "artifact_id", "canonical", "canonical", "external"}
	if len(got.LinkOccurrences) != len(want) || len(got.OutgoingLinks) != 4 {
		t.Fatalf("unexpected links: %+v, %+v", got.LinkOccurrences, got.OutgoingLinks)
	}
	for i, l := range got.LinkOccurrences {
		if l.Broken || l.WorklogIndex != 0 || l.ResolvedBy != want[i] {
			t.Errorf("link %d: %+v, expected %s", i, l, want[i])
		}
	}
	links, err := idx.db.ResolveLinks(ctx, "demo", source.UID().String(), []LinkAddress{
		{Raw: "NEW-42"}, {Raw: "FUTURE-42"}, {Raw: "E:\\tools\\run.cmd"}, {Raw: "../outside.md", Kind: markdown.LinkInlinePath},
		{Raw: "%2e%2e%2foutside.md", Kind: markdown.LinkInlinePath},
	})
	if err != nil || links[0].TargetUID != "" || links[0].Broken || links[1].TargetUID != target.UID().String() ||
		links[2].Reason != "invalid_path" || links[3].Reason != "invalid_path" || links[4].Reason != "invalid_path" {
		t.Fatalf("unexpected resolution: %+v, %v", links, err)
	}
	for _, raw := range []string{"#f6f6f3", "#[repr(u16)]", "wails://localhost", "features/settings/Foo.vue:116", "MinVersion: tls.VersionTLS13", "cat docs/file.md"} {
		result, err := idx.db.ResolveLinks(ctx, "demo", source.UID().String(), []LinkAddress{{Raw: raw, Kind: markdown.LinkInlinePath}})
		if err != nil || result[0].Reason != "unresolved_hint" || result[0].Broken || result[0].TargetUID != "" {
			t.Errorf("inline example %q: %+v, %v", raw, result, err)
		}
	}
	checkRebuild(t, idx)
}

func TestReindexMentionProjectAndAliasFile(t *testing.T) {
	ctx := context.Background()
	dir, repo, db := setupIndexerFixture(t)
	ts := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if _, _, err := repo.WriteProject(&domain.Project{
		ID: "demo", Prefix: "DEMO", Title: "Demo", Status: domain.ProjectStatusActive, CreatedAt: ts, UpdatedAt: ts,
	}); err != nil {
		t.Fatal(err)
	}
	doc := &domain.Doc{
		ID: "docs/a", Project: "demo", Title: "A", Status: domain.DocStatusActive, CreatedAt: ts, UpdatedAt: ts,
		SourcePath: strPtr("docs/original/A.md"),
		Body:       "[ADR-025](scrolls://projects/other/adr/ADR-025) https://host/docs/ADR-003 `docs/shot.png` [artifact:art_a] [report](docs/report.md)",
	}
	if _, _, err := repo.WriteDoc(doc); err != nil {
		t.Fatal(err)
	}
	idx, err := NewIndexer(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(repo.ProjectsDir(), "demo", "aliases.yaml")
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatalf("startup created aliases.yaml: %v", err)
	}
	reg := &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		{ScopeSource: "*", Raw: "old.md", Kind: "path", RegisteredBy: "import", Target: doc.UID().String()},
	}}
	rev, _, err := repo.WriteAliases("demo", reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	read, _, err := repo.ReadAliases("demo")
	if err != nil || read.Revision != rev || len(read.Aliases) != 1 {
		t.Fatalf("reindex changed aliases: %+v, %v", read, err)
	}
	detail, err := db.GetEntity(ctx, doc.UID().String())
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.OutgoingLinks) != 2 || detail.OutgoingLinks[0].TargetUID != "demo:artifact:art_a" ||
		!detail.OutgoingLinks[0].Broken || detail.OutgoingLinks[1].TargetUID != "other:adr:ADR-025" || !detail.OutgoingLinks[1].Broken {
		t.Fatalf("unexpected graph edges: %+v", detail.OutgoingLinks)
	}
	var fm map[string]any
	if err := json.Unmarshal([]byte(detail.FrontmatterJSON), &fm); err != nil || fm["source_path"] != *doc.SourcePath {
		t.Fatalf("missing source path: %s, %v", detail.FrontmatterJSON, err)
	}
}
