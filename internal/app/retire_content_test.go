package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

func TestRetireHintsAreNotNavigation(t *testing.T) {
	env := newTestEnv(t)
	req := retirementFixture(t, env, 1)
	const link = "[target](scrolls://projects/scrolls/docs/target)"
	batch := ImportBatchRequest{Caller: req.Caller, ProjectID: req.ProjectID, Docs: []ImportDocItem{
		{DocID: "docs/technical", Title: "Technical term", Tags: []string{"reference"}, Body: link + "\n\nSHA-256"},
		{DocID: "docs/local", Title: "Example", Tags: []string{"reference"}, Body: link + "\n\n`C:\\demo\\server`"},
	}}
	got, err := env.svc.ImportBatch(t.Context(), batch)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got.Docs {
		req.Docs = append(req.Docs, RetireDoc{DocUID: d.UID().String(), TargetUID: req.Docs[0].TargetUID})
	}
	plan := previewRetirement(t, env.svc, &req)
	for _, p := range plan.Docs {
		if p.DocUID == "scrolls:doc:docs/legacy/p0" {
			if len(p.Blockers) != 0 {
				t.Fatalf("single link: %+v", p)
			}
		} else if !slices.Contains(p.Blockers, "unique_content") || !slices.Equal(p.HiddenContent.TextLines, []int{3}) {
			t.Fatalf("technical content: %+v", p)
		}
	}
}

func retirementPNG(t *testing.T, env *testEnv, project string) *CollectTicketArtifactsResult {
	t.Helper()
	ctx := t.Context()
	c := harnessCaller()
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: c, ProjectID: project, Title: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(env.workspaceDir, "screen.png"), []byte("\x89PNG\r\n\x1a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	files, err := env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller: c, ProjectID: project, TicketID: ticket.ID, ExpectedRevision: ticket.Revision,
		Mode: artifacts.ModeCopy, Items: []artifacts.CollectItem{{Path: "screen.png", Caption: "Preview"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestRetireViewMembersChanged(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	req := retirementFixture(t, env, 1)
	files := retirementPNG(t, env, req.ProjectID)
	owner := files.Ticket
	png := files.Artifacts[0]
	next, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: req.Caller, ProjectID: req.ProjectID, Title: "New owner"})
	if err != nil {
		t.Fatal(err)
	}
	views := []fsrepo.View{
		{ViewID: "filtered", Kind: "gallery", Filter: &fsrepo.ViewFilter{OwnerUID: owner.UID().String()}},
		{ViewID: "fixed", Kind: "gallery", UIDs: []string{png.UID().String()}},
	}
	if _, err = env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: req.Caller, ProjectID: req.ProjectID, Views: views}); err != nil {
		t.Fatal(err)
	}
	var plans []RetireDocsRequest
	for _, view := range views {
		r := req
		r.Docs = []RetireDoc{{DocUID: req.Docs[0].DocUID, ViewURI: view.URI(req.ProjectID)}}
		plan := previewRetirement(t, env.svc, &r)
		if plan.Docs[0].ViewMembersChecksum == "" || len(plan.Bindings) != 0 {
			t.Fatal(plan)
		}
		plans = append(plans, r)
	}
	_, err = env.svc.RebindArtifacts(ctx, RebindArtifactsRequest{
		Caller: req.Caller, ProjectID: req.ProjectID, ArtifactIDs: []string{png.ArtifactID},
		OwnerUID: owner.UID().String(), ExpectedRevision: owner.Revision,
		NewOwnerUID: next.UID().String(), ExpectedOwnerRevision: next.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The filtered gallery is empty. The fixed gallery still lists the
	// same file, but its owner changed. Neither plan is current.
	before := env.auditLog.LastID()
	for _, plan := range plans {
		_, err = env.svc.RetireDocs(ctx, plan)
		de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
		if de.Details["reason"] != "stale_plan" {
			t.Fatal(de)
		}
	}
	doc, err := env.svc.GetEntity(ctx, req.Docs[0].DocUID)
	if err != nil || doc.UID != req.Docs[0].DocUID || doc.Revision != plans[0].Docs[0].ExpectedRevision || before != env.auditLog.LastID() {
		t.Fatalf("stale plan changed the project: %+v, %v", doc, err)
	}
}

func TestRetireReviewedArtifactPointer(t *testing.T) {
	env := newTestEnv(t)
	ctx := t.Context()
	c := harnessCaller()
	project := createDefaultProject(t, env)
	files := retirementPNG(t, env, project.ID)
	file, ticket := files.Artifacts[0], files.Ticket
	body := fmt.Sprintf("[Preview](scrolls://projects/scrolls/artifacts/%s)\n\n[Owner](scrolls://projects/scrolls/tickets/%s)\n\nscreen.png, %d bytes, SHA-256 %s", file.ArtifactID, ticket.ID, file.SizeBytes, file.SHA256)
	imported, err := env.svc.ImportBatch(ctx, ImportBatchRequest{Caller: c, ProjectID: project.ID, Docs: []ImportDocItem{{
		DocID: "docs/screen", Title: "Screen", ExternalSource: ptrStr("repo"), ExternalID: ptrStr("navigation/screen"), Body: body,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	doc := imported.Docs[0]
	req := RetireDocsRequest{Caller: c, ProjectID: project.ID, DryRun: true, Docs: []RetireDoc{{
		DocUID: doc.UID().String(), ExpectedRevision: doc.Revision, TargetUID: file.UID().String(),
	}}}
	check := func(blocker string) RetireDocPlan {
		t.Helper()
		before := env.auditLog.LastID()
		got, err := env.svc.RetireDocs(ctx, req)
		if err != nil || got.State != "blocked" || !slices.Contains(got.Docs[0].Blockers, blocker) || env.auditLog.LastID() != before {
			t.Fatalf("want %s, got %+v, %v", blocker, got, err)
		}
		return got.Docs[0]
	}
	initial := check("unique_content")
	item := &req.Docs[0]
	item.ContentReview = &RetireContentReview{Decision: "preserve_snapshot", Reason: "Checked the image metadata", ExpectedBodySHA256: initial.BodySHA256}
	item.TargetUID = "scrolls:adr:ADR-999"
	check("missing_target")
	item.TargetUID = file.UID().String()
	attachment := attachRetireFile(t, env, item)
	item.NewOwnerUID = ""
	check("missing_owner")
	item.NewOwnerUID, item.ExpectedOwnerRevision = project.UID().String(), project.Revision
	before := env.auditLog.LastID()
	plan := previewRetirement(t, env.svc, &req)
	p := plan.Docs[0]
	if plan.Partial || len(p.Artifacts) != 1 || p.TargetRevision != file.SHA256 || p.TargetOwnerUID != ticket.UID().String() ||
		p.TargetOwnerRevision != files.Ticket.Revision || env.auditLog.LastID() != before {
		t.Fatalf("plan: %+v", plan)
	}
	a := p.Artifacts[0]
	if a.PreviousOwnerUID != p.DocUID || a.NewOwnerUID != project.UID().String() || a.ArtifactID != attachment.ArtifactID ||
		a.SHA256 != attachment.SHA256 || a.SizeBytes != attachment.SizeBytes {
		t.Fatal(a)
	}
	// The blob and its UID remain the same when its owner changes.
	_, err = env.svc.RebindArtifacts(ctx, RebindArtifactsRequest{
		Caller: c, ProjectID: project.ID, ArtifactIDs: []string{file.ArtifactID},
		OwnerUID: ticket.UID().String(), ExpectedRevision: files.Ticket.Revision,
		NewOwnerUID: project.UID().String(), ExpectedOwnerRevision: project.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.RetireDocs(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	stillOwned, err := env.svc.ListEntityArtifacts(ctx, item.DocUID)
	if err != nil || len(stillOwned) != 1 || stillOwned[0].ArtifactID != attachment.ArtifactID {
		t.Fatalf("unexpected transfer: %v %v", stillOwned, err)
	}
	req.DryRun, req.ExpectedPlanChecksum = true, ""
	// No stored incoming edge protects these external bookmarks.
	plan = previewRetirement(t, env.svc, &req)
	done, err := env.svc.RetireDocs(ctx, req)
	if err != nil || done.Partial || len(plan.Docs[0].Incoming) != 0 {
		t.Fatalf("retire image pointer: %+v %v", done, err)
	}
	for _, address := range plan.Docs[0].Addresses {
		got, err := env.svc.GetEntityAt(ctx, project.ID, "", address)
		if err != nil || got.UID != file.UID().String() {
			t.Fatalf("image bookmark %s: %+v %v", address, got, err)
		}
	}
	if _, err := env.svc.RollbackRetiredDocs(ctx, RollbackRetiredDocsRequest{Caller: c, OperationID: done.OperationID}); err != nil {
		t.Fatal(err)
	}
	req.DryRun, req.ExpectedPlanChecksum = true, ""
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{Caller: c, ProjectID: project.ID, DocID: "docs/source", Title: "Source", Body: "[see](" + p.OldURI + "#missing)"})
	if err != nil {
		t.Fatal(err)
	}
	fragment := check("missing_fragment")
	if len(fragment.Incoming) != 1 || fragment.Incoming[0].Fragment != "missing" {
		t.Fatal(fragment)
	}
	blob, err := env.vault.ResolveBlobPath(file.BlobPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(blob); err != nil {
		t.Fatal(err)
	}
	check("missing_blob")
}

func TestRetireReviewCannotClearChangedSinceImport(t *testing.T) {
	env := newTestEnv(t)
	req := retirementFixture(t, env, 1)
	plan := previewRetirement(t, env.svc, &req)
	item := &req.Docs[0]
	if item.ContentReview != nil || len(plan.Docs[0].UniqueContentReasons) > 0 {
		t.Fatal(plan)
	}
	original := item.ExpectedRevision
	updated, err := env.svc.AppendDoc(t.Context(), AppendDocRequest{
		Caller: req.Caller, ProjectID: req.ProjectID, DocID: "docs/legacy/p0", ExpectedRevision: original, Content: "New notes",
	})
	if err != nil {
		t.Fatal(err)
	}
	item.ContentReview = &RetireContentReview{Decision: "preserve_snapshot", ExpectedBodySHA256: plan.Docs[0].BodySHA256, Reason: "Checked the pointer"}
	_, err = env.svc.RetireDocs(t.Context(), req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.DryRun, req.ExpectedPlanChecksum = true, ""
	item.ExpectedRevision = updated.Revision
	_, err = env.svc.RetireDocs(t.Context(), req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	review := item.ContentReview
	item.ContentReview = nil
	changed, err := env.svc.RetireDocs(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	review.ExpectedBodySHA256 = changed.Docs[0].BodySHA256
	item.ContentReview = review
	checked, err := env.svc.RetireDocs(t.Context(), req)
	if err != nil || checked.State != "blocked" || !slices.Equal(checked.Docs[0].Blockers, []string{"changed_since_import"}) ||
		checked.Docs[0].ImportedRevision != original || checked.Docs[0].ExpectedRevision != updated.Revision {
		t.Fatalf("changed: %+v %v", checked, err)
	}
}
