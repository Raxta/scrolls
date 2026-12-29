package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func retirementFixture(t *testing.T, env *testEnv, n int) RetireDocsRequest {
	t.Helper()
	ctx := t.Context()
	createDefaultProject(t, env)
	target, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: "scrolls", DocID: "docs/target", Title: "Target", Body: "## Section\nSome text"})
	if err != nil {
		t.Fatal(err)
	}
	batch := ImportBatchRequest{Caller: harnessCaller(), ProjectID: "scrolls"}
	req := RetireDocsRequest{Caller: harnessCaller(), ProjectID: "scrolls", DryRun: true}
	for i := range n {
		id := fmt.Sprintf("docs/legacy/p%d", i)
		batch.Docs = append(batch.Docs, ImportDocItem{DocID: id, Title: "Oldpointer", ExternalSource: ptrStr("repo"), ExternalID: ptrStr("navigation/" + id), Tags: []string{"reference"}, Body: "[target](scrolls://projects/scrolls/docs/target)"})
		req.Docs = append(req.Docs, RetireDoc{DocUID: "scrolls:doc:" + id, TargetUID: target.UID().String()})
	}
	if _, err := env.svc.ImportBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	return req
}

func previewRetirement(t *testing.T, s *AppService, req *RetireDocsRequest) *RetireDocsResult {
	t.Helper()
	req.DryRun = true
	plan, err := s.RetireDocs(t.Context(), *req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.State != "planned" || plan.PlanChecksum == "" {
		t.Fatalf("plan: %+v", plan)
	}
	req.DryRun = false
	req.ExpectedPlanChecksum = plan.PlanChecksum
	req.ExpectedAliasesRevision = &plan.AliasesRevision
	for i := range req.Docs {
		for _, p := range plan.Docs {
			if p.DocUID == req.Docs[i].DocUID {
				req.Docs[i] = p.RetireDoc
			}
		}
	}
	return plan
}

func attachRetireFile(t *testing.T, env *testEnv, p *RetireDoc) domain.ArtifactMeta {
	t.Helper()
	uid, err := domain.ParseEntityUID(p.DocUID)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := env.repo.ReadDoc(uid.Project, uid.LocalID)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(env.workspaceDir, "picture.txt")
	if err = os.WriteFile(file, []byte("attached"), 0644); err != nil {
		t.Fatal(err)
	}
	collected, err := env.svc.CollectEntityArtifacts(t.Context(), CollectEntityArtifactsRequest{Mode: artifacts.ModeCopy, Caller: harnessCaller(), EntityUID: p.DocUID, ExpectedRevision: d.Revision, Items: []artifacts.CollectItem{{Path: "picture.txt", Caption: "Diagram"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(file); err != nil {
		t.Fatal(err)
	}
	p.NewOwnerUID = "scrolls:project:scrolls"
	return collected.Artifacts[0]
}

func reopenRetirement(t *testing.T, env *testEnv) *AppService {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(env.repo.IndexDir(), "rebuilt.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	idx, err := sqlite.NewIndexer(db, env.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	log, err := audit.NewLogger(ctx, env.dataDir, db)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(Config{Repo: env.repo, Vault: env.vault, DB: db, Indexer: idx, AuditLog: log})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRetireDocsRestartAndRollback(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	req := retirementFixture(t, env, 2)
	a := attachRetireFile(t, env, &req.Docs[0])
	proj, err := env.svc.CreateProject(ctx, CreateProjectRequest{Caller: harnessCaller(), ID: "other", Prefix: "OTHER", Title: "Other", WorkspaceRoot: env.workspaceDir})
	if err != nil {
		t.Fatal(err)
	}
	oldURI := "scrolls://projects/scrolls/docs/legacy/p0"
	src, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: proj.ID, DocID: "docs/src", Title: "Source", Body: "[first](" + oldURI + "#section)\n[second](" + oldURI + ")"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: harnessCaller(), ProjectID: "scrolls", Aliases: []AliasChange{{Raw: "legacy/file.md", TargetUID: req.Docs[0].DocUID}}, Views: []fsrepo.View{{ViewID: "files", Kind: "files", Filter: &fsrepo.ViewFilter{OwnerUID: "scrolls:project:scrolls"}}}})
	if err != nil {
		t.Fatal(err)
	}
	req.Docs[1].TargetUID = ""
	req.Docs[1].ViewURI = "scrolls://projects/scrolls/views/files"
	original, raw, err := env.repo.ReadDoc("scrolls", "docs/legacy/p0")
	if err != nil {
		t.Fatal(err)
	}
	history, err := env.repo.ListDocVersions(original.UID())
	if err != nil || len(history) != 1 || history[0].Action != domain.ActionImportBatch {
		t.Fatalf("import history: %+v %v", history, err)
	}
	_, regBefore, err := env.repo.ReadAliases("scrolls")
	if err != nil {
		t.Fatal(err)
	}
	last := env.auditLog.LastID()
	plan := previewRetirement(t, env.svc, &req)
	if plan.Partial || len(plan.Docs[0].Incoming) != 2 || plan.Docs[0].Incoming[0].Fragment != "section" || len(plan.Docs[1].Incoming) != 0 || len(plan.Bindings) != 1 || env.auditLog.LastID() != last {
		t.Fatalf("preview: %+v", plan)
	}
	if ok, err := env.repo.Exists("projects/scrolls/_retired"); ok || err != nil {
		t.Fatalf("dry_run wrote snapshots: %v", err)
	}
	done, err := env.svc.RetireDocs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if done.OperationID != plan.OperationID || done.State != "applied" {
		t.Fatalf("apply: %+v", done)
	}
	snap, err := env.repo.ReadFile(path.Join("projects/scrolls/_retired", done.OperationID, "docs/legacy/p0.md"))
	if err != nil || !bytes.Equal(snap, raw) {
		t.Fatalf("snapshot: %v", err)
	}
	svc := reopenRetirement(t, env)
	_, err = svc.GetRetiredDoc(ctx, domain.RoleHarness, "", done.OperationID, "")
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	_, err = svc.GetRetiredDoc(ctx, domain.RoleAgent, "", done.OperationID, req.Docs[0].DocUID)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	for _, item := range req.Docs {
		d, err := svc.GetRetiredDoc(ctx, domain.RoleHarness, "scrolls", done.OperationID, item.DocUID)
		if err != nil || d.UID().String() != item.DocUID || d.Revision != item.ExpectedRevision {
			t.Fatalf("wrong snapshot for %s: %+v %v", item.DocUID, d, err)
		}
	}
	for _, key := range []string{oldURI, req.Docs[0].DocUID, "docs/legacy/p0", "docs/legacy/p0.md", "legacy/file.md"} {
		got, err := svc.GetEntityAt(ctx, "scrolls", "", key)
		if err != nil || got.UID != req.Docs[0].TargetUID {
			t.Fatalf("%s -> %+v %v", key, got, err)
		}
	}
	view, err := svc.GetEntity(ctx, plan.Docs[1].OldURI)
	if err != nil || view.View == nil || !slices.Equal(view.View.UIDs, []string{a.UID().String()}) {
		t.Fatalf("view: %+v %v", view, err)
	}
	files, err := svc.ListEntityArtifacts(ctx, req.Docs[0].NewOwnerUID)
	if err != nil || len(files) != 1 || files[0].ArtifactID != a.ArtifactID || files[0].BlobPath != a.BlobPath || files[0].SHA256 != a.SHA256 || files[0].RelSource != a.RelSource || files[0].Caption != a.Caption || files[0].SizeBytes != a.SizeBytes {
		t.Fatalf("project files: %+v %v", files, err)
	}
	file, err := svc.GetEntity(ctx, a.UID().String())
	if err != nil || file.OwnerUID != req.Docs[0].NewOwnerUID || file.ContentURL == "" {
		t.Fatalf("artifact: %+v %v", file, err)
	}
	results, err := svc.Search(ctx, sqlite.SearchOptions{Project: "scrolls", Query: "Oldpointer"})
	if err != nil || len(results) != 0 {
		t.Fatalf("retired docs in FTS: %v %v", results, err)
	}
	docs, err := svc.ListEntities(ctx, sqlite.ListEntitiesOptions{Project: "scrolls", Type: domain.EntityTypeDoc})
	if err != nil || len(docs) != 1 {
		t.Fatalf("active docs: %v %v", docs, err)
	}
	source, err := svc.GetEntity(ctx, src.UID().String())
	if err != nil || source.Revision != src.Revision || source.LinkOccurrences[0].TargetUID != req.Docs[0].TargetUID || source.LinkOccurrences[0].Broken {
		t.Fatalf("cross-project graph: %+v %v", source, err)
	}
	_, err = svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: "scrolls", DocID: "docs/legacy/p0", Title: "Reused"})
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	_, err = svc.ImportBatch(ctx, ImportBatchRequest{Caller: Caller{Role: domain.RoleHarness, Actor: "test", RunID: "reuse"}, ProjectID: "scrolls", Docs: []ImportDocItem{{DocID: "docs/legacy/p0", Title: "Reused"}}})
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	undo := RollbackRetiredDocsRequest{Caller: harnessCaller(), ProjectID: "scrolls", OperationID: done.OperationID, DryRun: true}
	before := svc.auditLog.LastID()
	preview, err := svc.RollbackRetiredDocs(ctx, undo)
	if err != nil || len(preview.Documents) != 2 || len(preview.Bindings) != 1 || preview.Bindings[0].NewOwner != req.Docs[0].DocUID || svc.auditLog.LastID() != before {
		t.Fatalf("restore preview: %+v %v", preview, err)
	}
	undo.DryRun = false
	for range 2 {
		result, err := svc.RollbackRetiredDocs(ctx, undo)
		if err != nil || result.State != "rolled_back" || svc.auditLog.LastID() != before+1 {
			t.Fatalf("rollback: %+v %v", result, err)
		}
	}
	_, restored, err := env.repo.ReadDoc("scrolls", "docs/legacy/p0")
	if err != nil || !bytes.Equal(raw, restored) {
		t.Fatal("document bytes changed", err)
	}
	restoredHistory, err := env.repo.ListDocVersions(original.UID())
	if err != nil || !slices.Equal(history, restoredHistory) {
		t.Fatalf("rollback changed history: %+v %v", restoredHistory, err)
	}
	_, restored, err = env.repo.ReadAliases("scrolls")
	if err != nil || !bytes.Equal(regBefore, restored) {
		t.Fatal("registry bytes changed", err)
	}
	files, err = svc.ListEntityArtifacts(ctx, req.Docs[0].DocUID)
	if err != nil || len(files) != 1 || files[0].ArtifactID != a.ArtifactID {
		t.Fatalf("restored: %v %v", files, err)
	}
	source, err = svc.GetEntity(ctx, src.UID().String())
	if err != nil || source.LinkOccurrences[0].TargetUID != req.Docs[0].DocUID {
		t.Fatalf("restored graph: %v %v", source, err)
	}
	again, err := svc.RetireDocs(ctx, req)
	if err != nil || again.OperationID == done.OperationID {
		t.Fatalf("reapply: %+v %v", again, err)
	}
}

func TestRetirementPartialAndDiscovery(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	req := retirementFixture(t, env, 4)
	discover := RetireDocsRequest{Caller: req.Caller, ProjectID: req.ProjectID, DryRun: true, Prefix: "navigation/", NameMask: "p*.md", Tag: "reference"}
	found, err := env.svc.RetireDocs(ctx, discover)
	if err != nil || len(found.Docs) != 4 || len(found.Docs[0].Blockers) == 0 {
		t.Fatalf("candidates: %+v %v", found, err)
	}
	discover.DryRun = false
	_, err = env.svc.RetireDocs(ctx, discover)
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	_, err = env.svc.AppendDoc(ctx, AppendDocRequest{Caller: req.Caller, ProjectID: req.ProjectID, DocID: "docs/legacy/p1", ExpectedRevision: found.Docs[1].ExpectedRevision, Content: "Personal note"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.CreateDoc(ctx, CreateDocRequest{Caller: req.Caller, ProjectID: req.ProjectID, DocID: "docs/source", Title: "source", Body: "[see](docs/legacy/p2.md#missing)"})
	if err != nil {
		t.Fatal(err)
	}
	attachRetireFile(t, env, &req.Docs[3])
	req.Docs[3].NewOwnerUID = "other:project:other"
	plan := previewRetirement(t, env.svc, &req)
	for i, reason := range []string{"changed_since_import", "missing_fragment", "missing_owner"} {
		if !slices.Contains(plan.Docs[i+1].Blockers, reason) {
			t.Fatalf("missing %s: %+v", reason, plan)
		}
	}
	if !slices.Contains(plan.Docs[1].Blockers, "unique_content") {
		t.Fatal(plan)
	}
	done, err := env.svc.RetireDocs(ctx, req)
	if err != nil || !done.Partial || done.ResumeFrom != req.Docs[1].DocUID {
		t.Fatalf("partial: %+v %v", done, err)
	}
	for i := range req.Docs {
		if plan.Docs[i].DocUID != req.Docs[i].DocUID || done.Docs[i].DocUID != req.Docs[i].DocUID ||
			i == 0 && (plan.Docs[i].State != "planned" || done.Docs[i].State != "applied") ||
			i != 0 && (plan.Docs[i].State != "blocked" || done.Docs[i].State != "blocked") {
			t.Fatalf("unexpected partial result: %+v", done.Docs[i])
		}
		ok, err := env.repo.Exists(fmt.Sprintf("projects/scrolls/docs/legacy/p%d.md", i))
		if err != nil || ok != (i != 0) {
			t.Fatalf("doc %d: %v %v", i, ok, err)
		}
	}
}

func TestRetirementIndexFailure(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	req := retirementFixture(t, env, 1)
	plan := previewRetirement(t, env.svc, &req)
	if _, err := env.db.SQL().Exec("CREATE TRIGGER fail_redirect BEFORE INSERT ON project_aliases BEGIN SELECT RAISE(FAIL,'index fault'); END"); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.RetireDocs(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if de.Details["disk_saved"] != true || de.Details["operation_id"] != plan.OperationID || env.indexer.DirtyCount() == 0 {
		t.Fatal(de)
	}
	if _, err = env.db.SQL().Exec("DROP TRIGGER fail_redirect"); err != nil {
		t.Fatal(err)
	}
	if err = env.indexer.ProcessDirty(ctx); err != nil {
		t.Fatal(err)
	}
	item, err := env.svc.GetEntity(ctx, req.Docs[0].DocUID)
	if err != nil || item.UID != req.Docs[0].TargetUID {
		t.Fatalf("redirect: %+v %v", item, err)
	}
}

func TestRebindProtectsEvidence(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: p.ID, Title: "Proof", RequiresEvidence: true})
	if err != nil {
		t.Fatal(err)
	}
	var items []artifacts.CollectItem
	for _, file := range []string{"a.txt", "b.txt"} {
		if err = os.WriteFile(filepath.Join(env.workspaceDir, file), []byte(file), 0644); err != nil {
			t.Fatal(err)
		}
		items = append(items, artifacts.CollectItem{Path: file})
	}
	result, err := env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{Caller: harnessCaller(), ProjectID: p.ID, TicketID: ticket.ID, ExpectedRevision: ticket.Revision, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	first, second := result.Artifacts[0], result.Artifacts[1]
	move := RebindArtifactsRequest{Caller: agentCaller(), ProjectID: p.ID, OwnerUID: ticket.UID().String(), ExpectedRevision: result.Ticket.Revision, NewOwnerUID: p.UID().String(), ExpectedOwnerRevision: p.Revision, ArtifactIDs: []string{first.ArtifactID, second.ArtifactID}, DryRun: true}
	_, err = env.svc.RebindArtifacts(ctx, move)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	move.Caller = harnessCaller()
	_, err = env.svc.RebindArtifacts(ctx, move)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	move.ArtifactIDs = move.ArtifactIDs[:1]
	move.ExpectedOwnerRevision = "wrong"
	_, err = env.svc.RebindArtifacts(ctx, move)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	move.ExpectedOwnerRevision = p.Revision
	move.DryRun = false
	if _, err = env.svc.RebindArtifacts(ctx, move); err != nil {
		t.Fatal(err)
	}
	events, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{Action: "rebind_artifacts"})
	if err != nil || len(events) != 1 || !bytes.Contains([]byte(fmt.Sprint(events[0].Details["bindings"])), []byte(ticket.UID().String())) {
		t.Fatalf("audit: %+v %v", events, err)
	}
	move.ArtifactIDs = []string{second.ArtifactID}
	_, err = env.svc.RebindArtifacts(ctx, move)
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	current, _, err := env.repo.ReadTicket(p.ID, ticket.ID)
	if err != nil || current.Revision != result.Ticket.Revision {
		t.Fatal("worklog changed", err)
	}
	stored, err := env.vault.ReadTicketManifest(p.ID, ticket.ID)
	if err != nil || len(stored) != 1 || stored[0].ArtifactID != second.ArtifactID {
		t.Fatal(stored, err)
	}
	move.OwnerUID, move.NewOwnerUID = move.NewOwnerUID, move.OwnerUID
	move.ExpectedRevision, move.ExpectedOwnerRevision = move.ExpectedOwnerRevision, move.ExpectedRevision
	move.ArtifactIDs = []string{first.ArtifactID}
	if _, err = env.svc.RebindArtifacts(ctx, move); err != nil {
		t.Fatal(err)
	}
	stored, err = env.vault.ReadTicketManifest(p.ID, ticket.ID)
	if err != nil || len(stored) != 2 {
		t.Fatal(stored, err)
	}
}

func TestRetirementMigrationScale(t *testing.T) {
	if testing.Short() {
		t.Skip("large migration fixture")
	}
	env := newTestEnv(t)
	ctx := t.Context()
	req := retirementFixture(t, env, 401+5)
	collect := CollectArtifactsBatchRequest{ProjectID: req.ProjectID, Caller: req.Caller}
	var views []fsrepo.View
	const owner = "scrolls:project:scrolls"
	for i, count := range []int{17, 292, 5, 0, 0} {
		p := &req.Docs[401+i]
		id := fmt.Sprintf("collection-%d", i)
		p.ViewURI, p.TargetUID = "scrolls://projects/scrolls/views/"+id, ""
		filter := &fsrepo.ViewFilter{Type: domain.EntityTypeTicket}
		if count > 0 {
			filter = &fsrepo.ViewFilter{OwnerUID: owner, RelSourcePrefix: fmt.Sprintf("%d-", i)}
			p.NewOwnerUID = owner
			uid, err := domain.ParseEntityUID(p.DocUID)
			if err != nil {
				t.Fatal(err)
			}
			doc, _, err := env.repo.ReadDoc(uid.Project, uid.LocalID)
			if err != nil {
				t.Fatal(err)
			}
			g := ArtifactBatchGroup{EntityUID: p.DocUID, ExpectedRevision: doc.Revision}
			for j := range count {
				file := fmt.Sprintf("%d-%d.txt", i, j)
				if err = os.WriteFile(filepath.Join(env.workspaceDir, file), []byte(file), 0644); err != nil {
					t.Fatal(err)
				}
				g.Items = append(g.Items, artifacts.BatchItem{Path: file})
			}
			collect.Groups = append(collect.Groups, g)
		}
		views = append(views, fsrepo.View{ViewID: id, Kind: "collection", Filter: filter})
	}
	copied, err := env.svc.CollectArtifactsBatch(ctx, collect)
	if err != nil || !copied.Complete || copied.CopiedCount != 314 {
		t.Fatalf("collect: %v %v", copied, err)
	}
	if _, err = env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: req.Caller, ProjectID: req.ProjectID, Views: views}); err != nil {
		t.Fatal(err)
	}
	plan := previewRetirement(t, env.svc, &req)
	if plan.Partial || len(plan.Bindings) != 314 {
		t.Fatalf("partial: %v, bindings: %d", plan.Partial, len(plan.Bindings))
	}
	var links []sqlite.LinkAddress
	for _, p := range plan.Docs {
		links = append(links, sqlite.LinkAddress{Raw: p.OldURI})
	}
	for n := range 2 {
		done, err := env.svc.RetireDocs(ctx, req)
		if err != nil || done.State != "applied" {
			t.Fatalf("apply %d: %v", n, err)
		}
		files, err := env.svc.ListEntityArtifacts(ctx, owner)
		if err != nil || len(files) != 314 {
			t.Fatalf("files: %d %v", len(files), err)
		}
		resolved, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: req.ProjectID, Links: links})
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range resolved.Results {
			p := plan.Docs[i]
			if l.Reason != "" || l.TargetUID != p.TargetUID || p.ViewURI != "" && l.CanonicalURI != p.ViewURI {
				t.Fatalf("%s: %+v", p.OldURI, l)
			}
		}
		if n == 0 {
			if _, err = env.svc.RollbackRetiredDocs(ctx, RollbackRetiredDocsRequest{Caller: req.Caller, ProjectID: req.ProjectID, OperationID: done.OperationID}); err != nil {
				t.Fatal(err)
			}
			for _, group := range collect.Groups {
				files, err = env.svc.ListEntityArtifacts(ctx, group.EntityUID)
				if err != nil || len(files) != len(group.Items) {
					t.Fatal("restore", group.EntityUID, len(files), err)
				}
			}
		}
	}
}

func TestRetireDocsConflicts(t *testing.T) {
	for _, kind := range []string{"document", "registry", "incoming", "blob", "rollback"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			env := newTestEnv(t)
			req := retirementFixture(t, env, 2)
			a := attachRetireFile(t, env, &req.Docs[0])
			plan := previewRetirement(t, env.svc, &req)
			var err error
			switch kind {
			case "document":
				_, err = env.svc.AppendDoc(ctx, AppendDocRequest{Caller: harnessCaller(), ProjectID: "scrolls", DocID: "docs/legacy/p0", Content: "new", ExpectedRevision: req.Docs[0].ExpectedRevision})
			case "registry":
				_, err = env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: harnessCaller(), ProjectID: "scrolls", Aliases: []AliasChange{{Raw: "new.md", TargetUID: req.Docs[0].TargetUID}}})
			case "blob":
				name, e := env.vault.ResolveBlobPath(a.BlobPath)
				if e != nil {
					t.Fatal(e)
				}
				err = os.WriteFile(name, []byte("tampered"), 0644)
			case "incoming", "rollback":
				if kind == "rollback" {
					if _, err = env.svc.RetireDocs(ctx, req); err != nil {
						t.Fatal(err)
					}
				}
				// Edit canonical data without refreshing the live SQLite index.
				_, _, err = env.repo.WriteDoc(&domain.Doc{Project: "scrolls", ID: "docs/new", Title: "New", Status: domain.DocStatusActive, Body: plan.Docs[0].OldURI, CreatedAt: env.svc.now(), UpdatedAt: env.svc.now()})
			}
			if err != nil {
				t.Fatal(err)
			}
			last := env.auditLog.LastID()
			if kind == "rollback" {
				_, err = env.svc.RollbackRetiredDocs(ctx, RollbackRetiredDocsRequest{Caller: harnessCaller(), ProjectID: "scrolls", OperationID: plan.OperationID})
			} else {
				_, err = env.svc.RetireDocs(ctx, req)
			}
			assertDomainErrorCode(t, err, domain.ErrCodeConflict)
			ok, err := env.repo.Exists("projects/scrolls/docs/legacy/p1.md")
			if err != nil || ok != (kind != "rollback") || env.auditLog.LastID() != last {
				t.Fatalf("partial write: %v %v", ok, err)
			}
		})
	}
}
