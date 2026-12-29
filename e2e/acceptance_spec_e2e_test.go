package e2e

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
	"scrolls/internal/transport/httpapi"
	"scrolls/internal/transport/mcp"
	"scrolls/web"
)

type args = map[string]any

const (
	active  = "demo-active"
	archive = "demo-archive"
	goal    = "## Goal\nShip Demo A1.\n\n## Completion criteria\nAll checks pass."
)

type stand struct {
	repo           *fsrepo.Repository
	vault          *artifacts.Vault
	db             *sqlite.DB
	idx            *sqlite.Indexer
	bus            *audit.EventBus
	server         *httptest.Server
	harness, agent *sdkmcp.ClientSession
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Use the real HTTP transports in process so faults and recovery run under -race.
// The test controls dirty retries explicitly to observe the state before repair.
func startStand(t *testing.T, dir string) *stand {
	t.Helper()
	ctx := t.Context()
	repo, err := fsrepo.New(dir)
	check(t, err)
	check(t, repo.Init())
	vault, err := artifacts.NewVault(dir, 10<<20)
	check(t, err)
	db, err := sqlite.Open(ctx, filepath.Join(repo.IndexDir(), "index.db"))
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	idx, err := sqlite.NewIndexer(db, dir)
	check(t, err)
	_, err = idx.SyncOnStartup(ctx)
	check(t, err)
	check(t, repo.InitCounters())
	log, err := audit.NewLogger(ctx, dir, db)
	check(t, err)
	bus := audit.NewEventBus(64)
	t.Cleanup(bus.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := app.NewService(app.Config{Repo: repo, Vault: vault, DB: db, Indexer: idx, AuditLog: log, Events: bus, Logger: logger})
	check(t, err)
	rpc, err := mcp.NewServer(mcp.Config{Service: svc, HarnessToken: e2eHarnessToken, AgentToken: e2eAgentToken, Logger: logger})
	check(t, err)
	dist, err := web.DistFS()
	check(t, err)
	api, err := httpapi.NewRouter(httpapi.Config{Service: svc, HarnessToken: e2eHarnessToken, AgentToken: e2eAgentToken, StaticFS: dist, Logger: logger})
	check(t, err)
	mux := http.NewServeMux()
	rpc.RegisterRoutes(mux)
	api.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &stand{repo: repo, vault: vault, db: db, idx: idx, bus: bus, server: srv,
		harness: connectMCPClientWithTimeout(t, srv.URL+mcp.PathHarness, e2eHarnessToken, 3*time.Minute),
		agent:   connectMCPClient(t, srv.URL+mcp.PathAgent, e2eAgentToken)}
}

func (s *stand) close(t *testing.T) {
	t.Helper()
	s.agent.Close()
	s.harness.Close()
	s.server.Close()
	s.bus.Close()
	check(t, s.db.Close())
}

func (s *stand) rebuild(t *testing.T) *stand {
	t.Helper()
	s.close(t)
	check(t, os.Remove(filepath.Join(s.repo.IndexDir(), "index.db")))
	next := startStand(t, s.repo.DataDir())
	result, err := next.idx.FullReindex(t.Context())
	check(t, err)
	if result.ValidationErrors != 0 {
		t.Fatalf("reindex: %+v", result)
	}
	return next
}

func writeArgs(project, run string, fields args) args {
	a := args{"actor": "acceptance", "run_id": run, "project": project}
	maps.Copy(a, fields)
	return a
}

func (s *stand) project(t *testing.T, id, workspace string) domain.Project {
	t.Helper()
	prefix := "APP"
	if id == archive {
		prefix = "OLD"
	}
	return callToolJSON[domain.Project](t, s.harness, "create_project", args{"actor": "acceptance", "run_id": "setup", "id": id, "prefix": prefix, "title": id, "workspace_root": workspace})
}

func (s *stand) entity(t *testing.T, uid string) sqlite.EntityDetail {
	t.Helper()
	return callToolJSON[sqlite.EntityDetail](t, s.agent, "get_entity", args{"uid": uid})
}

func (s *stand) count(t *testing.T, query string, params ...any) int {
	t.Helper()
	var n int
	check(t, s.db.SQL().QueryRow(query, params...).Scan(&n))
	return n
}

func treeHashes(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	hashes := map[string][32]byte{}
	check(t, filepath.WalkDir(root, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == filepath.Join(root, fsrepo.DirIndex) {
				return filepath.SkipDir
			}
			return nil
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		hashes[strings.TrimPrefix(name, root)] = sha256.Sum256(content)
		return nil
	}))
	return hashes
}

// A separate SQLite connection detects commits, including changes to FTS.
// The SSE handler receives events from this same bus synchronously on publish.
func (s *stand) unchanged(t *testing.T, action func()) {
	t.Helper()
	counters := func() [9]int {
		return [9]int{
			s.repo.CurrentTicketSeq(active), s.repo.CurrentEpicSeq(active), s.repo.CurrentADRSeq(active),
			s.repo.CurrentTicketSeq(archive), s.repo.CurrentEpicSeq(archive), s.repo.CurrentADRSeq(archive),
			s.repo.CurrentTicketSeq("demo"), s.repo.CurrentEpicSeq("demo"), s.repo.CurrentADRSeq("demo"),
		}
	}
	seq := counters()
	before := treeHashes(t, s.repo.DataDir())
	observer, err := sql.Open("sqlite", filepath.Join(s.repo.IndexDir(), "index.db"))
	check(t, err)
	defer observer.Close()
	conn, err := observer.Conn(t.Context())
	check(t, err)
	defer conn.Close()
	version := func() int {
		var v int
		check(t, conn.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&v))
		return v
	}
	v := version()
	events, stop := s.bus.Subscribe()
	defer stop()
	action()
	compareHashes(t, before, treeHashes(t, s.repo.DataDir()))
	if got := counters(); got != seq {
		t.Fatalf("sequence counters changed from %v to %v", seq, got)
	}
	if version() != v {
		t.Fatal("unexpected SQLite commit")
	}
	select {
	case ev := <-events:
		t.Fatalf("unexpected SSE event: %+v", ev)
	default:
	}
}

func (s *stand) reject(t *testing.T, client *sdkmcp.ClientSession, tool string, a args, code domain.ErrorCode) domain.DomainError {
	t.Helper()
	var de domain.DomainError
	s.unchanged(t, func() { de = callToolExpectDomainError(t, client, tool, a, code) })
	return de
}

func preview[T any](t *testing.T, s *stand, tool string, a args) T {
	t.Helper()
	var result T
	s.unchanged(t, func() {
		p := maps.Clone(a)
		p["dry_run"] = true
		got := callToolJSON[struct {
			DryRun    bool `json:"dry_run"`
			Persisted *bool
			Result    T
		}](t, s.harness, tool, p)
		if !got.DryRun || got.Persisted == nil || *got.Persisted {
			t.Fatalf("%s: invalid preview", tool)
		}
		result = got.Result
	})
	return result
}

func epicContext(t *testing.T, client *sdkmcp.ClientSession, id string) sqlite.EpicContext {
	t.Helper()
	return callToolJSON[sqlite.EpicContext](t, client, "get_epic_context", args{"project": active, "epic_id": id})
}

func (s *stand) checkA1(t *testing.T) {
	t.Helper()
	for _, client := range []*sdkmcp.ClientSession{s.harness, s.agent} {
		ctx := epicContext(t, client, "EPIC-001")
		e := ctx.Epic
		if e.Status != "active" || e.Total != 17 || e.Done != 15 || e.Progress == nil || *e.Progress != 15.0/17 || e.ByStatus["review"] != 1 || e.ByStatus["in_progress"] != 1 || ctx.BlockingTickets.Total != 2 {
			t.Fatalf("Demo A1: %+v", e)
		}
	}
}

func TestAcceptanceEpics(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	createEpic := func(t *testing.T, title string, fields args) domain.Epic {
		a := writeArgs(active, "epic", fields)
		a["title"], a["body"] = title, goal
		return callToolJSON[domain.Epic](t, s.harness, "create_epic", a)
	}
	status := func(e domain.Epic, state string) args {
		return writeArgs(active, "status", args{"epic_id": e.ID, "expected_revision": e.Revision, "status": state})
	}
	ticket := func(t *testing.T, e domain.Epic, state string) domain.Ticket {
		return callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(active, "task", args{"title": "Check " + state, "status": state, "epic_id": e.ID}))
	}
	t.Run("E01", func(t *testing.T) {
		e := createEpic(t, "Demo A1", nil)
		e = callToolJSON[domain.Epic](t, s.harness, "update_epic_status", status(e, "active"))
		for range 15 {
			ticket(t, e, "done")
		}
		review, work := ticket(t, e, "review"), ticket(t, e, "in_progress")
		s.checkA1(t)
		de := s.reject(t, s.harness, "update_epic_status", status(e, "done"), domain.ErrCodePreconditionFailed)
		if fmt.Sprint(de.Details["blocking_uids"]) != fmt.Sprint([]string{review.UID().String(), work.UID().String()}) {
			t.Fatal(de)
		}
		for _, item := range []domain.Ticket{review, work} {
			callToolJSON[domain.Ticket](t, s.harness, "update_ticket_status", writeArgs(active, "done", args{"ticket_id": item.ID, "expected_revision": item.Revision, "status": "done"}))
		}
		if got := epicContext(t, s.agent, e.ID).Epic; got.Status != "active" || got.Done != 17 || got.Revision != e.Revision {
			t.Fatal(got)
		}
	})
	t.Run("E02", func(t *testing.T) {
		e := createEpic(t, "Cancellations", nil)
		for n := 0; n < 2; n++ {
			if got := epicContext(t, s.agent, e.ID).Epic; got.Total != n || got.Canceled != n || got.Progress != nil {
				t.Fatal(got)
			}
			if n == 0 {
				ticket(t, e, "canceled")
			}
		}
		ticket(t, e, "done")
		ticket(t, e, "done")
		if got := epicContext(t, s.agent, e.ID).Epic; got.Total != 3 || got.Canceled != 1 || got.Done != 2 || got.Progress == nil || *got.Progress != 1 {
			t.Fatal(got)
		}
	})
	t.Run("E03", func(t *testing.T) {
		adr := callToolJSON[domain.ADR](t, s.harness, "create_adr", writeArgs(active, "adr", args{"title": "Shared"}))
		shared := args{"related_adrs": []string{adr.ID}}
		a, b := createEpic(t, "A", shared), createEpic(t, "B", shared)
		item := ticket(t, a, "ready")
		for i, target := range []any{b.ID, nil} {
			item = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", writeArgs(active, "transfer", args{"ticket_id": item.ID, "expected_revision": item.Revision, "epic_id": target}))
			for id, n := range map[string]int{a.ID: 0, b.ID: 1 - i} {
				c := epicContext(t, s.agent, id)
				if c.Epic.Total != n || c.Tickets.Total != n || c.ADRs.Total != 1 || c.ADRs.Items[0].UID != adr.UID().String() {
					t.Fatalf("%s: %+v", id, c)
				}
			}
		}
		list := callToolJSON[struct{ Entities []sqlite.EntitySummary }](t, s.agent, "list_entities", args{"project": active, "type": "ticket", "without_epic": true})
		if item.EpicID != nil || len(list.Entities) != 1 || list.Entities[0].UID != item.UID().String() || s.count(t, "SELECT count(*) FROM entities WHERE type='adr'") != 1 {
			t.Fatal(list)
		}
	})
	t.Run("E04", func(t *testing.T) {
		first := createEpic(t, "First", nil)
		second := createEpic(t, "Second", args{"depends_on": []string{first.ID}})
		for _, dep := range []string{first.ID, second.ID} {
			de := s.reject(t, s.harness, "update_epic", writeArgs(active, "cycle", args{"epic_id": first.ID, "expected_revision": first.Revision, "depends_on": []string{dep}}), domain.ErrCodeValidationError)
			if de.Details["reason"] == nil {
				t.Fatal(de)
			}
		}
		de := s.reject(t, s.harness, "update_epic_status", status(second, "active"), domain.ErrCodePreconditionFailed)
		if fmt.Sprint(de.Details["blocking_uids"]) != "["+first.UID().String()+"]" {
			t.Fatal(de)
		}
		first = callToolJSON[domain.Epic](t, s.harness, "update_epic_status", status(first, "active"))
		task := ticket(t, first, "done")
		callToolJSON[domain.Epic](t, s.harness, "update_epic_status", status(first, "done"))
		s.reject(t, s.harness, "update_ticket_fields", writeArgs(active, "edit", args{"ticket_id": task.ID, "expected_revision": task.Revision, "epic_id": nil}), domain.ErrCodePreconditionFailed)
	})
	t.Run("R01", func(t *testing.T) {
		a := writeArgs(active, "draft", args{"title": "Draft"})
		for _, tool := range []string{"create_epic", "update_epic", "update_epic_status", "assign_tickets_epic", "retire_docs", "import_batch"} {
			s.reject(t, s.agent, tool, a, domain.ErrCodeForbidden)
		}
		a["epic_id"] = "EPIC-001"
		s.reject(t, s.agent, "create_ticket", a, domain.ErrCodeForbidden)
		delete(a, "epic_id")
		d := callToolJSON[domain.Ticket](t, s.agent, "create_ticket", a)
		ctx := callToolJSON[sqlite.ProjectContext](t, s.agent, "get_project_context", args{"project": active})
		if d.Status != "backlog" || d.EpicID != nil || ctx.UnassignedEpicTicketCount == 0 {
			t.Fatal(d)
		}
	})
}

const pngPath = "docs/validation/ext-018/export-dialog.png"

func put(t *testing.T, ws, name string, data []byte) {
	t.Helper()
	path := filepath.Join(ws, name)
	check(t, os.MkdirAll(filepath.Dir(path), 0755))
	check(t, os.WriteFile(path, data, 0644))
}

func batchArgs(p domain.Project, items ...artifacts.BatchItem) args {
	return writeArgs(p.ID, "files", args{"mode": "copy", "groups": []app.ArtifactBatchGroup{{EntityUID: p.UID().String(), ExpectedRevision: p.Revision, Items: items}}})
}

func (s *stand) collect(t *testing.T, a args) app.CollectArtifactsBatchResult {
	t.Helper()
	return callToolJSON[app.CollectArtifactsBatchResult](t, s.harness, "collect_artifacts_batch", a)
}

func (s *stand) navigation(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	p := s.project(t, active, ws)
	s.project(t, archive, ws)
	callToolJSON[domain.ADR](t, s.harness, "create_adr", writeArgs(archive, "decision", args{"title": "Archive storage", "status": "accepted"}))
	put(t, ws, pngPath, minimalValidPNG)
	files := s.collect(t, batchArgs(p, artifacts.BatchItem{Path: pngPath, Caption: "Export dialog"}))
	if !files.Complete || files.CopiedCount != 1 {
		t.Fatal(files)
	}
	id := files.Groups[0].Items[0].ArtifactID
	const uri = "scrolls://projects/demo-active/views/screens"
	callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", writeArgs(active, "gallery", args{
		"expected_revision": "", "views": []fsrepo.View{{ViewID: "screens", Kind: "gallery", Filter: &fsrepo.ViewFilter{RelSourcePrefix: "docs/validation/"}}},
		"aliases": []app.AliasChange{{Raw: "docs/screens.md", ViewURI: uri}},
	}))
	var tickets []args
	for i := 1; i <= 59; i++ {
		a := args{"title": fmt.Sprintf("Check %d", i), "status": "done"}
		if i > 42 {
			a["epic_ref"] = "demo-a1"
		}
		if i == 58 {
			a["status"] = "in_progress"
		}
		if i == 59 {
			a["title"], a["status"] = "Check export dialog", "review"
			a["source_path"] = "docs/tickets/APP-059.md"
			a["body"] = "[Archive decision](scrolls://projects/demo-archive/adr/ADR-001) · [Screens](/docs/screens.md)"
			a["worklog"] = []args{{"actor": "qa", "timestamp": created, "run_id": "capture", "body": "Снимок \x60" + pngPath + "\x60\n\n[artifact:" + id + "]"}}
		}
		tickets = append(tickets, a)
	}
	a := writeArgs(active, "navigation", args{"tickets": tickets, "epics": []args{{"ref": "demo-a1", "title": "Demo A1", "status": "active", "body": goal}}})
	callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
	return id
}

func TestAcceptanceL01(t *testing.T) {
	s := startStand(t, t.TempDir())
	id := s.navigation(t)
	_, raw, err := s.repo.ReadTicket(active, "APP-059")
	check(t, err)
	card := s.entity(t, active+":ticket:APP-059")
	var matched []string
	for _, link := range card.LinkOccurrences {
		if link.Section != "worklog" {
			continue
		}
		if link.Broken || link.TargetUID != active+":artifact:"+id || link.TargetType != "artifact" {
			t.Fatalf("unexpected target: %+v", link)
		}
		matched = append(matched, link.Raw)
	}
	if !slices.Equal(matched, []string{"\x60" + pngPath + "\x60", "[artifact:" + id + "]"}) || s.count(t, "SELECT count(*) FROM entities WHERE type='doc'") != 0 {
		t.Fatal(matched)
	}
	for _, name := range []string{pngPath, strings.ReplaceAll(pngPath, "/", `\`)} {
		if got := s.resolve(t, active, "", name)[0]; got.TargetUID != active+":artifact:"+id || got.Broken {
			t.Fatal(got)
		}
	}
	data, _ := fetchArtifactContent(t, s.server.URL, id)
	if !bytes.Equal(data, minimalValidPNG) {
		t.Fatal("PNG content changed")
	}
	callToolJSON[app.ReindexLinksResult](t, s.harness, "reindex_links", writeArgs(active, "refresh", nil))
	_, after, err := s.repo.ReadTicket(active, "APP-059")
	check(t, err)
	if !bytes.Equal(raw, after) {
		t.Fatal("Worklog changed")
	}
}

func TestAcceptanceU01(t *testing.T) {
	channel := os.Getenv("SCROLLS_BROWSER")
	if channel == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable to run U01")
	}
	s := startStand(t, t.TempDir())
	id := s.navigation(t)
	s.checkA1(t)
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", "acceptance.mjs"), s.server.URL, id)
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	check(t, err)
}

func TestAcceptanceLinks(t *testing.T) {
	t.Run("L02", func(t *testing.T) {
		s := startStand(t, t.TempDir())
		ws := t.TempDir()
		for _, project := range []string{archive, active} {
			s.project(t, project, ws)
			body := "EXT-027"
			if project == active {
				body += " [ADR-001](scrolls://projects/demo-archive/adr/ADR-001)"
			}
			a := writeArgs(project, "scope", args{
				"tickets": []args{history("EXT-027", project)}, "adrs": []args{{"title": "Decision " + project}},
				"docs": []args{{"doc_id": "docs/source", "external_source": project, "external_id": "intro", "title": "Read", "body": body}},
			})
			saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
			card := s.entity(t, saved.Docs[0].UID().String())
			want := []string{saved.Tickets[0].UID().String()}
			if project == active {
				want = append(want, archive+":adr:ADR-001")
			}
			if len(card.OutgoingLinks) != len(want) || len(card.LinkOccurrences) != len(want) {
				t.Fatal(card.OutgoingLinks, card.LinkOccurrences)
			}
			for i, uid := range want {
				if link := card.LinkOccurrences[i]; link.Broken || link.TargetUID != uid {
					t.Fatal(link)
				}
			}
		}
	})
	t.Run("L03", func(t *testing.T) {
		s := startStand(t, t.TempDir())
		ws := t.TempDir()
		p := s.project(t, active, ws)
		var items []artifacts.BatchItem
		for _, name := range []string{"direct.csv", "direct.py", "direct.sh", "latency.csv", "after.json.gz"} {
			put(t, ws, "data/"+name, []byte(name))
			items = append(items, artifacts.BatchItem{Path: "data/" + name})
		}
		out := s.collect(t, batchArgs(p, items...))
		if !out.Complete || out.CopiedCount != 5 {
			t.Fatal(out)
		}
		saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "latency", args{"docs": []args{{"doc_id": "docs/latency", "source_path": "data/latency.md", "title": "Latency"}}}))
		paths := []string{"data/latency.md"}
		uids := []string{saved.Docs[0].UID().String()}
		for _, file := range out.Groups[0].Items {
			paths = append(paths, file.Path)
			uids = append(uids, active+":artifact:"+file.ArtifactID)
		}
		paths = append(paths, "data/direct", "data/latency")
		for _, sep := range []string{"/", `\`} {
			var raw []string
			for _, p := range paths {
				raw = append(raw, strings.ReplaceAll(p, "/", sep))
			}
			got := s.resolve(t, active, "", raw...)
			for i, uid := range uids {
				if got[i].Broken || got[i].TargetUID != uid {
					t.Fatal(got[i])
				}
			}
			for i, n := range []int{3, 2} {
				if l := got[len(uids)+i]; l.Reason != "ambiguous_target" || len(l.Candidates) != n {
					t.Fatal(l)
				}
			}
		}
	})
	t.Run("L04", func(t *testing.T) {
		s := startStand(t, t.TempDir())
		s.project(t, active, t.TempDir())
		batch := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "paths", args{"docs": []args{
			{"doc_id": "docs/source", "source_path": `docs\start\readme.md`, "title": "Start"},
			{"doc_id": "docs/target", "source_path": "docs/Замеры.md", "title": "Target", "body": "## Проверка\n\n## Проверка"},
		}}))
		for _, sep := range []string{"/", `\`} {
			path := ".." + sep + "Замеры.md#"
			got := s.resolve(t, active, batch.Docs[0].UID().String(), path+url.PathEscape("проверка-1"), path+"unknown", strings.Repeat(".."+sep, 3)+"outside.md")
			if got[0].Broken || got[0].TargetUID != batch.Docs[1].UID().String() || got[0].Fragment != "проверка-1" || got[1].Reason != "missing_fragment" || got[2].Reason != "invalid_path" {
				t.Fatal(got)
			}
		}
	})
	t.Run("L05", func(t *testing.T) {
		s := startStand(t, t.TempDir())
		ws := t.TempDir()
		p := s.project(t, active, ws)
		const name = "evidence/data.txt"
		a := batchArgs(p, artifacts.BatchItem{Path: name})
		put(t, ws, name, []byte("first"))
		first := s.collect(t, a).Groups[0].Items[0].ArtifactID
		put(t, ws, name, []byte("second"))
		s.unchanged(t, func() {
			if out := s.collect(t, a); out.Complete || out.Groups[0].Items[0].Result != "version_policy_required" {
				t.Fatal(out)
			}
		})
		a["version_policy"] = "keep_both"
		second := s.collect(t, a).Groups[0].Items[0].ArtifactID
		if first == second || s.resolve(t, active, "", name)[0].Reason != "ambiguous_target" {
			t.Fatal(first, second)
		}
		for id, want := range map[string]string{first: "first", second: "second"} {
			data, _ := fetchArtifactContent(t, s.server.URL, id)
			if string(data) != want {
				t.Fatalf("%s: %q", id, data)
			}
		}
		reg := writeArgs(active, "alias", args{"expected_revision": "", "aliases": []app.AliasChange{{Raw: name, TargetUID: active + ":artifact:" + first}}})
		saved := callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", reg)
		reg["expected_revision"] = saved.Revision
		s.unchanged(t, func() {
			replay := callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", reg)
			if replay.Changed || replay.Revision != saved.Revision {
				t.Fatal(replay)
			}
		})
		reg["aliases"] = []app.AliasChange{{Raw: `evidence\data.txt`, TargetUID: active + ":artifact:" + second}}
		s.reject(t, s.harness, "register_aliases", reg, domain.ErrCodeConflict)
		if got := s.resolve(t, active, "", name)[0]; got.TargetUID != active+":artifact:"+first {
			t.Fatal(got)
		}
	})
	t.Run("L06", func(t *testing.T) {
		s := startStand(t, t.TempDir())
		s.project(t, active, t.TempDir())
		var calls atomic.Int32
		external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
		defer external.Close()
		body := external.URL + "/docs/ADR-999\n\n~~~sh\ncat docs/ignored.md\n~~~\n\n\x60docs/future/\x60\n\n[report](docs/missing.md)"
		ticket := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(active, "hints", args{"title": "Hints", "body": body}))
		report := callToolJSON[app.ProjectValidationReport](t, s.agent, "validate_project", args{"project": active})
		if report.Errors != 1 || report.Warnings != 1 || len(report.Issues) != 2 {
			t.Fatal(report)
		}
		for _, issue := range report.Issues {
			if issue.SourceUID != ticket.UID().String() || map[string]string{"\x60docs/future/\x60": "unresolved_hint", "[report](docs/missing.md)": "missing_target"}[issue.RawText] != issue.Code {
				t.Fatal(issue)
			}
		}
		if got := s.resolve(t, active, "", external.URL+"/docs/ADR-999")[0]; got.TargetUID != "" || got.ResolvedBy != "external" || calls.Load() != 0 {
			t.Fatal(got, calls.Load())
		}
	})
}

func getJSON[T any](t *testing.T, s *stand, path string) T {
	t.Helper()
	res, err := http.Get(s.server.URL + "/api/v1/" + path)
	check(t, err)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s", path, res.Status)
	}
	var got T
	check(t, json.NewDecoder(res.Body).Decode(&got))
	return got
}

func TestAcceptanceV01(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	from := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(active, "mention", args{"title": "Reference", "body": "See ADR-001."})).UID().String()
	const to = active + ":adr:ADR-001"
	for _, fixed := range []bool{false, true} {
		if fixed {
			callToolJSON[domain.ADR](t, s.harness, "create_adr", writeArgs(active, "repair", args{"title": "Resolved"}))
		}
		a := args{"project": active}
		report := callToolJSON[app.ProjectValidationReport](t, s.harness, "validate_project", a)
		page := callToolJSON[app.DiagnosticPage](t, s.agent, "list_broken_links", a)
		rest := getJSON[app.DiagnosticPage](t, s, "projects/"+active+"/broken-links")
		if report.Valid != fixed || !reflect.DeepEqual(page, rest) || !reflect.DeepEqual(page, report.DiagnosticPage) {
			t.Fatalf("inconsistent validation: %+v, %+v, %+v", report, page, rest)
		}
		for _, card := range []sqlite.EntityDetail{s.entity(t, from), getJSON[sqlite.EntityDetail](t, s, "entities/"+from)} {
			if len(card.LinkOccurrences) != 1 || card.LinkOccurrences[0].Broken == fixed || card.LinkOccurrences[0].LinkType != "mentions" {
				t.Fatal(card.LinkOccurrences)
			}
			if fixed && (len(card.OutgoingLinks) != 1 || card.OutgoingLinks[0].TargetUID != to || card.OutgoingLinks[0].Broken) {
				t.Fatal(card.OutgoingLinks)
			}
		}
		if !fixed {
			if page.Total != 1 || page.Errors != 1 || page.Issues[0].SourceUID != from || page.Issues[0].Line != 1 || page.Issues[0].Column != 5 || page.Issues[0].Code != "missing_target" {
				t.Fatal(page)
			}
		} else if back := s.entity(t, to).IncomingLinks; page.Total != 0 || len(back) != 1 || back[0].SourceUID != from || back[0].Broken {
			t.Fatal(back, page)
		}
	}
}

func TestAcceptanceV02(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	remaining := map[string]string{}
	var tickets []args
	for i := range 612 {
		var body strings.Builder
		if i < 547 {
			for j := i; j < 1419; j += 547 {
				raw := fmt.Sprintf("[report %d](missing/%03d.md)", j, j%482)
				remaining[raw] = fmt.Sprintf("%s:ticket:APP-%03d", active, i+1)
				fmt.Fprintln(&body, raw)
			}
		}
		tickets = append(tickets, args{"title": fmt.Sprintf("Review %d", i), "body": body.String()})
	}
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "diagnostics", args{"tickets": tickets}))
	if saved.CreatedCount != 612 {
		t.Fatal(saved.CreatedCount)
	}
	a := args{"project": active, "limit": 113}
	report := callToolJSON[app.ProjectValidationReport](t, s.harness, "validate_project", a)
	if report.Valid || report.Errors != 1419 || report.UniqueTargets != 482 || report.Sources != 547 || report.Occurrences != 1419 {
		t.Fatalf("validation: %d errors, %d targets, %d sources", report.Errors, report.UniqueTargets, report.Sources)
	}
	for {
		page := callToolJSON[app.DiagnosticPage](t, s.agent, "list_broken_links", a)
		if page.Total != 1419 || page.Occurrences != 1419 || page.Errors != 1419 || page.Warnings != 0 || page.Sources != 547 || page.UniqueTargets != 482 || len(page.Issues) != min(113, len(remaining)) {
			t.Fatalf("pagination: %d issues, %d errors, %d targets, %d sources", len(page.Issues), page.Errors, page.UniqueTargets, page.Sources)
		}
		for _, issue := range page.Issues {
			if issue.SourceUID == "" || remaining[issue.RawText] != issue.SourceUID || issue.Code != "missing_target" {
				t.Fatalf("unexpected or duplicate: %+v", issue)
			}
			delete(remaining, issue.RawText)
		}
		if !page.Truncated {
			break
		}
		if len(remaining) == 0 || page.NextCursor == "" || page.NextCursor == a["cursor"] {
			t.Fatal("invalid cursor")
		}
		a["cursor"] = page.NextCursor
	}
	if len(remaining) != 0 {
		t.Fatalf("lost %d occurrences", len(remaining))
	}
}

func TestAcceptanceM01(t *testing.T) {
	s := startStand(t, t.TempDir())
	ws := initTempGitWorkspace(t)
	put(t, ws, "report.txt", []byte("second file"))
	source := treeHashes(t, ws)
	s.project(t, active, ws)
	first, second := history("first", active), history("second", active)
	first["status"], second["status"] = "done", "review"
	second["depends_on"] = []string{"first"}
	second["worklog"] = []args{{"timestamp": created, "actor": "qa", "run_id": "original", "body": "Original report"}}
	a := writeArgs(active, "history", args{"tickets": []args{first, second}})
	plan := preview[app.ImportBatchResult](t, s, "import_batch", a)
	if plan.PlanID == "" || plan.CreatedCount != 2 {
		t.Fatal(plan)
	}
	a["plan_id"] = plan.PlanID
	saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
	item := saved.Tickets[1]
	if saved.CreatedCount != 2 || item.ID != "APP-002" || item.Status != "review" || item.CreatedAt.Format(time.RFC3339) != created || item.UpdatedAt.Format(time.RFC3339) != updated ||
		!slices.Equal(item.DependsOn, []string{"APP-001"}) || len(item.Worklog) != 1 || item.Worklog[0].Body != "Original report" {
		t.Fatal(item)
	}
	s.unchanged(t, func() {
		replay := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
		if replay.CreatedCount != 0 || replay.ExistingCount != 2 || !maps.Equal(replay.IDMap, saved.IDMap) {
			t.Fatal(replay)
		}
	})
	files := []artifacts.BatchItem{{Path: "tracked.go"}, {Path: "report.txt"}}
	collect := writeArgs(active, "resume", args{"groups": []app.ArtifactBatchGroup{{EntityUID: item.UID().String(), ExpectedRevision: item.Revision, Items: files}}})
	if dry := preview[app.CollectArtifactsBatchResult](t, s, "collect_artifacts_batch", collect); dry.PlannedCount != 2 || dry.CopiedCount != 0 {
		t.Fatal(dry)
	}

	// Stop at the durable manifest boundary, before the ticket and SQLite write.
	partial, err := s.vault.CollectBatch(t.Context(), artifacts.BatchRequest{
		EntityUID: item.UID(), WorkspaceRoot: ws, Mode: artifacts.ModeCopy,
		Actor: "acceptance", RunID: "resume", Items: files[:1],
	})
	check(t, err)
	if !partial[0].Added() || len(s.entity(t, item.UID().String()).Artifacts) != 0 {
		t.Fatal(partial)
	}
	resumed := s.collect(t, collect)
	if !resumed.Complete || resumed.DeduplicatedCount != 1 || resumed.CopiedCount != 1 || resumed.Groups[0].Items[0].ArtifactID != partial[0].Meta.ArtifactID {
		t.Fatal(resumed)
	}
	s.unchanged(t, func() {
		if again := s.collect(t, collect); !again.Complete || again.DeduplicatedCount != 2 {
			t.Fatal(again)
		}
	})
	disk, _, err := s.repo.ReadTicket(active, item.ID)
	check(t, err)
	ids := []string{partial[0].Meta.ArtifactID, resumed.Groups[0].Items[1].ArtifactID}
	if len(disk.Worklog) != 2 || disk.Worklog[0].Body != "Original report" ||
		!slices.Equal(disk.Worklog[1].ArtifactIDs, ids) || len(s.entity(t, item.UID().String()).Artifacts) != 2 {
		t.Fatal(disk.Worklog)
	}
	compareHashes(t, source, treeHashes(t, ws))
}

func TestAcceptanceM02(t *testing.T) {
	ws := initTempGitWorkspace(t)
	source := treeHashes(t, ws)
	s := startStand(t, t.TempDir())
	p := s.project(t, active, ws)
	item := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(active, "item", args{"title": "Owner"}))
	s.reject(t, s.harness, "update_ticket_fields", writeArgs(active, "stale", args{"ticket_id": item.ID, "title": "Stale", "expected_revision": "old"}), domain.ErrCodeConflict)

	_, err := s.db.SQL().Exec("CREATE TRIGGER fail_batch BEFORE INSERT ON ticket_artifacts BEGIN SELECT RAISE(FAIL,'index interrupted'); END")
	check(t, err)
	a := writeArgs(active, "fault", args{"groups": []app.ArtifactBatchGroup{{EntityUID: item.UID().String(), ExpectedRevision: item.Revision, Items: []artifacts.BatchItem{{Path: "tracked.go"}}}}})
	failed := s.collect(t, a)
	group := failed.Groups[0]
	if failed.Complete || failed.CopiedCount != 1 || group.Error == nil || group.Error.Code != domain.ErrCodeIndexDirty || group.Error.Details["disk_saved"] != true || s.idx.DirtyCount() == 0 {
		t.Fatal(failed)
	}
	_, err = s.db.SQL().Exec("DROP TRIGGER fail_batch")
	check(t, err)
	saved := s.collect(t, a)
	id := group.Items[0].ArtifactID
	if !saved.Complete || saved.DeduplicatedCount != 1 || saved.Groups[0].Revision != group.Revision || saved.Groups[0].Items[0].ArtifactID != id {
		t.Fatal(saved)
	}
	check(t, s.idx.ProcessDirty(t.Context()))
	card := s.entity(t, item.UID().String())
	if len(card.Artifacts) != 1 || card.Artifacts[0].ArtifactID != id || strings.Count(card.BodyMD, "[artifact:"+id+"]") != 1 || s.count(t, "SELECT count(*) FROM audit_events WHERE run_id='fault'") != 1 {
		t.Fatal("artifact recovery lost or duplicated a write")
	}

	move := writeArgs(active, "move", args{"owner_uid": card.UID, "expected_revision": card.Revision, "new_owner_uid": projectOwner, "expected_owner_revision": p.Revision, "artifact_ids": []string{id}})
	plan := preview[app.OperationResult](t, s, "rebind_artifacts", move)
	// Reproduce a crash after installing the first of the two manifests.
	changes, err := s.vault.PrepareRebind(active, plan.Bindings, s.repo.ReadFile)
	check(t, err)
	if len(changes) != 2 || changes[0].Owner != projectOwner {
		t.Fatal(changes)
	}
	op := fsrepo.Retirement{ID: plan.OperationID, Action: domain.ActionRebindArtifacts, Project: active, PlanChecksum: plan.PlanChecksum, State: fsrepo.Applying, Bindings: plan.Bindings, Manifests: changes}
	raw, err := json.Marshal(op)
	check(t, err)
	check(t, s.repo.WriteFileAtomic(op.Path(), raw))
	path, err := artifacts.EntityManifestRelPath(p.UID())
	check(t, err)
	check(t, s.repo.WriteFileAtomic(path, changes[0].After))
	s = s.rebuild(t)
	recovered, err := s.repo.ReadRetirement(active, op.ID)
	check(t, err)
	if recovered.State != fsrepo.Aborted || len(s.entity(t, projectOwner).Artifacts) != 0 || s.entity(t, active+":artifact:"+id).OwnerUID != card.UID {
		t.Fatalf("recovery state: %s", recovered.State)
	}
	applied := callToolJSON[app.OperationResult](t, s.harness, "rebind_artifacts", move)
	if applied.State != "applied" || s.entity(t, active+":artifact:"+id).OwnerUID != projectOwner || s.count(t, "SELECT count(*) FROM ticket_artifacts") != 1 {
		t.Fatal(applied)
	}
	compareHashes(t, source, treeHashes(t, ws))
}

func TestAcceptanceM03(t *testing.T) {
	s := startStand(t, t.TempDir())
	p := s.project(t, archive, t.TempDir())
	p = callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(archive, "close", args{"status": "archived", "expected_revision": p.Revision}))
	a := writeArgs(archive, "maintenance", args{"maintenance": true, "maintenance_reason": "history", "expected_project_revision": p.Revision, "tickets": []args{history("legacy", archive)}})
	a["plan_id"] = preview[app.ImportBatchResult](t, s, "import_batch", a).PlanID
	draft := writeArgs(archive, "agent-write", args{"title": "Concurrent draft"})
	events, stop := s.bus.Subscribe()
	defer stop()
	var result *sdkmcp.CallToolResult
	var agentErr error
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		result, agentErr = s.agent.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "create_ticket", Arguments: draft})
	}()
	applied := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", a)
	<-finished
	check(t, agentErr)
	var de domain.DomainError
	check(t, json.Unmarshal([]byte(extractTextContent(t, result)), &de))
	if !result.IsError || de.Code != domain.ErrCodePreconditionFailed || de.Details["reason"] != "project_archived" {
		t.Fatal(de)
	}
	for len(events) > 0 {
		if event := <-events; event.RunID != "maintenance" {
			t.Fatal(event)
		}
	}
	current := s.entity(t, p.UID().String())
	if applied.CreatedCount != 1 || current.Status != "archived" || current.Revision != p.Revision || s.repo.CurrentTicketSeq(archive) != 1 ||
		s.count(t, "SELECT count(*) FROM entities WHERE type='ticket'") != 1 || s.count(t, "SELECT count(*) FROM audit_events WHERE run_id='agent-write'") != 0 ||
		s.count(t, "SELECT count(*) FROM audit_events WHERE action='import_batch' AND run_id='maintenance' AND json_extract(details_json,'$.maintenance_reason')='history'") != 1 {
		t.Fatal("maintenance changed archive access or lost the audit event")
	}
	s.reject(t, s.agent, "create_ticket", draft, domain.ErrCodePreconditionFailed)
}

func TestAcceptanceM04(t *testing.T) {
	s := startStand(t, t.TempDir())
	ws := initTempGitWorkspace(t)
	source := treeHashes(t, ws)
	p := s.project(t, active, ws)
	tracked := artifacts.BatchItem{Path: "tracked.go"}
	a := batchArgs(p, tracked)
	if result := s.collect(t, a); !result.Complete || result.CopiedCount != 1 {
		t.Fatal(result)
	}
	s.unchanged(t, func() {
		a["mode"] = "move"
		move := s.collect(t, a)
		if move.Complete || move.Groups[0].Items[0].Result != "tracked_git_file_cannot_be_moved" {
			t.Fatal(move)
		}
		invalid := s.collect(t, batchArgs(p, artifacts.BatchItem{Path: "missing.txt"}, artifacts.BatchItem{Path: tracked.Path, SHA256: strings.Repeat("a", 64)}))
		items := invalid.Groups[0].Items
		if invalid.Complete || items[0].Result != "missing_file" || items[1].Result != "hash_mismatch" {
			t.Fatal(invalid)
		}
	})
	compareHashes(t, source, treeHashes(t, ws))
}

func TestAcceptanceM06(t *testing.T) {
	for _, change := range []string{"edit", "incoming"} {
		t.Run(change, func(t *testing.T) {
			s := startStand(t, t.TempDir())
			s.project(t, active, t.TempDir())
			saved := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "legacy", args{
				"docs":    []args{{"doc_id": "docs/old", "title": "Pointer", "external_id": "navigation/old", "external_source": "legacy", "tags": []string{"reference"}}},
				"tickets": []args{{"title": "Target"}},
			}))
			doc := saved.Docs[0]
			plan := s.plan(t, []app.RetireDoc{{DocUID: doc.UID().String(), TargetUID: saved.Tickets[0].UID().String()}})
			if change == "edit" {
				callToolJSON[domain.Doc](t, s.harness, "append_doc", writeArgs(active, "edit", args{"doc_id": doc.ID, "expected_revision": doc.Revision, "content": "New user notes"}))
			} else {
				callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs(active, "incoming", args{"doc_id": "docs/new", "title": "Incoming", "body": "[new](scrolls://projects/demo-active/docs/old)"}))
			}
			s.reject(t, s.harness, "retire_docs", plan, domain.ErrCodeConflict)
			card := s.entity(t, doc.UID().String())
			if card.UID != doc.UID().String() || change == "edit" && !strings.Contains(card.BodyMD, "New user notes") || change == "incoming" && len(card.IncomingLinks) != 1 {
				t.Fatal(card)
			}
		})
	}
}
