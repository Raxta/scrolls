package sqlite

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
)

func TestDocVersionsSurviveIndexRebuild(t *testing.T) {
	ctx := context.Background()
	dataDir, repo, db := setupIndexerFixture(t)
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	if _, _, err := repo.WriteProject(&domain.Project{ID: "demo", Prefix: "DEMO", Title: "Demo",
		Status: domain.ProjectStatusActive, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	doc := &domain.Doc{Project: "demo", ID: "docs/nested/report", Title: "Report", Status: domain.DocStatusActive,
		CreatedAt: now, UpdatedAt: now, Body: "oldtoken DEMO-404\n"}
	_, rel, err := repo.WriteDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	before, err := repo.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := NewIndexer(db, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	if exists, err := repo.Exists("projects/demo/_versions"); err != nil || exists {
		t.Fatal("reindex created history", err)
	}
	doc.Body = "newtoken\n"
	after, err := markdown.FormatDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := repo.PrepareDocVersion(doc.UID(), before, after, fsrepo.DocVersionChange{
		Timestamp: now, Actor: "author", Action: domain.ActionReplaceDocBody, RunID: "run", OperationID: "operation",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(rel, after); err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(plan, true); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The old FTS index contains the original text. Rebuild with a new database.
	filename := filepath.Join(repo.IndexDir(), "index.db")
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	idx, err = NewIndexer(db, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	sync, err := idx.FullReindex(ctx)
	if err != nil || sync.Indexed != 2 || sync.ValidationErrors != 0 {
		t.Fatal(sync, err)
	}
	report, err := idx.ValidateProject(ctx, "demo")
	if err != nil || !report.Valid() || report.TotalEntities != 2 {
		t.Fatal(report, err)
	}
	projects, err := db.ListProjectsWithStats(ctx)
	if err != nil || len(projects) != 1 || projects[0].DocCount != 1 {
		t.Fatal(projects, err)
	}
	docs, err := db.ListEntities(ctx, ListEntitiesOptions{Type: domain.EntityTypeDoc})
	if err != nil || len(docs) != 1 || docs[0].UID != doc.UID().String() {
		t.Fatal(docs, err)
	}
	current, err := db.GetEntity(ctx, doc.UID().String())
	if err != nil || len(current.OutgoingLinks) != 0 || current.Revision != plan.Version.Revision {
		t.Fatal(current, err)
	}
	for token, want := range map[string]int{"oldtoken": 0, "newtoken": 1} {
		matches, err := db.SearchFTS(ctx, SearchOptions{Query: token})
		if err != nil || len(matches) != want {
			t.Fatal(token, matches, err)
		}
	}
	_, original, err := repo.ReadDocVersion(doc.UID(), plan.Previous.VersionID)
	if err != nil || !bytes.Equal(original, before) {
		t.Fatal("lost original version", err)
	}

	dir := path.Join("projects", "demo", fsrepo.DirDocVersions, doc.ID+".history")
	if err := repo.WriteFileAtomic(path.Join(dir, plan.Previous.VersionID+".snapshot"), after); err != nil {
		t.Fatal(err)
	}
	missing, err := repo.ResolvePath(path.Join(dir, plan.Version.VersionID+".snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"demo", ""} {
		report, err = idx.ValidateProject(ctx, project)
		if err != nil || report.Valid() || len(report.Issues) != 2 {
			t.Fatal(report, err)
		}
		want := map[string]string{plan.Previous.VersionID: "invalid_doc_snapshot", plan.Version.VersionID: "missing_doc_snapshot"}
		for _, issue := range report.Issues {
			if issue.Category != "doc_history" || issue.UID != doc.UID().String() || issue.Code != want[issue.VersionID] {
				t.Fatal(issue)
			}
			delete(want, issue.VersionID)
		}
		if len(want) != 0 {
			t.Fatal("omitted affected versions", want)
		}
	}
	other, err := idx.ValidateProject(ctx, "other")
	if err != nil || !other.Valid() {
		t.Fatal("history leaked into another project", other, err)
	}
}
