package app

import (
	"reflect"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

func TestDocBatchReviewSections(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		decision            bool
		want                []DocSectionChange
	}{
		{"one result", "## Results\nPASS\n### Details\nkeep", "## Results\n### Details\nkeep", true,
			[]DocSectionChange{{Heading: "Results", Line: 1, Change: "emptied"}}},
		{"setext", "Results\n-------\nPASS", "Results\n-------", true,
			[]DocSectionChange{{Heading: "Results", Line: 1, Change: "emptied"}}},
		{"removed section", "## Findings\nOK\n## More\nkeep", "## More\nkeep", true,
			[]DocSectionChange{{Heading: "Findings", Line: 1, Change: "removed"}}},
		{"empty section", "## Empty\n## More\nkeep", "## More\nkeep", false,
			[]DocSectionChange{{Heading: "Empty", Line: 1, Change: "removed"}}},
		{"fenced code", "~~~md\n## Example\ntext\n~~~", "keep", false, nil},
		{"shadowed heading", "<a id=\"test\"></a>\n## Test\nOK", "<a id=\"test\"></a>\n## Test", true,
			[]DocSectionChange{{Heading: "Test", Line: 2, Change: "emptied"}}},
		{"duplicate text", "## A\nPASS\n## B\nPASS", "## C\nPASS", true,
			[]DocSectionChange{{Heading: "A", Line: 1, Change: "removed"}, {Heading: "B", Line: 3, Change: "removed"}}},
		{"duplicate headings", "## A\nPASS\n## A\nFAIL", "## A\nPASS", true,
			[]DocSectionChange{{Heading: "A", Line: 3, Change: "removed"}}},
		{"first duplicate empty", "## A\n## A\nPASS", "## A\nPASS", false,
			[]DocSectionChange{{Heading: "A", Line: 1, Change: "removed"}}},
		{"first duplicate removed", "## A\nFAIL\n## A\nPASS", "## A\nPASS", true,
			[]DocSectionChange{{Heading: "A", Line: 1, Change: "removed"}}},
		{"partial section", "## A\nPASS\nFAIL", "## A\nPASS", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var page DocBatchPage
			page.reviewSections(tc.before, tc.after)
			if page.NeedsDecision != tc.decision || !reflect.DeepEqual(page.Sections, tc.want) {
				t.Fatalf("sections: %+v, decision: %t", page.Sections, page.NeedsDecision)
			}
		})
	}
}

func TestDocBatchPlanLinks(t *testing.T) {
	ctx, env := t.Context(), newTestEnv(t)
	project := createDefaultProject(t, env)
	create := func(id, body string) *domain.Doc {
		doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: project.ID, DocID: id, Title: id, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	target := create("docs/target", "## Old\nresult")
	source := create("docs/source", "[test](docs/target.md#old)\n[known](#absent)")
	batch := &fsrepo.DocBatch{Project: project.ID, BatchID: "memory", Status: fsrepo.DocBatchStaged}
	build := func() *DocBatchPlan {
		t.Helper()
		unlock := env.svc.locks.LockAll()
		defer unlock()
		if err := env.repo.SaveDocBatch(batch, true); err != nil {
			t.Fatal(err)
		}
		plan, err := env.svc.buildDocBatchPlan(ctx, domain.RoleHarness, batch, nil)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	rename := fsrepo.NewDocProposal(target.UID().String(), target.Revision, "## New\nresult", "")
	batch.Docs = []fsrepo.DocProposal{rename}
	blocked := build()
	if blocked.Ready || len(blocked.Docs[0].Links) != 1 || blocked.Docs[0].Links[0].SourceUID != source.UID().String() ||
		blocked.Docs[0].Links[0].Reason != "missing_fragment" || blocked.Docs[0].Links[0].Change != "new_issue" {
		t.Fatalf("incoming link not checked: %+v", blocked)
	}
	fixed := "[test](docs/target.md#new)\n\n[renamed label](#absent)"
	batch.Docs = []fsrepo.DocProposal{fsrepo.NewDocProposal(source.UID().String(), source.Revision, fixed, ""), rename}
	ready := build()
	if !ready.Ready || ready.PlanID == blocked.PlanID || len(ready.Docs[0].Links) != 2 ||
		ready.Docs[0].Links[0].Change != "existing_issue" || ready.Docs[0].Links[1].Change != "removed" ||
		len(ready.Docs[1].Sections) != 1 || ready.Docs[1].Sections[0].Change != "renamed" {
		t.Fatalf("coordinated rename: %+v", ready)
	}
	batch.Docs[0] = fsrepo.NewDocProposal(source.UID().String(), source.Revision, fixed+"\n[more](#absent)\n[bad](docs/missing.md)", "")
	broken := build()
	if broken.Ready || len(broken.Docs[0].Links) != 4 || broken.Docs[0].Links[1].Change != "new_issue" ||
		broken.Docs[0].Links[2].Reason != "missing_target" {
		t.Fatalf("new errors: %+v", broken)
	}
	mixed := create("docs/mixed", "docs/missing.md\n[link](docs/missing.md)")
	batch.Docs = []fsrepo.DocProposal{fsrepo.NewDocProposal(mixed.UID().String(), mixed.Revision,
		"[link](docs/missing.md)\ndocs/missing.md", "")}
	if reordered := build(); !reordered.Ready || len(reordered.Docs[0].Links) != 2 ||
		reordered.Docs[0].Links[0].Change != "existing_issue" || reordered.Docs[0].Links[1].Change != "existing_issue" {
		t.Fatalf("reordering a hint and an explicit link created an issue: %+v", reordered)
	}
	if _, err := env.repo.ReadDocBatch(project.ID, batch.BatchID); err == nil {
		t.Fatal("in-memory preview persisted a batch")
	}
}
