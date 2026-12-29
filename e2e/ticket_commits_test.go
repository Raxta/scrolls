package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/gitread"
)

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	check(t, err)
	return strings.TrimSuffix(string(out), "\n")
}

func isolatedGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git required for local commit tests")
	}
	for _, env := range os.Environ() {
		if key, _, _ := strings.Cut(env, "="); strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			t.Setenv(key, "")
			check(t, os.Unsetenv(key))
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_AUTHOR_DATE", "2019-07-11T13:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2020-09-10T11:12:13+03:00")
}

func TestTicketCommits(t *testing.T) {
	isolatedGit(t)
	ws := initTempGitWorkspace(t)
	git := func(args ...string) string { return gitOutput(t, ws, args...) }
	file := func(name, body string) { check(t, os.WriteFile(filepath.Join(ws, name), []byte(body+"\n"), 0644)) }
	root := git("rev-parse", "HEAD")
	file(".gitattributes", "*.txt diff=check")
	file("other.txt", "unrelated change")
	git("add", ".")
	git("commit", "-m", "unrelated")
	file("one file.txt", "ticket change")
	file("два.txt", "second path")
	git("add", ".")
	git("commit", "-m", "Только тикет")
	id := git("rev-parse", "HEAD")
	when := git("show", "-s", "--format=%cI", id)
	paths := git("diff", "--no-renames", "--name-only", "-z", id+"^", id, "--")
	patch := git("diff", "--no-renames", id+"^", id, "--")
	git("tag", "-a", "annotated", "-m", "tag")
	file("one file.txt", "later change")
	git("commit", "-am", "another change")
	head := git("rev-parse", "HEAD")
	file("one file.txt", "staged")
	git("add", "one file.txt")
	file("one file.txt", "dirty")
	git("replace", id, head)
	// A local log encoding must not corrupt the Cyrillic subject in MCP JSON.
	git("config", "i18n.logOutputEncoding", "CP1251")
	git("config", "diff.external", "nonexistent-external-diff")
	git("config", "diff.check.textconv", "nonexistent-textconv")
	before := treeHashes(t, ws)
	s := startStand(t, t.TempDir())
	project := s.project(t, "demo", ws)
	create := func(title string) domain.Ticket {
		return callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "new", args{"title": title, "status": "ready"}))
	}
	link := func(ticket domain.Ticket, commits ...args) args {
		return writeArgs("demo", "attach", args{"actor": "tester", "ticket_id": ticket.ID, "expected_revision": ticket.Revision, "commits": commits})
	}
	one := func(id string) args { return args{"commit_id": id} }
	ticket := create("first")
	list := args{"project": "demo", "ticket_id": ticket.ID}
	if got := callToolJSON[app.TicketCommitList](t, s.agent, "list_ticket_commits", list); len(got.Commits) != 0 {
		t.Fatal("unexpected automatic link")
	}
	for _, bad := range []string{"HEAD", id[:10], "--all", id + "^", " " + id} {
		s.reject(t, s.agent, "link_ticket_commits", link(ticket, one(bad)), domain.ErrCodeValidationError)
	}
	for _, bad := range []string{strings.Repeat("0", 40), git("rev-parse", "HEAD:tracked.go"), git("rev-parse", "annotated")} {
		s.reject(t, s.harness, "link_ticket_commits", link(ticket, one(id), one(bad)), domain.ErrCodePreconditionFailed)
	}
	request := link(ticket, one(root), one(id), one(strings.ToUpper(id)))
	if got := preview[domain.Ticket](t, s, "link_ticket_commits", request); len(got.Commits) != 2 {
		t.Fatalf("preview returned %+v", got.Commits)
	}
	ticket = callToolJSON[domain.Ticket](t, s.agent, "link_ticket_commits", request)
	if ticket.Status != "ready" || len(ticket.Worklog) != 0 || len(ticket.Commits) != 2 {
		t.Fatalf("unexpected ticket: %+v", ticket)
	}
	s.reject(t, s.agent, "link_ticket_commits", request, domain.ErrCodeConflict)
	s.unchanged(t, func() {
		repeat := callToolJSON[domain.Ticket](t, s.harness, "link_ticket_commits", link(ticket, one(id)))
		if repeat.Revision != ticket.Revision || !reflect.DeepEqual(repeat.Commits, ticket.Commits) {
			t.Fatalf("duplicate changed ticket: %+v", repeat)
		}
	})
	shared := callToolJSON[domain.Ticket](t, s.harness, "link_ticket_commits", link(create("second"), one(id)))
	if len(shared.Commits) != 1 || shared.Commits[0].CommitID != id {
		t.Fatalf("shared commit: %+v", shared)
	}
	ticket = callToolJSON[domain.Ticket](t, s.agent, "append_ticket_worklog", writeArgs("demo", "note", args{
		"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "body": "Note",
	}))
	ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_status", writeArgs("demo", "close", args{
		"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "status": "done",
	}))
	closedAt := ticket.UpdatedAt
	verify := func(got app.TicketCommitList) {
		t.Helper()
		if len(got.Commits) != 2 || got.Revision != ticket.Revision || got.Status != "done" || got.ClosedAt == nil || !got.ClosedAt.Equal(closedAt) {
			t.Fatalf("unexpected commit list: %+v", got)
		}
		for _, entry := range got.Commits {
			if entry.Error != nil || entry.Git == nil {
				t.Fatalf("cannot read %s: %v", entry.CommitID, entry.Error)
			}
		}
		if !slices.Equal(got.Commits[0].Git.Paths, []string{"tracked.go"}) {
			t.Fatalf("wrong root diff: %+v", got.Commits[0])
		}
		entry := got.Commits[1]
		info := entry.Git
		if entry.CommitID != id || entry.Actor != "tester" || entry.RunID != "attach" || entry.LinkedAt.IsZero() ||
			info.Subject != "Только тикет" || info.CommittedAt.Format(time.RFC3339) != when || strings.Join(info.Paths, "\x00")+"\x00" != paths {
			t.Fatalf("metadata mismatch: %+v, %+v", entry, info)
		}
		args := strings.Fields(info.DiffCommand)
		if args[0] != "git" || git(args[1:]...) != patch {
			t.Fatalf("wrong patch for %s", info.DiffCommand)
		}
		var fm struct{ Commits []domain.TicketCommit }
		card := s.entity(t, ticket.UID().String())
		check(t, json.Unmarshal([]byte(card.FrontmatterJSON), &fm))
		if !reflect.DeepEqual(fm.Commits, ticket.Commits) || card.Revision != ticket.Revision {
			t.Fatalf("index does not match: %+v", fm)
		}
		if s.count(t, `SELECT COUNT(*) FROM audit_events WHERE action='ticket.link_commits' AND actor='tester' AND role='agent' AND run_id='attach' AND json_extract(details_json, '$.commits[1].commit_id')=?`, id) != 1 {
			t.Fatal("missing or duplicate link audit event")
		}
		compareHashes(t, before, treeHashes(t, ws))
	}
	verify(callToolJSON[app.TicketCommitList](t, s.harness, "list_ticket_commits", list))
	s = s.rebuild(t)
	verify(callToolJSON[app.TicketCommitList](t, s.agent, "list_ticket_commits", list))

	// Simulate history that is no longer present after a rewrite.
	replacement := initTempGitWorkspace(t)
	runGit(t, replacement, "commit", "--allow-empty", "-m", "squash")
	next := gitOutput(t, replacement, "rev-parse", "HEAD")
	project = callToolJSON[domain.Project](t, s.harness, "update_project", writeArgs("demo", "rewrite", args{"workspace_root": replacement, "expected_revision": project.Revision}))
	change := args{"commit_id": next, "replaces": []string{root, id}}
	ticket = callToolJSON[domain.Ticket](t, s.harness, "link_ticket_commits", link(ticket, change))
	got := callToolJSON[app.TicketCommitList](t, s.agent, "list_ticket_commits", list)
	if len(got.Commits) != 3 || got.Commits[1].CommitID != id || got.Commits[1].Error == nil || got.Commits[1].Git != nil ||
		!slices.Equal(got.Commits[2].Replaces, []string{root, id}) || got.Commits[2].Git == nil || len(got.Commits[2].Git.Paths) != 0 ||
		got.ClosedAt == nil || !got.ClosedAt.Equal(closedAt) || ticket.Status != "done" {
		t.Fatalf("wrong history after replacement: %+v", got)
	}
	s.reject(t, s.harness, "link_ticket_commits", link(ticket, args{"commit_id": head, "replaces": []string{id}}), domain.ErrCodeValidationError)
	callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs("demo", "pause", args{"status": "paused", "expected_revision": project.Revision}))
	s.reject(t, s.agent, "link_ticket_commits", link(shared, one(next)), domain.ErrCodePreconditionFailed)
}

func TestTicketCommitInvalidSubject(t *testing.T) {
	isolatedGit(t)
	ws := initTempGitWorkspace(t)
	// Write the object directly because git commit can recode invalid input.
	raw := gitOutput(t, ws, "cat-file", "commit", "HEAD")
	headers, _, _ := strings.Cut(raw, "\n\n")
	cmd := exec.CommandContext(t.Context(), "git", "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir = ws
	cmd.Stdin = strings.NewReader(headers + "\n\ninvalid \xff\n")
	out, err := cmd.Output()
	check(t, err)
	info, err := gitread.Inspect(t.Context(), ws, strings.TrimSpace(string(out)))
	if de, ok := domain.AsDomainError(err); !ok || de.Details["reason"] != "invalid_subject" || info != nil {
		t.Fatalf("invalid subject was not reported: %+v, %v", info, err)
	}
}

func TestTicketCommitLocalOnly(t *testing.T) {
	isolatedGit(t)
	ws := initTempGitWorkspace(t)
	id := gitOutput(t, ws, "rev-parse", "HEAD")
	inside := filepath.Join(ws, "sub")
	check(t, os.Mkdir(inside, 0755))
	reason := func(root, want string) {
		t.Helper()
		err := gitread.Check(t.Context(), root, id)
		if de, ok := domain.AsDomainError(err); !ok || de.Details["reason"] != want {
			t.Fatalf("want %s, got %v", want, err)
		}
	}
	reason("", "workspace_unavailable")
	reason(filepath.Join(ws, "missing"), "workspace_unavailable")
	reason(inside, "repository_unavailable")
	// A local promisor contains the requested commit. Git must not fetch it.
	runGit(t, inside, "init")
	runGit(t, inside, "config", "remote.origin.url", ws)
	runGit(t, inside, "config", "remote.origin.promisor", "true")
	runGit(t, inside, "config", "remote.origin.partialclonefilter", "blob:none")
	before := treeHashes(t, inside)
	t.Setenv("GIT_DIR", filepath.Join(ws, ".git"))
	reason(inside, "commit_unavailable")
	compareHashes(t, before, treeHashes(t, inside))
	t.Setenv("PATH", t.TempDir())
	reason(ws, "git_unavailable")
}

func TestTicketCommitSHA256Merge(t *testing.T) {
	isolatedGit(t)
	t.Setenv("GIT_DEFAULT_HASH", "sha256")
	ws := initTempGitWorkspace(t)
	git := func(args ...string) string { return gitOutput(t, ws, args...) }
	root := git("rev-parse", "HEAD")
	if len(root) != 64 {
		t.Skip("Git does not support SHA-256 repositories")
	}
	if err := gitread.Check(t.Context(), ws, root[:40]); err == nil {
		t.Fatal("a 40-digit SHA-256 abbreviation was accepted")
	}
	file := func(name string) { check(t, os.WriteFile(filepath.Join(ws, name), []byte(name), 0644)) }
	file("first")
	git("add", ".")
	git("commit", "-m", "first parent")
	first := git("rev-parse", "HEAD")
	file("second")
	git("add", ".")
	tree := git("write-tree")
	second := git("commit-tree", tree, "-p", root, "-m", "second parent")
	merge := git("commit-tree", tree, "-p", first, "-p", second, "-m", "merge")
	info, err := gitread.Inspect(t.Context(), ws, merge)
	check(t, err)
	if !slices.Equal(info.Paths, []string{"second"}) {
		t.Fatalf("wrong merge comparison: %+v", info)
	}
	check(t, os.WriteFile(filepath.Join(ws, ".git", "shallow"), []byte(merge+"\n"), 0644))
	info, err = gitread.Inspect(t.Context(), ws, merge)
	if de, ok := domain.AsDomainError(err); !ok || de.Details["reason"] != "parent_unavailable" || info == nil || info.DiffCommand != "" {
		t.Fatalf("shallow boundary reported as a root: %+v, %v", info, err)
	}
}
