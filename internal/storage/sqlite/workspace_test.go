package sqlite

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

func TestWorkspaceResolutionAndRefresh(t *testing.T) {
	ctx := t.Context()
	idx, repo := graphFixture(t, "demo", "other")
	project, _, err := repo.ReadProject("demo")
	if err != nil {
		t.Fatal(err)
	}
	project.WorkspaceRoot = t.TempDir()
	if _, _, err := repo.WriteProject(project); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".gitignore", ".git/config", "src/Отчёт 1.go", "src/alias.go"} {
		file := filepath.Join(project.WorkspaceRoot, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("private file content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	doc := graphDoc("demo", "guide", "`.gitignore` `src/` [source](../src/Отчёт%201.go) `src/alias.go`\n`docs/future/` `net/http`")
	doc.SourcePath = strPtr("docs/guide.md")
	if _, _, err := repo.WriteDoc(doc); err != nil {
		t.Fatal(err)
	}
	target := graphDoc("demo", "target", "")
	if _, _, err := repo.WriteDoc(target); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.WriteAliases("demo", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "src/alias.go", target.UID().String()),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", true)
	if len(rep.Issues) != 2 || rep.Issues[0].Severity != "warning" || rep.Issues[1].Severity != "info" || rep.Issues[1].Broken {
		t.Fatalf("optional hints: %+v", rep.Issues)
	}
	detail, err := idx.db.GetEntity(ctx, doc.UID().String())
	if err != nil || len(detail.LinkOccurrences) != 6 || len(detail.OutgoingLinks) != 1 || detail.LinkOccurrences[3].ResolvedBy != "alias" {
		t.Fatalf("unexpected graph: %+v %v", detail, err)
	}
	for _, l := range detail.LinkOccurrences[:3] {
		if l.ResolvedBy != "workspace" || l.TargetType != "workspace" || l.TargetUID != "" || l.CanonicalURI != "" || l.Reason != "" || l.Broken {
			t.Fatalf("workspace target: %+v", l)
		}
	}
	links, err := idx.db.ResolveLinks(ctx, "demo", doc.UID().String(), []LinkAddress{
		{Raw: `src\Отчёт 1.go`, Kind: markdown.LinkPath}, {Raw: "../.git/config"}, {Raw: "../../escape"}, {Raw: "../src/Отчёт%201.go#unknown"},
		{Raw: "./sample", Kind: markdown.LinkInlinePath}, {Raw: "tickets/", Kind: markdown.LinkInlinePath},
		{Raw: "tickets/D-013.md", Kind: markdown.LinkInlinePath},
	})
	if err != nil || links[0].ResolvedBy != "workspace" || !links[1].Broken || links[2].Reason != "invalid_path" || !links[3].Broken {
		t.Fatalf("resolve: %+v %v", links, err)
	}
	if links[4].Severity != "info" || links[5].Severity != "info" || links[6].Severity != "warning" {
		t.Fatalf("hints: %+v", links[4:])
	}
	other, err := idx.db.ResolveLinks(ctx, "other", "other:project:other", []LinkAddress{{Raw: "src/Отчёт%201.go"}})
	if err != nil || !other[0].Broken {
		t.Fatalf("workspace leaked across projects: %+v %v", other, err)
	}
	checkRebuild(t, idx)
	if err := os.Remove(filepath.Join(project.WorkspaceRoot, "src/Отчёт 1.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 3 || rep.Issues[0].Code != "missing_target" || !rep.Issues[0].Broken {
		t.Fatalf("stale workspace target: %+v", rep.Issues)
	}
}

func TestWorkspaceSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "file.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	ws := newWorkspace(root)
	if ws.contains("link") || ws.contains("link/file.md") {
		t.Fatal("resolved a symlink outside the workspace")
	}
}

func TestUpgradeReparsesCachedPathHintsOnce(t *testing.T) {
	ctx := t.Context()
	idx, repo := graphFixture(t, "demo")
	src := graphDoc("demo", "guide", "`.gitignore` `mcp.schema.json#/$defs/Import`")
	src.SourcePath = strPtr("docs/guide.md")
	if _, _, err := repo.WriteDoc(src); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	want := graphSnapshot(t, idx.db)
	// The previous parser used the opposite base for both paths.
	if _, err := idx.db.SQL().Exec(`
		UPDATE link_occurrences SET lookup_key=CASE ordinal WHEN 0 THEN 'docs/.gitignore' ELSE 'mcp.schema.json' END;
		DROP TABLE artifact_definitions;
		PRAGMA user_version=0;`); err != nil {
		t.Fatal(err)
	}
	dbPath := idx.db.Path()
	if err := idx.db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{1, 0} {
		db, err := Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		next, err := NewIndexer(db, repo.DataDir())
		if err != nil {
			db.Close()
			t.Fatal(err)
		}
		result, err := next.SyncOnStartup(ctx)
		got := graphSnapshot(t, db)
		if closeErr := db.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil || result.Indexed != count || !slices.Equal(want, got) {
			t.Fatalf("expected %d refreshed sources, got %+v, %v", count, result, err)
		}
	}
}

func TestArtifactSchemaDefinitions(t *testing.T) {
	ctx := t.Context()
	idx, repo := graphFixture(t, "demo")
	src := graphDoc("demo", "integration", strings.Join([]string{
		"`api.schema.json#/$defs/Import`",
		"[escaped](./api.schema.json#/$defs/a~1b~0c)",
		"[boolean](api.schema.json#/definitions/Legacy)",
		"[absent](api.schema.json#/$defs/Missing)",
		"[wrong](api.schema.json#heading)",
	}, "\n"))
	src.SourcePath = strPtr("docs/integration.md")
	if _, _, err := repo.WriteDoc(src); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"$defs":{"Import":{},"a/b~c":{"type":"string"}},"definitions":{"Legacy":false}}`)
	meta := graphFile("demo", "art_schema", "docs/api.schema.json")
	meta.SizeBytes, meta.SHA256 = int64(len(data)), markdown.ComputeRevision(data)
	writeArtifactFixture(t, repo.DataDir(), meta, false)
	blob := filepath.Join(repo.DataDir(), meta.BlobPath)
	if err := os.WriteFile(blob, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := idx.IndexCollected(ctx, nil, []domain.ArtifactMeta{meta}); err != nil {
		t.Fatal(err)
	}
	links, err := idx.db.GetEntity(ctx, src.UID().String())
	if err != nil || len(links.LinkOccurrences) != 5 {
		t.Fatalf("schema occurrences: %+v %v", links, err)
	}
	for i, l := range links.LinkOccurrences {
		if l.TargetUID != meta.UID().String() || l.Broken != (i >= 3) || l.Broken && l.Reason != "missing_fragment" {
			t.Errorf("schema link: %+v", l)
		}
	}
	results, err := idx.db.ResolveLinks(ctx, "demo", src.UID().String(), []LinkAddress{
		{Raw: "api.schema.json#/$defs/Import", Kind: markdown.LinkInlinePath},
		{Raw: "scrolls://projects/demo/artifacts/art_schema#/%24defs/Import"},
		{Raw: "api.schema.json#/$defs/import"},
		{Raw: "api.schema.json#/%24defs/Import", Kind: markdown.LinkInlinePath},
	})
	if err != nil || results[0].Broken || results[1].Broken || results[2].Reason != "missing_fragment" || results[3].TargetUID != meta.UID().String() || results[3].Broken {
		t.Fatalf("schema resolution: %+v %v", results, err)
	}
	checkRebuild(t, idx)
	if err := os.WriteFile(blob, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	results, err = idx.db.ResolveLinks(ctx, "demo", src.UID().String(), []LinkAddress{{Raw: "api.schema.json#/$defs/Import"}})
	if err != nil || results[0].Reason != "hash_mismatch" {
		t.Fatalf("stale schema: %+v %v", results, err)
	}
}
