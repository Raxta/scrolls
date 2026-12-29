package e2e

import (
	"bufio"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

func maintenanceArgs(p domain.Project, run string, fields args) args {
	a := writeArgs(p.ID, run, fields)
	a["maintenance"] = true
	a["maintenance_reason"] = "Check " + run
	a["expected_project_revision"] = p.Revision
	return a
}

// Read the actual SSE stream. Opening it before the write also catches a
// temporary change to the project status, even if a later read misses it.
func watchArchive(t *testing.T, s *stand, p domain.Project) func(string, string, string) {
	t.Helper()
	client := &http.Client{Timeout: 45 * time.Second}
	resp, err := client.Get(s.server.URL + "/api/v1/events?project=" + p.ID)
	check(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	reader := bufio.NewReader(resp.Body)
	return func(run, action, affected string) {
		t.Helper()
		defer resp.Body.Close()
		var event audit.Event
		for {
			line, err := reader.ReadString('\n')
			check(t, err)
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				check(t, json.Unmarshal([]byte(data), &event))
				break
			}
		}
		uid := p.UID().String()
		card := s.entity(t, uid)
		if event.Type != audit.EventEntityUpdated || event.RunID != run || event.EntityUID != uid ||
			event.Project != p.ID || event.Payload["project_status"] != "archived" ||
			card.Status != "archived" || card.Revision != p.Revision {
			t.Fatalf("archive changed: %+v %s %s", event, card.Status, card.Revision)
		}
		if s.count(t, `SELECT COUNT(*) FROM audit_events WHERE entity_uid=? AND action=? AND actor='acceptance'
			AND run_id=? AND role='harness' AND json_extract(details_json,'$.maintenance_reason')=?
			AND json_extract(details_json,'$.project_revision')=?
			AND EXISTS (SELECT 1 FROM json_each(details_json,'$.affected_uids') WHERE value=?)`,
			uid, action, run, "Check "+run, p.Revision, affected) != 1 {
			t.Fatalf("missing maintenance audit for %s and %s", run, affected)
		}
		t.Logf("%s: SSE, project read and audit agree on archived revision %s", run, p.Revision)
	}
}

func checkArchiveGuards(t *testing.T, s *stand, tool string, a args) {
	t.Helper()
	s.reject(t, s.agent, tool, a, domain.ErrCodeForbidden)
	without := maps.Clone(a)
	delete(without, "maintenance")
	if de := s.reject(t, s.harness, tool, without, domain.ErrCodePreconditionFailed); de.Details["reason"] != "project_archived" {
		t.Fatal(de)
	}
	for _, key := range []string{"maintenance_reason", "expected_project_revision"} {
		missing := maps.Clone(a)
		missing[key] = "  "
		s.reject(t, s.harness, tool, missing, domain.ErrCodeValidationError)
	}
	stale := maps.Clone(a)
	stale["expected_project_revision"] = strings.Repeat("0", 64)
	s.reject(t, s.harness, tool, stale, domain.ErrCodeConflict)
}

func retireWithAgentWrites(t *testing.T, s *stand, p domain.Project, retire args) app.RetireDocsResult {
	t.Helper()
	type reply struct {
		result *sdkmcp.CallToolResult
		err    error
	}
	start := make(chan struct{})
	results := make(chan reply, 2)
	for _, draft := range []args{
		writeArgs(p.ID, "agent", args{"title": "Ordinary draft"}),
		maintenanceArgs(p, "agent", args{"title": "Maintenance draft"}),
	} {
		go func() {
			<-start
			result, err := s.agent.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "create_ticket", Arguments: draft})
			results <- reply{result, err}
		}()
	}
	close(start)
	done := callToolJSON[app.RetireDocsResult](t, s.harness, "retire_docs", retire)
	var reasons []string
	for range 2 {
		r := <-results
		check(t, r.err)
		var de domain.DomainError
		check(t, json.Unmarshal([]byte(extractTextContent(t, r.result)), &de))
		reason, ok := de.Details["reason"].(string)
		if !r.result.IsError || !ok {
			t.Fatalf("unexpected agent result: %+v", r.result)
		}
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	if !slices.Equal(reasons, []string{"maintenance_not_allowed", "project_archived"}) || s.repo.CurrentTicketSeq(p.ID) != 0 ||
		s.count(t, "SELECT COUNT(*) FROM audit_events WHERE run_id='agent'") != 0 {
		t.Fatalf("concurrent agent calls: %v", reasons)
	}
	return done
}

func TestArchiveInvalidatesActivePlan(t *testing.T) {
	s := startStand(t, t.TempDir())
	p := s.project(t, archive, t.TempDir())
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(archive, "seed", args{
		"adrs": []args{{"title": "Decision"}},
		"docs": []args{{"doc_id": "docs/old", "title": "Old", "body": "[Open](scrolls://projects/" + p.ID + "/adr/ADR-001)", "external_source": "repo", "external_id": "navigation/old"}},
	}))
	doc := saved.Docs[0]
	request := writeArgs(archive, "switch", args{"docs": []args{{"doc_uid": doc.UID().String(), "expected_revision": doc.Revision, "target_uid": saved.ADRs[0].UID().String()}}, "expected_aliases_revision": saved.AliasesRevision})
	plan := preview[app.RetireDocsResult](t, s, "retire_docs", request)
	if plan.State != "planned" {
		t.Fatal(plan)
	}
	request["expected_plan_checksum"] = plan.PlanChecksum
	p = callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(archive, "close", args{"status": "archived", "expected_revision": p.Revision}))
	maps.Copy(request, maintenanceArgs(p, "switch", nil))
	s.reject(t, s.harness, "retire_docs", request, domain.ErrCodeConflict)
}

func TestArchiveMaintenance(t *testing.T) {
	s := startStand(t, t.TempDir())
	ws := t.TempDir()
	p := s.project(t, archive, ws)
	p = callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(archive, "close", args{"status": "archived", "expected_revision": p.Revision}))
	s.reject(t, s.harness, "set_project_status", maintenanceArgs(p, "reopen", args{"status": "active", "expected_revision": p.Revision}), domain.ErrCodeValidationError)

	// Seed through both existing maintenance tools after archiving.
	batch := maintenanceArgs(p, "import", args{
		"adrs": []args{{"title": "Decision"}},
		"docs": []args{{"doc_id": "docs/old", "title": "Old", "body": "Original note", "external_source": "repo", "external_id": "navigation/old"}},
	})
	batch["plan_id"] = preview[app.ImportBatchResult](t, s, "import_batch", batch).PlanID
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", batch)
	doc, adr := saved.Docs[0], saved.ADRs[0]
	docUID, adrUID := doc.UID().String(), adr.UID().String()
	put(t, ws, pngPath, minimalValidPNG)
	files := batchArgs(p, artifacts.BatchItem{Path: pngPath})
	maps.Copy(files, maintenanceArgs(p, "collect", nil))
	if preview[app.CollectArtifactsBatchResult](t, s, "collect_artifacts_batch", files).PlannedCount != 1 {
		t.Fatal("archive file not planned")
	}
	collected := s.collect(t, files)
	if collected.CopiedCount != 1 {
		t.Fatal(collected)
	}
	file := collected.Groups[0].Items[0]
	fileUID := p.ID + ":artifact:" + file.ArtifactID
	aliases := maintenanceArgs(p, "register", args{"expected_revision": saved.AliasesRevision, "aliases": []args{{"raw": "old/decision.md", "target_uid": docUID}}})
	checkArchiveGuards(t, s, "register_aliases", aliases)
	preview[app.RegisterAliasesResult](t, s, "register_aliases", aliases)
	event := watchArchive(t, s, p)
	reg := callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", aliases)
	event("register", "aliases.register", docUID)
	s.reject(t, s.harness, "register_aliases", aliases, domain.ErrCodeConflict)

	move := maintenanceArgs(p, "transfer", args{"owner_uid": p.UID().String(), "expected_revision": p.Revision,
		"new_owner_uid": adrUID, "expected_owner_revision": adr.Revision, "artifact_ids": []string{file.ArtifactID}})
	checkArchiveGuards(t, s, "rebind_artifacts", move)
	stale := maps.Clone(move)
	stale["expected_owner_revision"] = p.Revision
	s.reject(t, s.harness, "rebind_artifacts", stale, domain.ErrCodeConflict)
	transfer := func(a args) {
		t.Helper()
		preview[app.OperationResult](t, s, "rebind_artifacts", a)
		event := watchArchive(t, s, p)
		applied := callToolJSON[app.OperationResult](t, s.harness, "rebind_artifacts", a)
		event(a["run_id"].(string), "rebind_artifacts", fileUID)
		owner := s.entity(t, a["new_owner_uid"].(string))
		if applied.State != "applied" || len(owner.Artifacts) != 1 || owner.Artifacts[0].ArtifactID != file.ArtifactID || owner.Artifacts[0].SHA256 != file.SHA256 {
			t.Fatalf("attachment not transferred: %+v", applied)
		}
	}
	transfer(move)
	found := preview[app.RetireDocsResult](t, s, "retire_docs", maintenanceArgs(p, "discover", args{"prefix": "navigation/"}))
	if len(found.Docs) != 1 || found.Docs[0].DocUID != docUID {
		t.Fatal(found)
	}
	item := args{"doc_uid": docUID, "expected_revision": doc.Revision, "target_uid": adrUID}
	retire := maintenanceArgs(p, "retire", args{"docs": []args{item}, "expected_aliases_revision": reg.Revision})
	checkArchiveGuards(t, s, "retire_docs", retire)
	blocked := preview[app.RetireDocsResult](t, s, "retire_docs", retire)
	if blocked.State != "blocked" || !slices.Equal(blocked.Docs[0].Blockers, []string{"unique_content"}) {
		t.Fatal(blocked)
	}
	item["content_review"] = args{"decision": "preserve_snapshot", "reason": "Read note", "expected_body_sha256": blocked.Docs[0].BodySHA256}
	plan := preview[app.RetireDocsResult](t, s, "retire_docs", retire)
	retire["expected_plan_checksum"] = plan.PlanChecksum
	for key, value := range (args{"expected_aliases_revision": p.Revision, "maintenance_reason": "Different operation"}) {
		stale := maps.Clone(retire)
		stale[key] = value
		s.reject(t, s.harness, "retire_docs", stale, domain.ErrCodeConflict)
	}
	item["expected_revision"] = p.Revision
	s.reject(t, s.harness, "retire_docs", retire, domain.ErrCodeConflict)
	item["expected_revision"] = doc.Revision
	event = watchArchive(t, s, p)
	done := retireWithAgentWrites(t, s, p, retire)
	event("retire", "retire_docs", docUID)
	if done.State != "applied" || s.entity(t, docUID).UID != adrUID {
		t.Fatal(done)
	}

	// Simulate interruption after the durable audit append, before the
	// final journal update. Startup must replay the committed operation.
	op, err := s.repo.ReadRetirement(p.ID, done.OperationID)
	check(t, err)
	op.State = fsrepo.Applying
	data, err := json.Marshal(op)
	check(t, err)
	check(t, s.repo.WriteFileAtomic(op.Path(), data))
	check(t, s.repo.WriteFileAtomic("projects/"+p.ID+"/aliases.yaml", op.AliasesBefore))
	s = s.rebuild(t)
	if current := s.entity(t, p.UID().String()); current.Status != "archived" || current.Revision != p.Revision || s.entity(t, docUID).UID != adrUID {
		t.Fatal("archive recovery lost the redirect or project status")
	}
	undo := maintenanceArgs(p, "restore", args{"operation_id": done.OperationID})
	checkArchiveGuards(t, s, "rollback_retired_docs", undo)
	undo["project"] = active
	s.reject(t, s.harness, "rollback_retired_docs", undo, domain.ErrCodeValidationError)
	delete(undo, "project")
	preview[app.RollbackRetiredDocsResult](t, s, "rollback_retired_docs", undo)
	event = watchArchive(t, s, p)
	restored := callToolJSON[app.RollbackRetiredDocsResult](t, s.harness, "rollback_retired_docs", undo)
	event("restore", "rollback_retired_docs", docUID)
	if restored.State != "rolled_back" || s.entity(t, docUID).Revision != doc.Revision {
		t.Fatal(restored)
	}
	move["run_id"], move["maintenance_reason"] = "return", "Check return"
	move["owner_uid"], move["new_owner_uid"] = adrUID, p.UID().String()
	move["expected_revision"], move["expected_owner_revision"] = adr.Revision, p.Revision
	transfer(move)
	s.reject(t, s.agent, "create_ticket", writeArgs(archive, "retry", args{"title": "Still closed"}), domain.ErrCodePreconditionFailed)
	if s.count(t, "SELECT COUNT(*) FROM audit_events WHERE action='project.set_status'") != 1 {
		t.Fatal("unexpected project status change")
	}
}
