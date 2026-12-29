package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

var graphTime = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestGraphProjectCyclesAreIndependent(t *testing.T) {
	idx, repo := graphFixture(t, "alpha", "beta", "eta")
	for _, project := range []string{"alpha", "beta"} {
		ticket := graphTicket(project, strings.ToUpper(project)+"-001")
		ticket.DependsOn = []string{ticket.ID}
		if _, _, err := repo.WriteTicket(ticket); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := idx.FullReindex(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"alpha", "beta"} {
		rep := graphReport(t, idx, project, false)
		if len(rep.Issues) != 1 || rep.Issues[0].Code != "dependency_cycle" {
			t.Fatalf("%s: %+v", project, rep.Issues)
		}
	}
	graphReport(t, idx, "eta", true)
}

func TestGraphLegacyIndexMigration(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo")
	if _, _, err := repo.WriteDoc(graphDoc("demo", "guide", "## Topic\n[read](#topic)")); err != nil {
		t.Fatal(err)
	}
	meta := graphFile("demo", "art_x", "x.txt")
	writeArtifactFixture(t, repo.DataDir(), meta, true)
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	// Simulate an unchanged pre-migration index with the old global primary key.
	_, err := idx.db.SQL().Exec(`
		ALTER TABLE ticket_artifacts RENAME TO tmp_artifacts;
		CREATE TABLE ticket_artifacts (
			artifact_id TEXT PRIMARY KEY,ticket_uid TEXT,project_id TEXT,ticket_id TEXT,
			filename TEXT,rel_source TEXT,kind TEXT,mime_type TEXT,size_bytes INTEGER,
			sha256 TEXT,blob_path TEXT,caption TEXT,actor TEXT,run_id TEXT,created_at TEXT
		);
		INSERT INTO ticket_artifacts SELECT * FROM tmp_artifacts;
		DROP TABLE tmp_artifacts;
		DROP TABLE link_occurrences;
		DROP TABLE entity_headings;
		DROP TABLE project_aliases;
		DROP TABLE artifact_issues;`)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, idx.db.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, err := db.GetArtifactByID(ctx, "art_x"); err != nil || got.SHA256 != meta.SHA256 {
		t.Fatalf("migration lost artifact: %+v %v", got, err)
	}
	next, err := NewIndexer(db, repo.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := next.SyncOnStartup(ctx)
	if err != nil || res.Indexed != 2 {
		t.Fatalf("legacy sync: %+v %v", res, err)
	}
	graphReport(t, next, "demo", true)
	if len(graphSnapshot(t, db)) != 2 {
		t.Fatal("missing occurrence or heading after legacy sync")
	}
	checkRebuild(t, next)
}

func TestGraphArtifactIDsPathsAndIntegrity(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo", "other")
	ticket := graphTicket("demo", "DEMO-001")
	ticket.SourcePath = strPtr("docs/tasks/one.md")
	ticket.Worklog = []domain.WorklogEntry{{Timestamp: graphTime, Actor: "tester", RunID: "r",
		Body: "\x60docs/images/shot.png\x60\n[artifact:art_shot] shot.png\n![image](../images/shot.png)"}}
	_, rel, err := repo.WriteTicket(ticket)
	if err != nil {
		t.Fatal(err)
	}
	original, err := repo.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 3 || rep.Issues[0].WorklogIndex != 0 || rep.Issues[0].Section != "worklog" {
		t.Fatalf("worklog: %+v", rep.Issues)
	}
	shot := graphFile("demo", "art_shot", "docs/images/shot.png")
	sameName := graphFile("demo", "art_other", "other/shot.png")
	for _, meta := range []domain.ArtifactMeta{shot, sameName} {
		writeArtifactFixture(t, repo.DataDir(), meta, true)
	}
	if err := idx.db.UpsertArtifactsTx(ctx, []domain.ArtifactMeta{shot, sameName}); err != nil {
		t.Fatal(err)
	}
	graphReport(t, idx, "demo", true)
	detail, err := idx.db.GetEntity(ctx, ticket.UID().String())
	if err != nil || len(detail.OutgoingLinks) != 1 || detail.OutgoingLinks[0].TargetUID != shot.UID().String() || detail.OutgoingLinks[0].Type != domain.EntityTypeArtifact || detail.OutgoingLinks[0].Broken {
		t.Fatalf("artifact edge: %+v %v", detail, err)
	}
	var n int
	if err := idx.db.SQL().QueryRow(`SELECT COUNT(*) FROM link_occurrences WHERE resolved_by='rel_source' AND worklog_idx=0 AND canonical_uri='scrolls://projects/demo/artifacts/art_shot'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rel_source: %d %v", n, err)
	}
	checkRebuild(t, idx)
	const manifest = "_artifacts/demo/DEMO-001/manifest.jsonl"
	if err := os.WriteFile(filepath.Join(repo.DataDir(), shot.BlobPath), []byte("other contents"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 4 {
		t.Fatalf("hash issues: %+v", rep.Issues)
	}
	for _, iss := range rep.Issues {
		if iss.Code != "hash_mismatch" {
			t.Fatalf("wrong issue: %+v", iss)
		}
	}
	if err := os.Remove(filepath.Join(repo.DataDir(), shot.BlobPath)); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", false)
	for _, iss := range rep.Issues {
		if iss.Code != "missing_blob" {
			t.Fatalf("wrong issue: %+v", iss)
		}
	}
	if err := os.WriteFile(filepath.Join(repo.DataDir(), shot.BlobPath), []byte("artifact-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	graphReport(t, idx, "demo", true)
	writeArtifactFixture(t, repo.DataDir(), graphFile("other", "art_shot", "docs/images/shot.png"), true)
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.db.GetArtifactByID(ctx, "art_shot"); err == nil {
		t.Fatal("unscoped lookup silently chose a project")
	}
	graphReport(t, idx, "", true)
	collision := graphFile("demo", "art_shot", "different.png")
	if err := idx.db.UpsertArtifactsTx(ctx, []domain.ArtifactMeta{collision}); err == nil {
		t.Fatal("expected conflict")
	}
	writeArtifactFixture(t, repo.DataDir(), collision, true)
	if err := idx.ReindexFile(ctx, manifest); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", false)
	if rep.Issues[0].Code != "artifact_id_conflict" {
		t.Fatalf("expected conflict: %+v", rep.Issues)
	}
	if _, err := idx.db.GetArtifactByID(ctx, "art_shot"); err == nil {
		t.Fatal("conflict exposed an artifact from a different project")
	}
	graphReport(t, idx, "other", true)
	checkRebuild(t, idx)
	if got, err := repo.ReadFile(rel); err != nil || string(got) != string(original) {
		t.Fatal("ticket changed")
	}
}

func TestGraphExtensionlessTargetsAndView(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo")
	src := graphDoc("demo", "src", "[a](direct) [b](latency) [c](direct.py) [d](after.json.gz) [e](versions.png) [artifact:art_v1]")
	src.SourcePath = strPtr("data/src.md")
	doc := graphDoc("demo", "latency", "")
	doc.SourcePath = strPtr("data/latency.md")
	for _, d := range []*domain.Doc{src, doc} {
		if _, _, err := repo.WriteDoc(d); err != nil {
			t.Fatal(err)
		}
	}
	for id, name := range map[string]string{"c": "direct.csv", "s": "direct.sh", "p": "direct.py", "l": "latency.csv", "z": "after.json.gz", "v1": "versions.png", "v2": "versions.png"} {
		writeArtifactFixture(t, repo.DataDir(), graphFile("demo", "art_"+id, "data/"+name), true)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 3 {
		t.Fatalf("unexpected issues: %+v", rep.Issues)
	}
	for _, iss := range rep.Issues {
		if iss.Code != "ambiguous_target" || len(iss.Candidates) < 2 {
			t.Fatalf("expected candidates: %+v", iss)
		}
		if iss.RawText == "[a](direct)" && strings.Join(iss.Candidates, ",") != "demo:artifact:art_c,demo:artifact:art_p,demo:artifact:art_s" {
			t.Fatalf("unsorted: %+v", iss)
		}
	}
	view := "scrolls://projects/demo/views/group"
	_, rel, err := repo.WriteAliases("demo", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "data/direct", view), graphAlias("*", "data/latency", doc.UID().String()), graphAlias("*", "data/versions.png", "demo:artifact:art_v2"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, rel); err != nil {
		t.Fatal(err)
	}
	graphReport(t, idx, "", true)
	var uri string
	if err := idx.db.SQL().QueryRow("SELECT canonical_uri FROM link_occurrences WHERE raw_text='[a](direct)' AND target_uid=''").Scan(&uri); err != nil || uri != view {
		t.Fatalf("view: %s %v", uri, err)
	}
	detail, err := idx.db.GetEntity(ctx, src.UID().String())
	if err != nil || len(detail.OutgoingLinks) != 5 {
		t.Fatalf("must keep both artifact IDs: %+v %v", detail, err)
	}
	checkRebuild(t, idx)
}

func TestGraphEpicRelationsAndAliasConflicts(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo")
	epic := &domain.Epic{Project: "demo", ID: "EPIC-001", Title: "Launch", Status: domain.EpicStatusActive, DependsOn: []string{"EPIC-002"}, RelatedDocs: []string{"docs/guide"}, RelatedADRs: []string{"ADR-001"}, CreatedAt: graphTime, UpdatedAt: graphTime}
	ticket := graphTicket("demo", "DEMO-001")
	ticket.EpicID = strPtr("EPIC-001")
	ticket.Body = "EPIC-001"
	if _, _, err := repo.WriteTicket(ticket); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.WriteEpic(epic); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.WriteDoc(graphDoc("demo", "guide", "")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.WriteAliases("demo", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "docs/guide.md", ticket.UID().String()), graphAlias("*", "missing.md", "demo:doc:docs/missing"),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 4 || rep.Issues[0].Code != "alias_conflict" || rep.Issues[1].Code != "missing_target" {
		t.Fatalf("alias validation: %+v", rep.Issues)
	}
	detail, err := idx.db.GetEntity(ctx, epic.UID().String())
	if err != nil || len(detail.IncomingLinks) != 2 || detail.IncomingLinks[0].LinkType != domain.LinkTypeBelongsToEpic || detail.IncomingLinks[1].LinkType != domain.LinkTypeMentions ||
		len(detail.OutgoingLinks) != 3 || detail.OutgoingLinks[0].TargetUID != "demo:epic:EPIC-002" {
		t.Fatalf("epic edges: %+v %v", detail, err)
	}
	checkRebuild(t, idx)
}

func graphFixture(t *testing.T, projects ...string) (*Indexer, *fsrepo.Repository) {
	t.Helper()
	dir, repo, db := setupIndexerFixture(t)
	for _, id := range projects {
		_, _, err := repo.WriteProject(&domain.Project{ID: id, Prefix: strings.ToUpper(id), Title: id, Status: domain.ProjectStatusActive, CreatedAt: graphTime, UpdatedAt: graphTime})
		if err != nil {
			t.Fatal(err)
		}
	}
	idx, err := NewIndexer(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	return idx, repo
}

func graphDoc(project, id, body string) *domain.Doc {
	return &domain.Doc{Project: project, ID: "docs/" + id, Title: id, Body: body, Status: domain.DocStatusActive, CreatedAt: graphTime, UpdatedAt: graphTime}
}

func graphTicket(project, id string) *domain.Ticket {
	return &domain.Ticket{Project: project, ID: id, Title: id, Status: domain.TicketStatusReady, Priority: domain.TicketPriorityMedium, CreatedAt: graphTime, UpdatedAt: graphTime}
}

func graphAlias(scope, raw, target string) fsrepo.Alias {
	return fsrepo.Alias{ScopeSource: scope, Raw: raw, Kind: "path", RegisteredBy: "import", Target: target}
}

func graphFile(project, id, rel string) domain.ArtifactMeta {
	ticket := strings.ToUpper(project) + "-001"
	return domain.ArtifactMeta{ArtifactID: id, TicketUID: project + ":ticket:" + ticket, ProjectID: project, TicketID: ticket,
		Filename: filepath.Base(rel), RelSource: rel, Kind: domain.ArtifactKindReport, SizeBytes: 14, SHA256: markdown.ComputeRevision([]byte("artifact-bytes")),
		BlobPath: fmt.Sprintf("_artifacts/%s/%s/blobs/%s_%s", project, ticket, id, filepath.Base(rel)), CreatedAt: graphTime}
}

func graphReport(t *testing.T, idx *Indexer, project string, valid bool) *ValidationReport {
	t.Helper()
	report, err := idx.ValidateProject(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if report.Valid() != valid {
		t.Fatalf("expected valid=%v: %+v", valid, report.Issues)
	}
	return report
}

func graphSnapshot(t *testing.T, db *DB) []string {
	t.Helper()
	var snapshot []string
	for _, q := range []string{
		"SELECT * FROM link_occurrences ORDER BY source_uid,ordinal",
		"SELECT * FROM entity_links ORDER BY source_uid,target_uid,link_type",
		"SELECT * FROM project_aliases ORDER BY project_id,scope_source,normalized_path",
		"SELECT * FROM entity_headings ORDER BY entity_uid,slug",
		"SELECT * FROM artifact_definitions ORDER BY artifact_uid,pointer",
	} {
		rows, err := db.SQL().Query(q)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			args := make([]any, len(cols))
			for i := range values {
				args[i] = &values[i]
			}
			if err := rows.Scan(args...); err != nil {
				t.Fatal(err)
			}
			snapshot = append(snapshot, fmt.Sprintf("%#v", values))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return snapshot
}

func checkRebuild(t *testing.T, idx *Indexer) {
	t.Helper()
	ctx := context.Background()
	before := graphSnapshot(t, idx.db)
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := graphSnapshot(t, idx.db); !reflect.DeepEqual(before, got) {
		t.Fatalf("startup changed graph\n%v\n%v", before, got)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	if got := graphSnapshot(t, idx.db); !reflect.DeepEqual(before, got) {
		t.Fatalf("full reindex changed graph\n%v\n%v", before, got)
	}
}

func TestGraphPathHintsAndTechnicalNotation(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo")
	src := graphDoc("demo", "src", strings.Join([]string{
		"`GET /api/v1/events` `/mcp/harness` `embed.FS` `entity.updated`",
		"`docs/future/` [report](docs/missing.md)",
		"`report.csv` [event](entity.updated)",
	}, "\n"))
	if _, _, err := repo.WriteDoc(src); err != nil {
		t.Fatal(err)
	}
	writeArtifactFixture(t, repo.DataDir(), graphFile("demo", "art_report", "report.csv"), true)
	if _, _, err := repo.WriteAliases("demo", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "entity.updated", "demo:artifact:art_report"),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", false)
	want := map[string]string{
		"`docs/future/`": "unresolved_hint", "[report](docs/missing.md)": "missing_target",
	}
	if len(rep.Issues) != len(want) {
		t.Fatalf("unexpected issues: %+v", rep.Issues)
	}
	for _, issue := range rep.Issues {
		if issue.Line != 2 || issue.Code != want[issue.RawText] {
			t.Errorf("unexpected issue: %+v", issue)
		}
		delete(want, issue.RawText)
	}
	detail, err := idx.db.GetEntity(ctx, src.UID().String())
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.LinkOccurrences) != 4 {
		t.Fatalf("unexpected occurrences: %+v", detail.LinkOccurrences)
	}
	for _, l := range detail.LinkOccurrences[2:] {
		if l.TargetUID != "demo:artifact:art_report" {
			t.Errorf("unexpected target: %+v", l)
		}
	}
}

func TestGraphLateTargetsFragmentsAndRedirects(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "demo", "other")
	src := graphDoc("demo", "src", "[ADR-025](scrolls://projects/other/adr/ADR-025)\n[old](scrolls://projects/other/docs/old#%D1%8F-1)\n[old](scrolls://projects/other/docs/old#%D1%8F-1)\n\x60docs/future/\x60")
	if _, _, err := repo.WriteDoc(src); err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic("projects/other/_retired/run/docs/old.md", []byte("not active")); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 4 || rep.Issues[0].Code != "missing_target" || rep.Issues[0].Line != 1 || rep.Issues[0].Column != 1 || rep.Issues[0].LinkType != "mentions" {
		t.Fatalf("expected all occurrences: %+v", rep.Issues)
	}
	graphReport(t, idx, "other", true)
	detail, err := idx.db.GetEntity(ctx, src.UID().String())
	if err != nil || len(detail.OutgoingLinks) != 2 || !detail.OutgoingLinks[0].Broken || detail.OutgoingLinks[0].TargetUID != "other:adr:ADR-025" {
		t.Fatalf("initial graph: %+v %v", detail, err)
	}
	_, adrPath, err := repo.WriteADR(&domain.ADR{ID: "ADR-025", Project: "other", Title: "Decision", Status: domain.ADRStatusAccepted, CreatedAt: graphTime, UpdatedAt: graphTime})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, adrPath); err != nil {
		t.Fatal(err)
	}
	target := graphDoc("other", "new", "## Я")
	_, targetPath, err := repo.WriteDoc(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, targetPath); err != nil {
		t.Fatal(err)
	}
	rev, regPath, err := repo.WriteAliases("other", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "scrolls://projects/other/docs/old", target.UID().String()),
	}})
	if err != nil {
		t.Fatal(err)
	}
	idx.MarkDirty(regPath)
	if err := idx.ProcessDirty(ctx); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", false)
	if len(rep.Issues) != 3 || rep.Issues[0].Code != "missing_fragment" || rep.Issues[1].Fragment != "я-1" {
		t.Fatalf("fragments: %+v", rep.Issues)
	}
	back, err := idx.db.GetEntity(ctx, target.UID().String())
	if err != nil || len(back.IncomingLinks) != 1 || !back.IncomingLinks[0].Broken {
		t.Fatalf("bad backlink: %+v %v", back, err)
	}
	target.Body += "\n## Я"
	if _, _, err := repo.WriteDoc(target); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, targetPath); err != nil {
		t.Fatal(err)
	}
	rep = graphReport(t, idx, "demo", true)
	if len(rep.Issues) != 1 || rep.Issues[0].Code != "unresolved_hint" || rep.Issues[0].Severity != "warning" {
		t.Fatalf("warnings: %+v", rep.Issues)
	}
	after, err := idx.db.GetEntity(ctx, src.UID().String())
	if err != nil || after.Revision != detail.Revision || len(after.OutgoingLinks) != 2 || after.OutgoingLinks[1].Broken || after.OutgoingLinks[1].TargetUID != target.UID().String() {
		t.Fatalf("after: %+v %v", after, err)
	}
	var gotRev string
	var count int
	if err := idx.db.SQL().QueryRow("SELECT revision,(SELECT COUNT(*) FROM entities_fts) FROM project_aliases").Scan(&gotRev, &count); err != nil || count != 5 || gotRev != rev {
		t.Fatalf("aliases/fts: %d %q %v", count, gotRev, err)
	}
	checkRebuild(t, idx)
	if err := os.Remove(filepath.Join(repo.DataDir(), regPath)); err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, regPath); err != nil {
		t.Fatal(err)
	}
	back, err = idx.db.GetEntity(ctx, target.UID().String())
	if err != nil || len(back.IncomingLinks) != 0 {
		t.Fatalf("stale backlinks: %+v %v", back, err)
	}
	graphReport(t, idx, "demo", false)
}

func TestGraphScopedPathsExternalIDsAndHints(t *testing.T) {
	ctx := context.Background()
	idx, repo := graphFixture(t, "app", "old")
	for _, p := range []string{"app", "old"} {
		id := "APP-091"
		if p == "old" {
			id = "OLD-038"
		}
		ticket := graphTicket(p, id)
		ticket.ExternalSource, ticket.ExternalID = strPtr("legacy"), strPtr("EXT-027")
		if _, _, err := repo.WriteTicket(ticket); err != nil {
			t.Fatal(err)
		}
		src := graphDoc(p, "intro", "EXT-027 [раздел](../A%20B.md#тест)\nhttps://example.org/docs/ADR-999\n~~~\ncat docs/no\n~~~\n[local](#начало)\n## Начало")
		src.ExternalSource, src.ExternalID, src.SourcePath = strPtr("legacy"), strPtr("src"), strPtr("docs/more/index.md")
		if _, _, err := repo.WriteDoc(src); err != nil {
			t.Fatal(err)
		}
		d := graphDoc(p, "guide", "## Тест")
		if _, _, err := repo.WriteDoc(d); err != nil {
			t.Fatal(err)
		}
		if _, _, err := repo.WriteAliases(p, &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
			graphAlias("legacy", "docs/A B.md", d.UID().String()), graphAlias("*", "docs/A B.md", ticket.UID().String()),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	other := graphTicket("app", "APP-092")
	other.ExternalSource, other.ExternalID = strPtr("other"), strPtr("EXT-027")
	if _, _, err := repo.WriteTicket(other); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	graphReport(t, idx, "", true)
	for p, id := range map[string]string{"app": "APP-091", "old": "OLD-038"} {
		src, err := idx.db.GetEntity(ctx, p+":doc:docs/intro")
		if err != nil || len(src.OutgoingLinks) != 2 || src.OutgoingLinks[0].TargetUID != p+":doc:docs/guide" || src.OutgoingLinks[1].TargetUID != p+":ticket:"+id {
			t.Fatalf("scoped links: %+v %v", src, err)
		}
	}
	doc := graphDoc("app", "bad", "[outside](../../escape) [report](docs/missing.md) EXT-027")
	_, rel, err := repo.WriteDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, rel); err != nil {
		t.Fatal(err)
	}
	rep := graphReport(t, idx, "app", false)
	if len(rep.Issues) != 3 || rep.Issues[0].Code != "ambiguous_target" || len(rep.Issues[0].Candidates) != 2 || rep.Issues[1].Code != "invalid_path" || rep.Issues[2].Code != "missing_target" {
		t.Fatalf("issues: %+v", rep.Issues)
	}
	checkRebuild(t, idx)
}
