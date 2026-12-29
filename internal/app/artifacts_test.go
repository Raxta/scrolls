package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/sqlite"
)

func TestCollectAndListTicketArtifacts(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	createDefaultProject(t, env)

	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller:           harnessCaller(),
		ProjectID:        "scrolls",
		Title:            "Evidence collection test",
		Status:           domain.TicketStatusInProgress,
		RequiresEvidence: true,
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}

	// Prepare files in workspace_root.
	scriptPath := filepath.Join(env.workspaceDir, "verify_ui.py")
	logPath := filepath.Join(env.workspaceDir, "run.log")
	trackedPath := filepath.Join(env.workspaceDir, "main.go")
	if err := os.WriteFile(scriptPath, []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if err := os.WriteFile(logPath, []byte("ALL PASSED\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	if err := os.WriteFile(trackedPath, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write tracked: %v", err)
	}
	env.gitChecker.tracked["main.go"] = true

	// 1. Stale revision returns CONFLICT and does NOT remove source file.
	_, err = env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: "0000000000000000",
		Mode:             artifacts.ModeMove,
		Items:            []artifacts.CollectItem{{Path: "verify_ui.py", Caption: "Verification script"}},
	})
	de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	if de.Details["current_revision"] != ticket.Revision {
		t.Fatalf("expected current_revision %q, got %v", ticket.Revision, de.Details["current_revision"])
	}
	if _, statErr := os.Stat(scriptPath); statErr != nil {
		t.Fatalf("source file should remain untouched on revision conflict: %v", statErr)
	}

	// 2. Tracked git file in move mode fails with PRECONDITION_FAILED and leaves ticket unchanged.
	_, err = env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: ticket.Revision,
		Mode:             artifacts.ModeMove,
		Items:            []artifacts.CollectItem{{Path: "main.go", Caption: "Tracked file"}},
	})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)

	// Both single-owner tools still default to move.
	_, err = env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller: harnessCaller(), ProjectID: ticket.Project, TicketID: ticket.ID,
		ExpectedRevision: ticket.Revision, Items: []artifacts.CollectItem{{Path: "main.go"}},
	})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
	_, err = env.svc.CollectEntityArtifacts(ctx, CollectEntityArtifactsRequest{
		Caller: harnessCaller(), EntityUID: ticket.UID().String(),
		ExpectedRevision: ticket.Revision, Items: []artifacts.CollectItem{{Path: "main.go"}},
	})
	assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)

	// 3. Collect untracked files in move mode: verify SSE artifact.added + entity.updated,
	//    Worklog entry, SQLite ticket_artifacts, audit event, and source removal.
	sub, unsub := env.events.Subscribe()
	defer unsub()

	res, err := env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: ticket.Revision,
		Mode:             artifacts.ModeMove,
		Items: []artifacts.CollectItem{
			{Path: "verify_ui.py", Caption: "UI verification script"},
			{Path: "run.log", Caption: "Execution log"},
		},
	})
	if err != nil {
		t.Fatalf("CollectTicketArtifacts(move): %v", err)
	}
	if len(res.Artifacts) != 2 {
		t.Fatalf("expected 2 collected artifacts, got %d", len(res.Artifacts))
	}
	if res.Ticket.Revision == ticket.Revision {
		t.Fatalf("expected ticket revision to advance")
	}
	if len(res.Ticket.Worklog) != 1 {
		t.Fatalf("expected 1 worklog entry, got %d", len(res.Ticket.Worklog))
	}
	wlBody := res.Ticket.Worklog[0].Body
	for _, a := range res.Artifacts {
		if !strings.Contains(wlBody, "[artifact:"+a.ArtifactID+"]") {
			t.Fatalf("worklog missing artifact reference %s: %q", a.ArtifactID, wlBody)
		}
	}

	// Source files must be removed in move mode.
	if _, err := os.Stat(scriptPath); !os.IsNotExist(err) {
		t.Fatalf("expected verify_ui.py to be removed after move")
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("expected run.log to be removed after move")
	}

	// Both SSE events must be emitted: artifact.added followed by entity.updated.
	ev1 := <-sub
	ev2 := <-sub
	if ev1.Type != audit.EventArtifactAdded {
		t.Fatalf("expected first SSE event artifact.added, got %s", ev1.Type)
	}
	if ev2.Type != audit.EventEntityUpdated {
		t.Fatalf("expected second SSE event entity.updated, got %s", ev2.Type)
	}

	// 4. Copy mode works even for tracked git file and preserves source on disk.
	resCopy, err := env.svc.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
		Caller:           agentCaller(),
		ProjectID:        "scrolls",
		TicketID:         ticket.ID,
		ExpectedRevision: res.Ticket.Revision,
		Mode:             artifacts.ModeCopy,
		Items: []artifacts.CollectItem{
			{Path: "main.go", Caption: "Tracked snapshot"},
		},
	})
	if err != nil {
		t.Fatalf("CollectTicketArtifacts(copy): %v", err)
	}
	if _, err := os.Stat(trackedPath); err != nil {
		t.Fatalf("expected tracked file to remain after copy: %v", err)
	}
	if len(resCopy.Ticket.Worklog) != 2 {
		t.Fatalf("expected 2 worklog entries, got %d", len(resCopy.Ticket.Worklog))
	}

	// 5. ListTicketArtifacts and GetEntity return all 3 artifacts.
	listed, err := env.svc.ListTicketArtifacts(ctx, "scrolls", ticket.ID)
	if err != nil {
		t.Fatalf("ListTicketArtifacts: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 artifacts in ListTicketArtifacts, got %d", len(listed))
	}

	detail, err := env.svc.GetEntity(ctx, ticket.UID().String())
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if len(detail.Artifacts) != 3 {
		t.Fatalf("expected 3 artifacts in GetEntity, got %d", len(detail.Artifacts))
	}

	// 6. Audit events contain ticket.collect_artifacts.
	auditEvs, err := env.svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{
		EntityUID: ticket.UID().String(),
		Action:    "ticket.collect_artifacts",
	})
	if err != nil {
		t.Fatalf("ListAuditEvents: %v", err)
	}
	if len(auditEvs) != 2 {
		t.Fatalf("expected 2 ticket.collect_artifacts audit events, got %d", len(auditEvs))
	}

	// 7. ListTicketArtifacts on non-existent ticket returns NOT_FOUND.
	_, err = env.svc.ListTicketArtifacts(ctx, "scrolls", "SCROLLS-999")
	assertDomainErrorCode(t, err, domain.ErrCodeNotFound)
}

func collectBatch(t *testing.T, env *testEnv, req CollectArtifactsBatchRequest) *CollectArtifactsBatchResult {
	t.Helper()
	out, err := env.svc.CollectArtifactsBatch(t.Context(), req)
	if err != nil || len(out.Groups) != len(req.Groups) {
		t.Fatalf("batch: %+v, %v", out, err)
	}
	return out
}

func TestCollectArtifactsBatchPartialAndResume(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	project := createDefaultProject(t, env)
	caller := harnessCaller()
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: caller, ProjectID: project.ID, Title: "Proof"})
	if err != nil {
		t.Fatal(err)
	}
	adr, err := env.svc.CreateADR(ctx, CreateADRRequest{Caller: caller, ProjectID: project.ID, Title: "Design", Status: domain.ADRStatusAccepted})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: caller, ProjectID: project.ID, DocID: "docs/design", Title: "Design"})
	if err != nil {
		t.Fatal(err)
	}
	env.gitChecker.tracked["source.go"] = true
	src := filepath.Join(env.workspaceDir, "source.go")
	if err := os.WriteFile(src, []byte("package demo"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := artifacts.BatchItem{Path: "source.go"}
	req := CollectArtifactsBatchRequest{Caller: caller, ProjectID: project.ID, DryRun: true, Groups: []ArtifactBatchGroup{
		{EntityUID: ticket.UID().String(), ExpectedRevision: ticket.Revision, Items: []artifacts.BatchItem{item, item}},
		{EntityUID: adr.UID().String(), ExpectedRevision: "stale", Items: []artifacts.BatchItem{item}},
		{EntityUID: doc.UID().String(), ExpectedRevision: doc.Revision, Items: []artifacts.BatchItem{{Path: "missing"}, item, {Path: "ignored", ExcludeReason: "generated"}}},
		{EntityUID: project.UID().String(), ExpectedRevision: project.Revision, Items: []artifacts.BatchItem{item}},
	}}
	events, unsub := env.events.Subscribe()
	defer unsub()
	preview := collectBatch(t, env, req)
	if preview.PlannedCount != 3 || preview.CopiedCount != 0 || preview.Complete || preview.Groups[0].Items[0].ArtifactID != "" {
		t.Fatalf("preview: %+v", preview)
	}
	if _, err := os.Stat(filepath.Join(env.vault.ArtifactsDir(), project.ID)); !os.IsNotExist(err) {
		t.Fatalf("preview persisted artifacts: %v", err)
	}
	select {
	case e := <-events:
		t.Fatalf("preview event: %+v", e)
	default:
	}
	req.DryRun = false
	got := collectBatch(t, env, req)
	if got.Complete || got.Mode != artifacts.ModeCopy || got.CopiedCount != 3 || got.SkippedCount != 1 || got.DeduplicatedCount != 1 {
		t.Fatalf("partial: %+v", got)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal(err)
	}
	if de := got.Groups[1].Error; de == nil || de.Code != domain.ErrCodeConflict || got.Groups[1].Revision != adr.Revision {
		t.Fatalf("expected revision conflict: %+v", got.Groups[1])
	}
	if files := got.Groups[2].Items; files[0].Result != "missing_file" || files[2].Result != "skipped_excluded" || files[2].Reason != "generated" {
		t.Fatalf("file results: %+v", files)
	}
	ids := make(map[string]bool)
	for _, file := range []ArtifactBatchItemResult{got.Groups[0].Items[0], got.Groups[2].Items[1], got.Groups[3].Items[0]} {
		if file.Result != "copied" || file.EntityUID == "" || file.Path != item.Path || file.RelSource != item.Path || file.ArtifactID == "" || ids[file.ArtifactID] || len(file.SHA256) != 64 || file.SizeBytes == nil || *file.SizeBytes != 12 {
			t.Fatalf("file result: %+v", file)
		}
		ids[file.ArtifactID] = true
	}
	if lists, err := env.vault.ReadEntityManifest(adr.UID()); err != nil || len(lists) != 0 {
		t.Fatalf("stale group: %v %v", lists, err)
	}
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "missing"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	req.Groups[1].ExpectedRevision = adr.Revision
	resumed := collectBatch(t, env, req)
	if !resumed.Complete || resumed.CopiedCount != 2 || resumed.DeduplicatedCount != 4 || resumed.Groups[0].Revision != got.Groups[0].Revision || resumed.Groups[0].Items[0].ArtifactID != got.Groups[0].Items[0].ArtifactID {
		t.Fatalf("resumed: %+v", resumed)
	}
	stored, _, err := env.repo.ReadTicket(project.ID, ticket.ID)
	if err != nil || len(stored.Worklog) != 1 || len(stored.Worklog[0].ArtifactIDs) != 1 {
		t.Fatalf("ticket: %+v, %v", stored, err)
	}
	if _, err := env.indexer.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	for i, g := range req.Groups {
		files, err := env.svc.ListEntityArtifacts(ctx, g.EntityUID)
		want := 1
		if i == 2 {
			want = 2
		}
		if err != nil || len(files) != want {
			t.Fatalf("%s: %v, %v", g.EntityUID, files, err)
		}
	}
	req.Groups[0].Items = []artifacts.BatchItem{{Path: "missing"}}
	req.Mode = artifacts.ModeMove
	stale := collectBatch(t, env, req)
	if stale.Groups[0].Items[0].Result != "revision_conflict" {
		t.Fatalf("stale ticket: %+v", stale.Groups[0])
	}
	if _, err := os.Stat(filepath.Join(env.workspaceDir, "missing")); err != nil {
		t.Fatal(err)
	}
}

func TestCollectArtifactsBatchVersions(t *testing.T) {
	env := newTestEnv(t)
	project := createDefaultProject(t, env)
	req := CollectArtifactsBatchRequest{ProjectID: project.ID, Caller: harnessCaller(), Groups: []ArtifactBatchGroup{
		{EntityUID: project.UID().String(), ExpectedRevision: project.Revision, Items: []artifacts.BatchItem{{Path: "image.png"}}},
	}}
	source := filepath.Join(env.workspaceDir, "image.png")
	if err := os.WriteFile(source, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := collectBatch(t, env, req).Groups[0].Items[0]
	if err := os.WriteFile(source, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	req.Caller.RunID = "version-2"
	for _, tc := range []struct {
		policy   artifacts.VersionPolicy
		result   string
		complete bool
	}{
		{"", "version_policy_required", false}, {artifacts.Fail, "version_conflict", false}, {artifacts.Skip, "skipped_version", true},
	} {
		req.VersionPolicy = tc.policy
		out := collectBatch(t, env, req)
		f := out.Groups[0].Items[0]
		if out.Complete != tc.complete || out.CopiedCount != 0 || f.Result != tc.result || f.ArtifactID != "" || f.SHA256 == first.SHA256 {
			t.Fatalf("%s: %+v", tc.policy, out)
		}
		if tc.policy != artifacts.Skip && (f.Error == nil || f.Error.Code != domain.ErrCodeConflict || f.Error.Details["reason"] != tc.result) {
			t.Fatalf("conflict: %+v", f)
		}
	}
	req.Groups[0].Items[0].Required = true
	if collectBatch(t, env, req).Complete {
		t.Fatal("skipped required file marked complete")
	}
	req.Groups[0].Items[0].VersionPolicy = artifacts.KeepBoth
	second := collectBatch(t, env, req).Groups[0].Items[0]
	if second.Result != "copied" || first.ArtifactID == second.ArtifactID {
		t.Fatalf("second version: %+v", second)
	}
	req.Caller.RunID = "version-3"
	if retry := collectBatch(t, env, req); !retry.Complete || retry.DeduplicatedCount != 1 || retry.Groups[0].Items[0].ArtifactID != second.ArtifactID {
		t.Fatalf("retry: %+v", retry)
	}
	files, err := env.svc.ListEntityArtifacts(t.Context(), project.UID().String())
	if err != nil || len(files) != 2 {
		t.Fatalf("versions: %+v, %v", files, err)
	}
	for _, file := range files {
		blob, err := env.vault.ResolveBlobPath(file.BlobPath)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(blob)
		if err != nil || string(raw) != map[string]string{first.ArtifactID: "old", second.ArtifactID: "new"}[file.ArtifactID] {
			t.Fatalf("blob %s: %q, %v", file.ArtifactID, raw, err)
		}
	}
	links, err := env.svc.ResolveLinks(t.Context(), ResolveLinksRequest{ProjectID: project.ID, Links: []sqlite.LinkAddress{{Raw: "image.png", Kind: "workspace_path"}, {Raw: "[artifact:" + first.ArtifactID + "]"}}})
	if err != nil || links.Results[0].Reason != "ambiguous_target" || len(links.Results[0].Candidates) != 2 || links.Results[1].TargetUID != project.ID+":artifact:"+first.ArtifactID {
		t.Fatalf("link resolution: %+v, %v", links, err)
	}
}

func TestCollectArtifactsBatchIndexRecovery(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	ticket, err := env.svc.CreateTicket(t.Context(), CreateTicketRequest{Caller: harnessCaller(), ProjectID: p.ID, Title: "Recovery"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "trace"), []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := CollectArtifactsBatchRequest{Caller: harnessCaller(), ProjectID: p.ID, Groups: []ArtifactBatchGroup{
		{EntityUID: ticket.UID().String(), ExpectedRevision: ticket.Revision, Items: []artifacts.BatchItem{{Path: "trace"}}},
	}}
	if _, err := env.db.SQL().Exec("CREATE TRIGGER fail_batch BEFORE INSERT ON ticket_artifacts BEGIN SELECT RAISE(FAIL,'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	failed := collectBatch(t, env, req)
	de := failed.Groups[0].Error
	if failed.Complete || failed.CopiedCount != 1 || de == nil || de.Code != domain.ErrCodeIndexDirty || de.Details["disk_saved"] != true {
		t.Fatalf("index failure: %+v", failed)
	}
	if _, err := env.db.SQL().Exec("DROP TRIGGER fail_batch"); err != nil {
		t.Fatal(err)
	}
	out := collectBatch(t, env, req)
	if !out.Complete || out.DeduplicatedCount != 1 || out.Groups[0].Revision != failed.Groups[0].Revision {
		t.Fatalf("retry: %+v", out)
	}
	detail, err := env.svc.GetEntity(t.Context(), ticket.UID().String())
	if err != nil || len(detail.Artifacts) != 1 || detail.Artifacts[0].ArtifactID != failed.Groups[0].Items[0].ArtifactID {
		t.Fatalf("recovered: %+v, %v", detail, err)
	}
	events, err := env.svc.ListAuditEvents(t.Context(), sqlite.ListAuditOptions{Action: "collect_artifacts_batch"})
	if err != nil || len(events) != 1 {
		t.Fatalf("audit: %+v, %v", events, err)
	}
}

func TestCollectArtifactsBatchMaintenance(t *testing.T) {
	env := newTestEnv(t)
	p := createDefaultProject(t, env)
	p, err := env.svc.SetProjectStatus(t.Context(), SetProjectStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, ExpectedRevision: p.Revision, Status: domain.ProjectStatusArchived})
	if err != nil {
		t.Fatal(err)
	}
	req := CollectArtifactsBatchRequest{Caller: agentCaller(), ProjectID: p.ID, Groups: []ArtifactBatchGroup{
		{EntityUID: p.UID().String(), ExpectedRevision: p.Revision, Items: []artifacts.BatchItem{{Path: "log"}}},
	}}
	check := func(code domain.ErrorCode) {
		t.Helper()
		_, err := env.svc.CollectArtifactsBatch(t.Context(), req)
		assertDomainErrorCode(t, err, code)
	}
	check(domain.ErrCodeForbidden)
	req.Caller = harnessCaller()
	check(domain.ErrCodePreconditionFailed)
	req.Maintenance = true
	check(domain.ErrCodeValidationError)
	req.MaintenanceReason = "historical evidence"
	req.ExpectedProjectRevision = "stale"
	check(domain.ErrCodeConflict)
	req.ExpectedProjectRevision = p.Revision
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "log"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	if out := collectBatch(t, env, req); out.PlannedCount != 1 {
		t.Fatalf("preview: %+v", out)
	}
	req.DryRun = false
	if out := collectBatch(t, env, req); !out.Complete || out.CopiedCount != 1 {
		t.Fatalf("maintenance: %+v", out)
	}
	events, err := env.svc.ListAuditEvents(t.Context(), sqlite.ListAuditOptions{Action: "collect_artifacts_batch"})
	if err != nil || len(events) != 1 || events[0].Actor != req.Caller.Actor || events[0].RunID != req.Caller.RunID || events[0].Details["maintenance_reason"] != req.MaintenanceReason {
		t.Fatalf("audit: %+v, %v", events, err)
	}
	current, _, err := env.repo.ReadProject(p.ID)
	if err != nil || current.Revision != p.Revision || current.Status != domain.ProjectStatusArchived {
		t.Fatalf("project: %+v, %v", current, err)
	}
	req.Maintenance = false
	check(domain.ErrCodePreconditionFailed)
}

func TestCollectArtifactsBatchResumeAfterManifest(t *testing.T) {
	env := newTestEnv(t)
	project := createDefaultProject(t, env)
	caller := harnessCaller()
	ticket, err := env.svc.CreateTicket(t.Context(), CreateTicketRequest{Caller: caller, ProjectID: project.ID, Title: "Interrupted transfer"})
	if err != nil {
		t.Fatal(err)
	}
	items := []artifacts.BatchItem{{Path: "first.txt"}, {Path: "second.txt"}}
	for _, item := range items {
		if err := os.WriteFile(filepath.Join(env.workspaceDir, item.Path), []byte(item.Path), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a stop between the first manifest append and the ticket write.
	partial, err := env.vault.CollectBatch(t.Context(), artifacts.BatchRequest{
		Actor: caller.Actor, RunID: caller.RunID, EntityUID: ticket.UID(), WorkspaceRoot: env.workspaceDir, Mode: artifacts.ModeMove, Items: items[:1],
	})
	if err != nil || partial[0].Result != "moved" {
		t.Fatalf("partial: %+v, %v", partial, err)
	}
	req := CollectArtifactsBatchRequest{Caller: caller, ProjectID: project.ID, Mode: artifacts.ModeMove, Groups: []ArtifactBatchGroup{
		{EntityUID: ticket.UID().String(), ExpectedRevision: ticket.Revision, Items: items},
	}}
	resumed := collectBatch(t, env, req)
	if !resumed.Complete || resumed.DeduplicatedCount != 1 || resumed.MovedCount != 1 || resumed.Groups[0].Items[0].ArtifactID != partial[0].Meta.ArtifactID {
		t.Fatalf("resume: %+v", resumed)
	}
	replay := collectBatch(t, env, req)
	if !replay.Complete || replay.DeduplicatedCount != 2 || replay.MovedCount != 0 || replay.Groups[0].Revision != resumed.Groups[0].Revision {
		t.Fatalf("replay: %+v", replay)
	}
	saved, _, err := env.repo.ReadTicket(project.ID, ticket.ID)
	if err != nil || len(saved.Worklog) != 1 || len(saved.Worklog[0].ArtifactIDs) != 2 {
		t.Fatalf("ticket: %+v, %v", saved, err)
	}
	manifest, err := env.vault.ReadEntityManifest(ticket.UID())
	if err != nil || len(manifest) != 2 {
		t.Fatalf("manifest: %+v, %v", manifest, err)
	}
}
