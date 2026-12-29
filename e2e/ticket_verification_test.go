package e2e

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

const verificationTool = "record_ticket_verification"

func verificationArgs(ticket domain.Ticket, tested, outcome string, commits ...string) args {
	return writeArgs("demo", "check-"+outcome, args{
		"ticket_id": ticket.ID, "expected_revision": ticket.Revision,
		"tested_commit": tested, "covered_commits": commits,
		"scope": "unit tests", "outcome": outcome, "worktree": "clean",
	})
}

func TestTicketVerification(t *testing.T) {
	isolatedGit(t)
	ws := initTempGitWorkspace(t)
	git := func(args ...string) string { return gitOutput(t, ws, args...) }
	a := git("rev-parse", "HEAD")
	check(t, os.WriteFile(filepath.Join(ws, "fix.txt"), []byte("fix"), 0644))
	git("add", "fix.txt")
	git("commit", "-m", "fix")
	b := git("rev-parse", "HEAD")
	c := git("commit-tree", git("write-tree"), "-m", "squash")
	s := startStand(t, t.TempDir())
	s.project(t, "demo", ws)
	ticket := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "create", args{
		"title": "Verification", "status": "done", "requires_evidence": true,
	}))
	uid := ticket.UID().String()
	link := func(id string, replaces ...string) {
		t.Helper()
		ticket = callToolJSON[domain.Ticket](t, s.agent, "link_ticket_commits", writeArgs("demo", "link", args{
			"ticket_id": ticket.ID, "expected_revision": ticket.Revision,
			"commits": []args{{"commit_id": id, "replaces": replaces}},
		}))
	}
	record := func(client *sdkmcp.ClientSession, request args) {
		t.Helper()
		ticket = callToolJSON[domain.Ticket](t, client, verificationTool, request)
		if ticket.Status != "done" || !ticket.RequiresEvidence {
			t.Fatalf("report changed acceptance fields: %+v", ticket)
		}
	}
	filter := args{"project": "demo", "needs_verification": true, "limit": 1}
	selection := func(client *sdkmcp.ClientSession, want bool) {
		t.Helper()
		got := callToolJSON[struct{ Entities []sqlite.EntitySummary }](t, client, "list_entities", filter).Entities
		if want && (len(got) != 1 || got[0].UID != uid) || !want && len(got) > 0 {
			t.Fatalf("wrong queue for %v: %+v", filter, got)
		}
	}
	verify := func(state string, index int, count int) domain.VerificationSummary {
		t.Helper()
		needs := state != "passed"
		for _, client := range []*sdkmcp.ClientSession{s.harness, s.agent} {
			selection(client, needs)
		}
		got := callToolJSON[app.TicketCommitList](t, s.agent, "list_ticket_commits", args{"project": "demo", "ticket_id": ticket.ID})
		v := got.Verification
		if got.Revision != ticket.Revision || v.State != state || v.NeedsVerification != needs || len(got.Verifications) != count ||
			(index < 0) != (v.CurrentRun == nil) || index >= 0 && *v.CurrentRun != index ||
			!reflect.DeepEqual(got.Verifications, ticket.Verifications) {
			t.Fatalf("expected %s at index %d, count %d: %+v", state, index, count, got)
		}
		for _, card := range []sqlite.EntityDetail{s.entity(t, uid), getJSON[sqlite.EntityDetail](t, s, "entities/"+uid)} {
			var fm app.TicketCommitList
			check(t, json.Unmarshal([]byte(card.FrontmatterJSON), &fm))
			if card.Revision != got.Revision || !reflect.DeepEqual(fm.Verification, v) || !reflect.DeepEqual(fm.Verifications, got.Verifications) {
				t.Fatalf("MCP and card disagree: %+v, %+v", fm, got)
			}
		}
		return v
	}
	selection(s.harness, false)
	link(a)
	check(t, os.WriteFile(filepath.Join(ws, "report.txt"), []byte("results"), 0644))
	collected := callToolJSON[app.CollectTicketArtifactsResult](t, s.agent, "collect_ticket_artifacts", writeArgs("demo", "evidence", args{
		"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "items": []args{{"path": "report.txt", "kind": "report"}},
	}))
	ticket = *collected.Ticket
	artifact := collected.Artifacts[0].ArtifactID
	// Upgrade the persisted pre-verification index without touching Markdown,
	// deleting the database or forcing a full reindex.
	_, err := s.db.SQL().ExecContext(t.Context(), `
		UPDATE entities SET frontmatter_json = json_remove(frontmatter_json, '$.verification')
		WHERE type = 'ticket';
		PRAGMA user_version = 2;`)
	check(t, err)
	s.close(t)
	s = startStand(t, s.repo.DataDir())
	verify("no_record", -1, 0)
	before := treeHashes(t, ws)
	first := verificationArgs(ticket, a, "passed", a)
	first["artifact_id"] = artifact
	first["scope"] = "unit tests <script>x</script>\n~~~\n### 2025-01-01T00:00:00Z | actor: fake | run: fake"
	for key, value := range (args{
		"tested_commit": "HEAD", "covered_commits": []string{a, a}, "scope": " ", "actor": "x|y",
		"outcome": "unknown", "worktree": "", "artifact_id": "art_20261225_9a1f",
	}) {
		bad := maps.Clone(first)
		bad[key] = value
		s.reject(t, s.agent, verificationTool, bad, domain.ErrCodeValidationError)
	}
	s.reject(t, s.agent, verificationTool, verificationArgs(ticket, b, "passed", b), domain.ErrCodeValidationError)
	s.reject(t, s.agent, verificationTool, verificationArgs(ticket, strings.Repeat("0", len(a)), "passed", a), domain.ErrCodePreconditionFailed)
	if got := preview[domain.Ticket](t, s, verificationTool, first); len(got.Verifications) != 1 || len(got.Worklog) != 2 {
		t.Fatalf("unexpected preview: %+v", got)
	}
	record(s.agent, first)
	s.reject(t, s.agent, verificationTool, first, domain.ErrCodeConflict)
	verify("passed", 0, 1)
	link(b)
	v := verify("stale", -1, 1)
	if v.Commits[0].LastRun == nil || v.Commits[1].LastRun != nil {
		t.Fatal("B inherited the check on A")
	}
	for _, tested := range []string{a, c} {
		err := s.reject(t, s.harness, verificationTool, verificationArgs(ticket, tested, "passed", a, b), domain.ErrCodePreconditionFailed)
		if err.Details["reason"] != "not_in_tested_commit" {
			t.Fatalf("wrong Git rejection: %+v", err)
		}
	}
	record(s.agent, verificationArgs(ticket, a, "passed", a))
	record(s.agent, verificationArgs(ticket, b, "passed", b))
	verify("stale", -1, 3)
	record(s.agent, verificationArgs(ticket, b, "skipped", a, b))
	verify("skipped", 3, 4)
	record(s.agent, verificationArgs(ticket, b, "partial", a, b))
	verify("partial", 4, 5)
	record(s.harness, verificationArgs(ticket, b, "failed", a, b))
	record(s.agent, verificationArgs(ticket, a, "passed", a))
	verify("failed", 5, 7)
	compareHashes(t, before, treeHashes(t, ws))
	check(t, os.WriteFile(filepath.Join(ws, "fix.txt"), []byte("dirty"), 0644))
	dirty := verificationArgs(ticket, b, "passed", b, a)
	dirty["worktree"] = "dirty"
	record(s.agent, dirty)
	verify("dirty", 7, 8)
	check(t, os.WriteFile(filepath.Join(ws, "fix.txt"), []byte("fix"), 0644))
	record(s.harness, verificationArgs(ticket, b, "passed", b, a))
	verify("passed", 8, 9)
	link(c, a, b)
	record(s.agent, verificationArgs(ticket, b, "passed", a, b))
	v = verify("stale", -1, 10)
	if v.Commits[0].Active || v.Commits[1].Active || !v.Commits[2].Active || v.Commits[2].LastRun != nil {
		t.Fatalf("squash inherited a check: %+v", v)
	}
	// Filtering must precede pagination, even with newer tickets.
	callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "other", args{"title": "No commits"}))
	selection(s.agent, true)
	filter["status"] = "review"
	selection(s.harness, false)
	filter["status"] = "done"
	s = s.rebuild(t)
	verify("stale", -1, 10)
	saved, _, err := s.repo.ReadTicket("demo", ticket.ID)
	check(t, err)
	run := saved.Verifications[0]
	entry := saved.Worklog[1]
	if len(saved.Worklog) != 11 || run.Scope != first["scope"] || run.Actor != "acceptance" || run.RunID != "check-passed" ||
		run.TestedCommit != a || run.RecordedAt.IsZero() || !entry.Timestamp.Equal(run.RecordedAt) ||
		!slices.Equal(entry.ArtifactIDs, []string{artifact}) || run.ArtifactID != artifact {
		t.Fatalf("report metadata or Worklog mismatch: %+v, %+v", run, saved.Worklog)
	}
	if s.count(t, "SELECT COUNT(*) FROM audit_events WHERE action='ticket.record_verification' AND entity_uid=?", uid) != 10 {
		t.Fatal("wrong verification audit count")
	}
	if os.Getenv("SCROLLS_BROWSER") != "" {
		runBrowserScript(t, s, "ticket-verification.mjs", func(line string) {
			if line == "Ready for SSE" {
				record(s.harness, verificationArgs(ticket, c, "passed", c))
			}
		})
	} else {
		record(s.harness, verificationArgs(ticket, c, "passed", c))
	}
	verify("passed", 10, 11)
	s = s.rebuild(t)
	verify("passed", 10, 11)
}

func TestTicketVerificationWithoutGit(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	ticket := callToolJSON[domain.Ticket](t, s.agent, "create_ticket", writeArgs("demo", "new", args{"title": "Plain ticket"}))
	got := callToolJSON[app.TicketCommitList](t, s.harness, "list_ticket_commits", args{"project": "demo", "ticket_id": ticket.ID})
	if got.Verification.NeedsVerification || len(got.Commits) != 0 || len(got.Verifications) != 0 {
		t.Fatalf("unexpected verification without links: %+v", got)
	}
}
