package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func TestArchiveAliasAudit(t *testing.T) {
	t.Run("dirty", func(t *testing.T) { checkArchiveAliasAudit(t, false) })
	t.Run("restart", func(t *testing.T) { checkArchiveAliasAudit(t, true) })
}

func checkArchiveAliasAudit(t *testing.T, restart bool) {
	// A durable append must never wait for a SQLite connection held by the
	// alias preview itself.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	env := newTestEnv(t)
	env.db.SQL().SetMaxOpenConns(1)
	p := createTestProject(t, env)
	doc, err := env.svc.CreateDoc(ctx, CreateDocRequest{Caller: harnessCaller(), ProjectID: p.ID, DocID: "docs/current", Title: "Current"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = env.svc.SetProjectStatus(ctx, SetProjectStatusRequest{Caller: harnessCaller(), ProjectID: p.ID, ExpectedRevision: p.Revision, Status: domain.ProjectStatusArchived})
	if err != nil {
		t.Fatal(err)
	}
	const raw = "docs/unused.md"
	uid := doc.UID().String()
	req := RegisterAliasesRequest{Caller: harnessCaller(), ProjectID: p.ID, Aliases: []AliasChange{{Raw: raw, TargetUID: uid}},
		ProjectMaintenanceOptions: domain.ProjectMaintenanceOptions{Maintenance: true, Reason: "archive", ExpectedProjectRevision: p.Revision}}
	checkRegistry := func(want []byte, count int) {
		t.Helper()
		_, data, err := env.repo.ReadAliases(p.ID)
		if err != nil || !bytes.Equal(data, want) || (data == nil) != (want == nil) {
			t.Fatalf("unexpected registry %q, want %q: %v", data, want, err)
		}
		var n int
		if err := env.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM project_aliases WHERE project_id=?", p.ID).Scan(&n); err != nil || n != count {
			t.Fatalf("indexed aliases: %d, want %d: %v", n, count, err)
		}
	}
	unwritable, err := audit.NewLogger(ctx, t.TempDir(), env.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(unwritable.EventsPath(), 0700); err != nil {
		t.Fatal(err)
	}
	reject := func() {
		t.Helper()
		env.svc.auditLog = unwritable
		events, stop := env.events.Subscribe()
		defer stop()
		_, err := env.svc.RegisterAliases(ctx, req)
		env.svc.auditLog = env.auditLog
		de := assertDomainErrorCode(t, err, domain.ErrCodePreconditionFailed)
		if de.Details["reason"] != "audit_failed" || len(events) != 0 || env.indexer.DirtyCount() != 0 {
			t.Fatalf("unexpected commit on audit failure: %+v", de)
		}
	}
	reject()
	checkRegistry(nil, 0)
	registered, err := env.svc.RegisterAliases(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	_, before, err := env.repo.ReadAliases(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedRevision = registered.Revision
	req.Aliases = []AliasChange{{Raw: raw, Action: "remove"}}
	req.Caller.RunID = "remove"
	reject()
	checkRegistry(before, 1)

	if _, err := env.db.SQL().ExecContext(ctx, `CREATE TRIGGER fail_mirror BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'mirror unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.RegisterAliases(ctx, req)
	de := assertDomainErrorCode(t, err, domain.ErrCodeIndexDirty)
	if de.Details["disk_saved"] != true || env.indexer.DirtyCount() != 1 {
		t.Fatal(de)
	}
	empty, err := fsrepo.MarshalAliases(&fsrepo.AliasRegistry{Version: 1, Aliases: []fsrepo.Alias{}})
	if err != nil {
		t.Fatal(err)
	}
	checkRegistry(empty, 0)
	if _, err := env.db.SQL().ExecContext(ctx, "DROP TRIGGER fail_mirror"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.auditLog.Log(ctx, domain.AuditEvent{Action: "later", Actor: "tester", Role: domain.RoleHarness}); err != nil {
		t.Fatal(err)
	}
	if restart {
		if err := env.db.Close(); err != nil {
			t.Fatal(err)
		}
		env.db, err = sqlite.Open(ctx, filepath.Join(env.repo.IndexDir(), "index.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer env.db.Close()
		env.indexer, err = sqlite.NewIndexer(env.db, env.dataDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []int{1, 0} {
			res, err := env.indexer.SyncOnStartup(ctx)
			if err != nil || res.AuditEventsReplayed != want {
				t.Fatalf("audit replay after restart: got %d, want %d: %v", res.AuditEventsReplayed, want, err)
			}
		}
	} else if err := env.indexer.ProcessDirty(ctx); err != nil || env.indexer.DirtyCount() != 0 {
		t.Fatal("audit replay failed", err)
	}
	var affected string
	if err := env.db.SQL().QueryRowContext(ctx, "SELECT json_extract(details_json, '$.affected_uids') FROM audit_events WHERE run_id='remove'").Scan(&affected); err != nil {
		t.Fatal(err)
	}
	var uids []string
	if err := json.Unmarshal([]byte(affected), &uids); err != nil || !slices.Contains(uids, uid) {
		t.Fatalf("removed target missing in audit: %s, %v", affected, err)
	}
}

func TestRegisterAliasesAtomicityAndImpact(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	svc := env.svc
	caller := harnessCaller()
	adr, err := svc.CreateADR(ctx, CreateADRRequest{Caller: caller, ProjectID: "scrolls", Title: "Release", Status: domain.ADRStatusAccepted, Body: "## Release"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateDoc(ctx, CreateDocRequest{Caller: caller, ProjectID: "scrolls", DocID: "docs/current", Title: "Current"})
	if err != nil {
		t.Fatal(err)
	}
	const raw = "docs/old.md"
	ticket, err := svc.CreateTicket(ctx, CreateTicketRequest{Caller: caller, ProjectID: "scrolls", Title: "Follow up", Body: "[first](docs/old.md)", Worklog: []WorklogEntryInput{{Body: "[second](docs/old.md)"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, beforeTicket, err := env.repo.ReadTicket("scrolls", ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, beforeADR, err := env.repo.ReadADR("scrolls", adr.ID)
	if err != nil {
		t.Fatal(err)
	}
	first, second := adr.UID().String(), other.UID().String()
	req := RegisterAliasesRequest{Caller: agentCaller(), ProjectID: "scrolls", Aliases: []AliasChange{{Raw: raw, TargetUID: first}}, DryRun: true}
	_, err = svc.RegisterAliases(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	req.Caller = caller
	preview, err := svc.RegisterAliases(ctx, req)
	if err != nil || len(preview.IncomingLinks) != 2 || preview.IncomingLinks[0].Before.Reason != "missing_target" || preview.IncomingLinks[1].After.TargetUID != first {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if reg, _, err := env.repo.ReadAliases("scrolls"); err != nil || reg.Revision != "" {
		t.Fatalf("preview persisted: %+v %v", reg, err)
	}
	broken, err := svc.ListBrokenLinks(ctx, ListBrokenLinksRequest{})
	if err != nil || broken.Total != 2 || broken.UniqueTargets != 1 {
		t.Fatalf("preview changed index: %+v %v", broken, err)
	}
	req.DryRun = false
	registered, err := svc.RegisterAliases(ctx, req)
	if err != nil || !registered.Changed || registered.Revision != preview.Revision || len(registered.IncomingLinks) != 2 {
		t.Fatalf("register: %+v %v", registered, err)
	}
	rev := registered.Revision
	_, err = svc.RegisterAliases(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeConflict)
	req.ExpectedRevision = rev
	req.Aliases[0].Raw = "./docs/old.md"
	again, err := svc.RegisterAliases(ctx, req)
	if err != nil || again.Changed || again.Revision != rev {
		t.Fatalf("repeated registration: %+v %v", again, err)
	}
	aliases, err := svc.ListAliases(ctx, ListAliasesRequest{ProjectID: "scrolls", Path: "./docs/old.md", Prefix: "docs/", TargetUID: first})
	if err != nil || aliases.Revision != rev || len(aliases.Aliases) != 1 || aliases.Aliases[0].Raw != raw {
		t.Fatalf("aliases: %+v %v", aliases, err)
	}
	audit, err := svc.ListAuditEvents(ctx, sqlite.ListAuditOptions{Action: "aliases.register"})
	if err != nil || len(audit) != 1 || audit[0].NewRev != rev {
		t.Fatalf("audit: %+v %v", audit, err)
	}
	for _, bad := range []AliasChange{
		{Raw: raw, TargetUID: second},
		{Raw: raw, TargetUID: second, PreviousTargetUID: second},
		{Raw: "docs/current.md", ScopeSource: "legacy", TargetUID: first},
		{Raw: "scrolls://projects/scrolls/adr/ADR-001", TargetUID: second},
		{Raw: "ADR-001", TargetUID: second},
		{Raw: "absent.md", TargetUID: "scrolls:doc:docs/missing"},
		{Raw: "./valid.md", TargetUID: second},
	} {
		req.Aliases = []AliasChange{{Raw: "valid.md", TargetUID: first}, bad}
		_, err = svc.RegisterAliases(ctx, req)
		assertDomainErrorCode(t, err, domain.ErrCodeConflict)
		if reg, _, err := env.repo.ReadAliases("scrolls"); err != nil || reg.Revision != rev || len(reg.Aliases) != 1 {
			t.Fatalf("partial write: %+v %v", reg, err)
		}
	}
	matches, err := svc.Search(ctx, sqlite.SearchOptions{Project: "scrolls", Query: raw, Limit: 1})
	if err != nil || len(matches) != 1 || matches[0].UID != first || matches[0].MatchedAlias != raw {
		t.Fatalf("search: %+v %v", matches, err)
	}
	entities, err := svc.ListEntities(ctx, sqlite.ListEntitiesOptions{Project: "scrolls", Query: raw, Type: domain.EntityTypeADR})
	if err != nil || len(entities) != 1 || entities[0].UID != first || entities[0].MatchedAlias != raw {
		t.Fatalf("list: %+v %v", entities, err)
	}
	checkBacklinks := func(uid string, n int) {
		t.Helper()
		detail, err := svc.GetEntity(ctx, uid)
		if err != nil || len(detail.IncomingLinks) != n {
			t.Fatalf("incoming: %+v %v", detail, err)
		}
	}
	checkBacklinks(first, 1)
	req.Aliases = []AliasChange{{Action: "replace", Raw: raw, TargetUID: second, PreviousTargetUID: first}}
	moved, err := svc.RegisterAliases(ctx, req)
	if err != nil || len(moved.IncomingLinks) != 2 || moved.IncomingLinks[0].Before.TargetUID != first || moved.IncomingLinks[0].After.TargetUID != second {
		t.Fatalf("move: %+v %v", moved, err)
	}
	checkBacklinks(first, 0)
	checkBacklinks(second, 1)
	if detail, err := svc.GetEntity(ctx, ticket.UID().String()); err != nil || len(detail.OutgoingLinks) != 1 || detail.OutgoingLinks[0].TargetUID != second || len(detail.LinkOccurrences) != 2 || detail.LinkOccurrences[1].Section != "worklog" {
		t.Fatalf("outgoing: %+v %v", detail, err)
	}
	req.ExpectedRevision = moved.Revision
	req.Aliases = []AliasChange{{Action: "remove", Raw: raw, PreviousTargetUID: second}}
	removed, err := svc.RegisterAliases(ctx, req)
	if err != nil || len(removed.IncomingLinks) != 2 || removed.IncomingLinks[1].After.Reason != "missing_target" {
		t.Fatalf("remove: %+v %v", removed, err)
	}
	checkBacklinks(second, 0)
	if _, after, err := env.repo.ReadADR("scrolls", adr.ID); err != nil || !bytes.Equal(beforeADR, after) {
		t.Fatalf("ADR changed: %v", err)
	}
	if _, after, err := env.repo.ReadTicket("scrolls", ticket.ID); err != nil || !bytes.Equal(beforeTicket, after) {
		t.Fatalf("ticket changed: %v", err)
	}
}

func TestLinkDiagnosticsPaginationV02(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	var records []sqlite.EntityRecord
	for i := range 547 {
		id := fmt.Sprintf("SCROLLS-%03d", i+1)
		rec := sqlite.EntityRecord{UID: "scrolls:ticket:" + id, LocalID: id, ProjectID: "scrolls", Type: domain.EntityTypeTicket, Title: id, Status: "ready", FilePath: "projects/scrolls/tickets/" + id + ".md", FrontmatterJSON: "{}", Revision: "r", CreatedAt: env.svc.now(), UpdatedAt: env.svc.now()}
		for j := i; j < 1419; j += 547 {
			rec.BodyMD += fmt.Sprintf("[link %d](missing/%03d.md)\n", j, j%482)
		}
		records = append(records, rec)
	}
	if err := env.db.UpsertEntitiesTx(ctx, records); err != nil {
		t.Fatal(err)
	}
	req := ListBrokenLinksRequest{BrokenLinkFilter: sqlite.BrokenLinkFilter{ProjectID: "scrolls", Reason: "missing_target", Kind: "markdown_link", Severity: "error"}, Limit: 113}
	seen := map[string]bool{}
	for {
		page, err := env.svc.ListBrokenLinks(ctx, req)
		if err != nil || page.Occurrences != 1419 || page.UniqueTargets != 482 || page.Sources != 547 || page.Errors != 1419 || page.Warnings != 0 || len(page.Issues) > req.Limit {
			t.Fatalf("page: %+v %v", page, err)
		}
		for _, issue := range page.Issues {
			if seen[issue.RawText] {
				t.Fatal("duplicate", issue)
			}
			seen[issue.RawText] = true
		}
		if !page.Truncated {
			break
		}
		if page.NextCursor == "" || page.NextCursor == req.Cursor {
			t.Fatal("cursor did not advance")
		}
		req.Cursor = page.NextCursor
	}
	if len(seen) != 1419 {
		t.Fatal(len(seen))
	}
	report, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{ProjectID: "scrolls", Limit: 2})
	if err != nil || report.Valid || report.Occurrences != 1419 || report.UniqueTargets != 482 || len(report.Issues) != 2 || report.NextCursor == "" {
		t.Fatalf("report: %+v %v", report, err)
	}
	req.Cursor = "invalid"
	_, err = env.svc.ListBrokenLinks(ctx, req)
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
	req.Cursor = ""
	req.SourceUID = records[0].UID
	page, err := env.svc.ListBrokenLinks(ctx, req)
	if err != nil || page.Sources != 1 || page.Total != 3 {
		t.Fatalf("source filter: %+v %v", page, err)
	}
}

func TestDiagnosticSeverityPaginationAndWorkspace(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	if err := os.MkdirAll(env.workspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.workspaceDir, "README.md"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.CreateTicket(ctx, CreateTicketRequest{
		Caller: harnessCaller(), ProjectID: "scrolls", Title: "Links",
		Body: "`README.md` `net/http` `docs/future/` `_index/index.db`",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, rescan := range []bool{false, true} {
		req := ValidateProjectRequest{ProjectID: "scrolls", Limit: 1, Rescan: rescan}
		for i, level := range []string{"warning", "info", "info"} {
			page, err := env.svc.ValidateProject(ctx, req)
			if err != nil || !page.Valid || page.Errors != 0 || page.Warnings != 1 || page.Info != 2 ||
				page.Total != 3 || len(page.Issues) != 1 || page.Issues[0].Severity != level || page.Truncated != (i < 2) {
				t.Fatalf("rescan %v page %d: %+v %v", rescan, i, page, err)
			}
			req.Cursor = page.NextCursor
		}
	}
	_, err = env.svc.GetEntityAt(ctx, "scrolls", "", "README.md")
	assertDomainErrorCode(t, err, domain.ErrCodeNotFound)
	_, err = env.svc.ListBrokenLinks(ctx, ListBrokenLinksRequest{BrokenLinkFilter: sqlite.BrokenLinkFilter{Severity: "debug"}})
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
}

func TestLinkValidationScopeAndRescan(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: harnessCaller(), ProjectID: "scrolls", Title: "Review",
		Body: "[artifact:art_missing] [other](scrolls://projects/other/docs/page) [missing](absent.md) \u0060docs/planned.md\u0060"})
	if err != nil {
		t.Fatal(err)
	}
	off := false
	req := ValidateProjectRequest{ProjectID: "scrolls", CheckArtifactLinks: &off, CheckCrossProjectLinks: &off, Limit: 1}
	report, err := env.svc.ValidateProject(ctx, req)
	if err != nil || report.Valid || report.Errors != 1 || report.Warnings != 1 || !report.Truncated || !slices.Equal(report.SkippedChecks, []string{"check_artifact_links", "check_cross_project_links"}) {
		t.Fatalf("scope: %+v %v", report, err)
	}
	req.Cursor = report.NextCursor
	next, err := env.svc.ValidateProject(ctx, req)
	if err != nil || next.Valid || next.Errors != 1 || next.Warnings != 1 || next.Truncated || next.Issues[0].Code == report.Issues[0].Code {
		t.Fatalf("next page: %+v %v", next, err)
	}
	req.CheckLinks = &off
	req.Cursor = ""
	report, err = env.svc.ValidateProject(ctx, req)
	if err != nil || !report.Valid || len(report.SkippedChecks) != 3 || report.Total != 0 {
		t.Fatalf("skip: %+v %v", report, err)
	}
	ticket.Body = "No links."
	if _, _, err := env.repo.WriteTicket(ticket); err != nil {
		t.Fatal(err)
	}
	rescanned, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{ProjectID: "scrolls", Rescan: true})
	if err != nil || !rescanned.Valid {
		t.Fatalf("rescan: %+v %v", rescanned, err)
	}
	live, err := env.svc.ListBrokenLinks(ctx, ListBrokenLinksRequest{})
	if err != nil || live.Errors != 3 || live.Warnings != 1 {
		t.Fatalf("rescan mutated index: %+v %v", live, err)
	}
	_, err = env.svc.ReindexLinks(ctx, agentCaller(), "scrolls")
	assertDomainErrorCode(t, err, domain.ErrCodeForbidden)
	counts, err := env.svc.ReindexLinks(ctx, harnessCaller(), "scrolls")
	if err != nil || counts.Before.Errors != 3 || counts.After.Occurrences != 0 {
		t.Fatalf("reindex: %+v %v", counts, err)
	}
}

func TestScopedAliasResolutionAndSavedViews(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	caller := harnessCaller()
	source, externalID := "legacy", "123"
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: caller, ProjectID: "scrolls", Title: "Reference", ExternalSource: &source, ExternalID: &externalID, Body: "[manual](../guide.md)"})
	if err != nil {
		t.Fatal(err)
	}
	base := "docs/tasks/index.md"
	ticket.SourcePath = &base
	if _, _, err := env.repo.WriteTicket(ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := env.indexer.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	adr, err := env.svc.CreateADR(ctx, CreateADRRequest{Caller: caller, ProjectID: "scrolls", Title: "One", Body: "## Тест"})
	if err != nil {
		t.Fatal(err)
	}
	const uri = "scrolls://projects/scrolls/views/decisions"
	ordered := []string{ticket.UID().String(), adr.UID().String()}
	result, err := env.svc.RegisterAliases(ctx, RegisterAliasesRequest{Caller: caller, ProjectID: "scrolls", Aliases: []AliasChange{
		{Raw: "docs/guide.md", ScopeSource: source, TargetUID: ordered[1]},
		{Raw: "docs/guide.md", TargetUID: ordered[0]},
		{Raw: "docs/index.md", ViewURI: uri},
		{Raw: "scrolls:doc:docs/old", TargetUID: ordered[1]},
	}, Views: []fsrepo.View{{ViewID: "ordered", Kind: "materials", UIDs: ordered}, {ViewID: "decisions", Kind: "registry", Filter: &fsrepo.ViewFilter{Type: domain.EntityTypeADR}}}})
	if err != nil || len(result.IncomingLinks) != 1 {
		t.Fatalf("register: %+v %v", result, err)
	}
	bySource, err := env.svc.ListAliases(ctx, ListAliasesRequest{ProjectID: "scrolls", ExternalSource: "legacy"})
	if err != nil || len(bySource.Aliases) != 1 || bySource.Aliases[0].TargetUID != ordered[1] {
		t.Fatalf("alias scope: %+v %v", bySource, err)
	}
	byPath, err := env.svc.Search(ctx, sqlite.SearchOptions{Query: base, Project: "scrolls"})
	if err != nil || len(byPath) != 1 || byPath[0].MatchedAlias != base || byPath[0].UID != ordered[0] {
		t.Fatalf("source_path: %+v %v", byPath, err)
	}
	for range 2 {
		got, err := env.svc.ResolveLinks(ctx, ResolveLinksRequest{ProjectID: "scrolls", SourceUID: ordered[0], Links: []sqlite.LinkAddress{
			{Raw: "../guide.md#тест", Kind: markdown.LinkMarkdown}, {Raw: "docs/index.md", Kind: markdown.LinkPath}, {Raw: "../../../escape"}, {Raw: "missing.md"},
		}})
		if err != nil || len(got.Results) != 4 || got.Results[0].TargetUID != ordered[1] || got.Results[0].Broken || got.Results[0].ResolvedBy != "alias" || got.Results[1].CanonicalURI != uri || got.Results[2].Reason != "invalid_path" || got.Results[3].Reason != "missing_target" {
			t.Fatalf("resolve: %+v %v", got, err)
		}
		if card, err := env.svc.GetEntity(ctx, "scrolls:doc:docs/old"); err != nil || card.UID != ordered[1] {
			t.Fatalf("redirect: %+v %v", card, err)
		}
		for name, want := range map[string][]string{"decisions": ordered[1:], "ordered": ordered} {
			view, err := env.db.GetView(ctx, "scrolls", name)
			if err != nil || !slices.Equal(view.UIDs, want) || view.Revision != result.Revision {
				t.Fatalf("view: %+v %v", view, err)
			}
		}
		var n int
		if err := env.db.SQL().QueryRow(`SELECT COUNT(*) FROM entities_fts`).Scan(&n); err != nil || n != 3 {
			t.Fatalf("FTS records: %d %v", n, err)
		}
		if _, err := env.indexer.FullReindex(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAliasBatchCannotIntroduceAmbiguousLink(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	caller := harnessCaller()
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: caller, ProjectID: "scrolls", Title: "Source", Body: "[group](data/report)"})
	if err != nil {
		t.Fatal(err)
	}
	adr, err := env.svc.CreateADR(ctx, CreateADRRequest{Caller: caller, ProjectID: "scrolls", Title: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	req := RegisterAliasesRequest{Caller: caller, ProjectID: "scrolls", Aliases: []AliasChange{
		{Raw: "data/report.md", TargetUID: adr.UID().String()},
		{Raw: "data/report.csv", TargetUID: ticket.UID().String()},
	}}
	for _, dry := range []bool{true, false} {
		req.DryRun = dry
		_, err = env.svc.RegisterAliases(ctx, req)
		de := assertDomainErrorCode(t, err, domain.ErrCodeConflict)
		if de.Details["reason"] != "ambiguous_target" {
			t.Fatalf("conflict: %v", de)
		}
	}
	if reg, _, err := env.repo.ReadAliases("scrolls"); err != nil || reg.Revision != "" {
		t.Fatalf("partial write: %+v %v", reg, err)
	}
	req.Aliases = append(req.Aliases, AliasChange{Raw: "data/report", TargetUID: adr.UID().String()})
	result, err := env.svc.RegisterAliases(ctx, req)
	if err != nil || len(result.IncomingLinks) != 1 || result.IncomingLinks[0].After.TargetUID != adr.UID().String() {
		t.Fatalf("explicit target: %+v %v", result, err)
	}
}

func TestAliasRevisionRaceAndCrossProjectBacklinks(t *testing.T) {
	env := newTestEnv(t)
	createTestProject(t, env)
	ctx := t.Context()
	caller := harnessCaller()
	if _, err := env.svc.CreateProject(ctx, CreateProjectRequest{Caller: caller, ID: "other", Prefix: "OTHER", Title: "Other", WorkspaceRoot: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	ticket, err := env.svc.CreateTicket(ctx, CreateTicketRequest{Caller: caller, ProjectID: "other", Title: "Incoming", Body: "[old](scrolls://projects/scrolls/docs/old)"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := env.svc.CreateADR(ctx, CreateADRRequest{Caller: caller, ProjectID: "scrolls", Title: "Canonical"})
	if err != nil {
		t.Fatal(err)
	}
	req := RegisterAliasesRequest{Caller: caller, ProjectID: "scrolls", Aliases: []AliasChange{{Raw: "scrolls://projects/scrolls/docs/old", TargetUID: target.UID().String()}}}
	type attempt struct {
		result *RegisterAliasesResult
		err    error
	}
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			result, err := env.svc.RegisterAliases(ctx, req)
			attempts <- attempt{result, err}
		}()
	}
	a, b := <-attempts, <-attempts
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || len(a.result.IncomingLinks) != 1 || a.result.IncomingLinks[0].SourceUID != ticket.UID().String() {
		t.Fatalf("winning update: %+v %v", a.result, a.err)
	}
	assertDomainErrorCode(t, b.err, domain.ErrCodeConflict)
	for range 2 {
		detail, err := env.svc.GetEntity(ctx, target.UID().String())
		if err != nil || len(detail.IncomingLinks) != 1 || detail.IncomingLinks[0].SourceUID != ticket.UID().String() {
			t.Fatalf("backlinks: %+v %v", detail, err)
		}
		report, err := env.svc.ValidateProject(ctx, ValidateProjectRequest{ProjectID: "other"})
		if err != nil || !report.Valid {
			t.Fatalf("validation: %+v %v", report, err)
		}
		if _, err := env.indexer.FullReindex(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
