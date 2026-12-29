package e2e

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

const (
	created      = "2025-01-01T10:00:00Z"
	updated      = "2025-01-02T10:00:00Z"
	projectOwner = active + ":project:" + active
)

var catalogs = []struct {
	doc, view string
	files     int
}{
	{"docs/decisions/testdata", "vectors", 17},
	{"docs/design/demo/index", "design", 292},
	{"docs/screenshots/testing", "screens", 5},
	{"docs/decisions", "decisions", 0},
	{"docs/tickets/client/evidence", "evidence", 0},
}

func navigationID(i int) string {
	if i < 401 {
		return fmt.Sprintf("docs/legacy/p%03d", i)
	}
	return catalogs[i-401].doc
}

func history(id, project string) args {
	return args{"external_source": project, "external_id": id, "title": id, "created_at": created, "updated_at": updated}
}

func importData(project string, legacy bool) args {
	var tickets, docs, adrs, epics []args
	total := 40
	if project == active {
		total = 572
		a := history("demo-a1", project)
		a["title"], a["status"], a["body"] = "Demo A1", "active", goal
		epics = append(epics, a)
		for i := range 26 {
			d := history(fmt.Sprintf("decision%d", i), project)
			d["source_path"], d["status"] = fmt.Sprintf("docs/decisions/d%d.md", i), "accepted"
			adrs = append(adrs, d)
		}
		for i := range 141 {
			id := fmt.Sprintf("docs/guide/g%d", i)
			d := history(id, project)
			d["doc_id"], d["source_path"], d["body"] = id, id+".md", "## Guide\nOriginal content."
			docs = append(docs, d)
		}
		if legacy {
			for i := range 406 {
				id := navigationID(i)
				d := history("navigation/"+id, project)
				d["doc_id"], d["title"] = id, "RetiredNavigation"
				if i < 401 {
					d["tags"] = []string{"reference"}
				}
				docs = append(docs, d)
			}
		}
	}
	for i := 1; i <= total; i++ {
		ref := fmt.Sprintf("task%d", i)
		task := history(ref, project)
		task["ref"], task["source_path"], task["status"] = ref, "docs/tickets/"+ref+".md", "done"
		if project == active && i == 91 || project == archive && i == 38 {
			task["external_id"] = "EXT-027"
		}
		if project == active && i <= 17 {
			task["epic_ref"] = "demo-a1"
			if i == 16 {
				task["status"] = "review"
			}
			if i == 17 {
				task["status"] = "in_progress"
			}
		}
		// Both projects have a chain (571 + 39 edges). Another 528 tickets have a second predecessor.
		if i > 1 {
			deps := []string{fmt.Sprintf("task%d", i-1)}
			if project == active && i >= 3 && i <= 530 {
				deps = append(deps, fmt.Sprintf("task%d", i-2))
			}
			task["depends_on"] = deps
		}
		note := "Imported " + ref
		if project == active && i == 59 {
			note += "\n\n[old report](scrolls://projects/demo-active/docs/legacy/p000)"
		}
		task["worklog"] = []args{{"timestamp": created, "actor": "importer", "run_id": "original", "body": note}}
		tickets = append(tickets, task)
	}
	a := writeArgs(project, "import-"+project, args{"tickets": tickets})
	if project == active {
		a["epics"], a["adrs"], a["docs"] = epics, adrs, docs
	}
	return a
}

func fixtureFiles(t *testing.T, ws, folder string, n int) []artifacts.BatchItem {
	t.Helper()
	check(t, os.MkdirAll(filepath.Join(ws, folder), 0755))
	var items []artifacts.BatchItem
	for i := range n {
		name := fmt.Sprintf("%s/%03d.txt", folder, i)
		check(t, os.WriteFile(filepath.Join(ws, name), []byte("Evidence "+name), 0644))
		items = append(items, artifacts.BatchItem{Path: name, Caption: name})
	}
	return items
}

type migrationFixture struct {
	ws     string
	files  map[string][]artifacts.BatchItem
	source map[string][32]byte
}

func syntheticMigration(t *testing.T) migrationFixture {
	t.Helper()
	ws := initTempGitWorkspace(t)
	files := map[string][]artifacts.BatchItem{}
	for folder, n := range map[string]int{"reports": 609, "archive": 69, "guides": 21, "vectors": 17, "design": 292, "screens": 5} {
		files[folder] = fixtureFiles(t, ws, folder, n)
	}
	runGit(t, ws, "add", "--all")
	return migrationFixture{ws, files, treeHashes(t, ws)}
}

func (f migrationFixture) seed(t *testing.T, s *stand, legacy bool) []app.RetireDoc {
	t.Helper()
	var redirects []app.RetireDoc
	for _, project := range []string{archive, active} {
		p := s.project(t, project, f.ws)
		batch := importData(project, legacy)
		plan := preview[app.ImportBatchResult](t, s, "import_batch", batch)
		if plan.PlanID == "" || len(plan.Conflicts) != 0 {
			t.Fatalf("import plan %s: %+v", project, plan.Conflicts)
		}
		batch["plan_id"] = plan.PlanID
		imported := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", batch)
		if len(imported.Conflicts) != 0 || imported.CreatedCount != len(imported.Mappings) {
			t.Fatalf("import %s: %+v", project, imported.Conflicts)
		}
		replay := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", batch)
		if replay.CreatedCount != 0 || replay.ExistingCount != imported.CreatedCount || !maps.Equal(replay.IDMap, imported.IDMap) || len(replay.Conflicts) != 0 {
			t.Fatalf("import replay %s: created %d, existing %d, conflicts %v", project, replay.CreatedCount, replay.ExistingCount, replay.Conflicts)
		}
		t.Logf("%s: imported %d, replay created %d, reused %d", project, imported.CreatedCount, replay.CreatedCount, replay.ExistingCount)
		owner := imported.Tickets[0]
		folder := "reports"
		if project == archive {
			folder = "archive"
		}
		groups := []app.ArtifactBatchGroup{{EntityUID: owner.UID().String(), ExpectedRevision: owner.Revision, Items: f.files[folder]}}
		if project == active {
			doc := imported.Docs[0]
			groups = append(groups, app.ArtifactBatchGroup{EntityUID: doc.UID().String(), ExpectedRevision: doc.Revision, Items: f.files["guides"]})
			var common []artifacts.BatchItem
			for i, c := range catalogs[:3] {
				if legacy {
					doc := imported.Docs[141+401+i]
					groups = append(groups, app.ArtifactBatchGroup{EntityUID: doc.UID().String(), ExpectedRevision: doc.Revision, Items: f.files[c.view]})
				} else {
					common = append(common, f.files[c.view]...)
				}
			}
			if !legacy {
				groups = append(groups, app.ArtifactBatchGroup{EntityUID: projectOwner, ExpectedRevision: p.Revision, Items: common})
			}
		}
		out := callToolJSON[app.CollectArtifactsBatchResult](t, s.harness, "collect_artifacts_batch", writeArgs(project, "collect", args{"mode": "copy", "groups": groups}))
		if !out.Complete || out.SkippedCount != 0 || out.CopiedCount != map[string]int{active: 944, archive: 69}[project] {
			for _, g := range out.Groups {
				if g.Error != nil {
					t.Fatal(g.Error)
				}
				for _, item := range g.Items {
					if item.Error != nil {
						t.Fatal(item)
					}
				}
			}
			t.Fatalf("%s: copied %d, skipped %d", project, out.CopiedCount, out.SkippedCount)
		}
		if project == archive {
			callToolJSON[domain.Project](t, s.harness, "set_project_status", writeArgs(project, "archive", args{"expected_revision": p.Revision, "status": "archived"}))
			continue
		}
		var views []fsrepo.View
		for _, c := range catalogs {
			view := fsrepo.View{ViewID: c.view, Kind: "gallery", Filter: &fsrepo.ViewFilter{OwnerUID: projectOwner, RelSourcePrefix: c.view + "/"}}
			switch c.view {
			case "decisions":
				view.Kind, view.Filter = "registry", &fsrepo.ViewFilter{Type: "adr"}
			case "evidence":
				view.Kind, view.Filter = "materials", &fsrepo.ViewFilter{OwnerUID: owner.UID().String()}
			}
			views = append(views, view)
		}
		var aliases []app.AliasChange
		for i := range 406 {
			id := navigationID(i)
			r := app.RetireDoc{DocUID: active + ":doc:" + id}
			switch {
			case i < 364:
				r.TargetUID = active + ":artifact:" + out.Groups[0].Items[i].ArtifactID
			case i < 393:
				r.TargetUID = imported.ADRs[(i-364)%26].UID().String()
			case i < 401:
				r.TargetUID = imported.Docs[i-393].UID().String()
			default:
				r.ViewURI = views[i-401].URI(active)
				if catalogs[i-401].files > 0 {
					r.NewOwnerUID = projectOwner
				}
			}
			redirects = append(redirects, r)
			if !legacy {
				for _, addr := range oldAddresses(id) {
					aliases = append(aliases, app.AliasChange{Raw: addr, TargetUID: r.TargetUID, ViewURI: r.ViewURI})
				}
			}
		}
		reg := writeArgs(active, "views", args{"expected_revision": imported.AliasesRevision, "views": views})
		if !legacy {
			reg["aliases"] = aliases
		}
		callToolJSON[app.RegisterAliasesResult](t, s.harness, "register_aliases", reg)
	}
	return redirects
}

func oldAddresses(id string) []string {
	return []string{"scrolls://projects/" + active + "/" + id, id, id + ".md"}
}

func (s *stand) plan(t *testing.T, docs []app.RetireDoc) args {
	t.Helper()
	a := writeArgs(active, "retire", args{"docs": docs})
	plan := preview[app.RetireDocsResult](t, s, "retire_docs", a)
	if plan.Partial || plan.State != "planned" || plan.PlanChecksum == "" || len(plan.Docs) != len(docs) {
		for _, d := range plan.Docs {
			if len(d.Blockers) > 0 {
				t.Fatalf("%s blocked: %v", d.DocUID, d.Blockers)
			}
		}
		t.Fatalf("unexpected plan: %s, %d documents", plan.State, len(plan.Docs))
	}
	var confirmed []app.RetireDoc
	for _, d := range plan.Docs {
		confirmed = append(confirmed, d.RetireDoc)
	}
	a["docs"], a["expected_plan_checksum"], a["expected_aliases_revision"] = confirmed, plan.PlanChecksum, plan.AliasesRevision
	return a
}

func (s *stand) resolve(t *testing.T, project, source string, addresses ...string) []sqlite.LinkOccurrence {
	t.Helper()
	links := make([]sqlite.LinkAddress, len(addresses))
	for i, addr := range addresses {
		links[i].Raw = addr
	}
	got := callToolJSON[app.ResolveLinksResult](t, s.agent, "resolve_links", args{"project": project, "source_uid": source, "links": links})
	if len(got.Results) != len(links) {
		t.Fatalf("resolved %d of %d", len(got.Results), len(links))
	}
	return got.Results
}

func (s *stand) checkAddresses(t *testing.T, redirects []app.RetireDoc, legacy bool) {
	t.Helper()
	var addresses []string
	for _, r := range redirects {
		addresses = append(addresses, oldAddresses(strings.TrimPrefix(r.DocUID, active+":doc:"))...)
	}
	for i, link := range s.resolve(t, active, "", addresses...) {
		r := redirects[i/3]
		uid, view := r.TargetUID, r.ViewURI
		if legacy {
			uid, view = r.DocUID, ""
		}
		if link.Broken || link.TargetUID != uid || view != "" && link.CanonicalURI != view {
			t.Fatalf("%s: want %s %s, got %+v", addresses[i], uid, view, link)
		}
	}
	if legacy {
		return
	}
	for i, c := range catalogs {
		view := s.entity(t, redirects[401+i].ViewURI).View
		n := c.files
		if i == 3 {
			n = 26
		}
		if i == 4 {
			n = 609
		}
		if view == nil || view.ViewID != c.view || len(view.UIDs) != n {
			t.Fatalf("%s: expected %d members", c.view, n)
		}
	}
}

// Compare both the canonical bytes and the logical index. Row IDs, file mtimes
// and the append-only audit trail can legitimately differ after a rollback.
func (s *stand) snapshot(t *testing.T, stage string, legacy bool) map[string][32]byte {
	t.Helper()
	docs := 141
	if legacy {
		docs = 547
	}
	stats, err := s.db.GetHealthStats(t.Context())
	check(t, err)
	types := stats.EntitiesByType
	deps := s.count(t, "SELECT count(*) FROM entity_links WHERE link_type='depends_on'")
	t.Logf("| %s | %d | %d | %d | %d | %d | %d | %d | %d |", stage, stats.TotalEntities,
		types["project"], types["epic"], types["doc"], types["adr"], types["ticket"], deps, stats.TotalArtifacts)
	expected := map[domain.EntityType]int{"project": 2, "epic": 1, "doc": docs, "adr": 26, "ticket": 612}
	if !maps.Equal(types, expected) || deps != 1138 || stats.TotalArtifacts != 1013 {
		t.Fatalf("%s: unexpected migration totals", stage)
	}
	report := callToolJSON[app.ProjectValidationReport](t, s.harness, "validate_project", args{"rescan": false})
	if !report.Valid || report.DirtyQueueCount != 0 || len(report.SkippedChecks) != 0 ||
		report.TotalEntities != stats.TotalEntities || report.TotalArtifacts != stats.TotalArtifacts {
		t.Fatalf("%s: validation failed: %+v", stage, report)
	}
	t.Logf("%s: errors %d, warnings %d, skipped checks %v", stage, report.Errors, report.Warnings, report.SkippedChecks)
	for query, want := range map[string]int{
		"SELECT count(*) FROM ticket_artifacts a LEFT JOIN entities e ON a.ticket_uid=e.uid WHERE e.uid IS NULL": 0,
		"SELECT count(*) FROM artifact_issues": 0,
		"SELECT count(*) FROM entities WHERE file_path LIKE '%/_retired/%' OR file_path LIKE '%/aliases.yaml'": 0,
		"SELECT count(*) FROM entities_fts WHERE type='doc'":                                                   docs,
		"SELECT count(*) FROM entities_fts WHERE entities_fts MATCH 'RetiredNavigation'":                       docs - 141,
		"SELECT count(*) FROM entities_fts f LEFT JOIN entities e ON e.uid=f.uid WHERE e.uid IS NULL":          0,
	} {
		if got := s.count(t, query); got != want {
			t.Fatalf("%s: got %d, want %d", query, got, want)
		}
	}
	for id, n := range map[string]int{active: 572, archive: 40} {
		if s.count(t, "SELECT count(*) FROM entities WHERE project_id=? AND type='ticket'", id) != n ||
			s.count(t, "SELECT count(*) FROM ticket_artifacts WHERE project_id=?", id) != map[string]int{active: 944, archive: 69}[id] ||
			s.entity(t, id+":project:"+id).Status != map[string]string{active: "active", archive: "archived"}[id] {
			t.Fatalf("incorrect project totals or status: %s", id)
		}
	}
	s.checkA1(t)
	images := map[string][32]byte{}
	for _, q := range []string{
		"SELECT uid,status,revision,external_source,external_id,frontmatter_json,body_md,created_at,updated_at FROM entities ORDER BY uid",
		"SELECT * FROM entity_links ORDER BY source_uid,target_uid,link_type",
		"SELECT * FROM project_aliases ORDER BY project_id,scope_source,normalized_path",
		"SELECT * FROM project_views ORDER BY uri",
		"SELECT * FROM ticket_artifacts ORDER BY project_id,artifact_id",
	} {
		rows, err := s.db.SQL().Query(q)
		check(t, err)
		cols, err := rows.Columns()
		check(t, err)
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		h := sha256.New()
		for rows.Next() {
			check(t, rows.Scan(dest...))
			fmt.Fprintf(h, "%#v\n", vals)
		}
		check(t, rows.Err())
		images[q] = [32]byte(h.Sum(nil))
	}
	return images
}

func compareHashes(t *testing.T, want, got map[string][32]byte) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("changed or missing: %s", k)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
}

type storedFile struct {
	id, owner, hash, caption string
	size                     int64
}

func (s *stand) storedFiles(t *testing.T, ws string) map[string]storedFile {
	t.Helper()
	rows, err := s.db.SQL().Query("SELECT rel_source,artifact_id,ticket_uid,sha256,caption,size_bytes,blob_path FROM ticket_artifacts")
	check(t, err)
	defer rows.Close()
	out := map[string]storedFile{}
	for rows.Next() {
		var name, path string
		var f storedFile
		check(t, rows.Scan(&name, &f.id, &f.owner, &f.hash, &f.caption, &f.size, &path))
		for _, filename := range []string{filepath.Join(ws, name), filepath.Join(s.repo.DataDir(), path)} {
			data, err := os.ReadFile(filename)
			check(t, err)
			if fmt.Sprintf("%x", sha256.Sum256(data)) != f.hash || int64(len(data)) != f.size || f.caption != name {
				t.Fatalf("invalid blob: %s", filename)
			}
		}
		if _, dup := out[name]; dup || f.id == "" {
			t.Fatalf("invalid artifact: %s", name)
		}
		out[name] = f
	}
	check(t, rows.Err())
	return out
}

func TestAcceptanceMigration(t *testing.T) {
	fixture := syntheticMigration(t)
	for _, legacy := range []bool{false, true} {
		name := "CleanImport_U02"
		if legacy {
			name = "M05_U02"
		}
		t.Run(name, func(t *testing.T) {
			s := startStand(t, t.TempDir())
			docs := fixture.seed(t, s, legacy)
			files := s.storedFiles(t, fixture.ws)
			tickets := treeHashes(t, filepath.Join(s.repo.ProjectsDir(), active, "tickets"))
			var original map[string][32]byte
			var plan args
			var operation string
			apply := func() {
				result := callToolJSON[app.RetireDocsResult](t, s.harness, "retire_docs", plan)
				if result.Partial || result.State != "applied" || len(result.Bindings) != 314 || len(result.Docs) != 406 || result.OperationID == "" {
					t.Fatalf("retire: %s, bindings %d", result.State, len(result.Bindings))
				}
				operation = result.OperationID
				compareHashes(t, tickets, treeHashes(t, filepath.Join(s.repo.ProjectsDir(), active, "tickets")))
			}
			if legacy {
				original = s.snapshot(t, "Before retirement", true)
				s.checkAddresses(t, docs, true)
				plan = s.plan(t, docs)
				apply()
			}
			before := s.snapshot(t, name, false)
			want := maps.Clone(files)
			for _, c := range catalogs[:3] {
				for _, item := range fixture.files[c.view] {
					file := want[item.Path]
					if legacy && file.owner != active+":doc:"+c.doc {
						t.Fatalf("%s: wrong original owner %s", item.Path, file.owner)
					}
					file.owner = projectOwner
					want[item.Path] = file
				}
			}
			verify := func() {
				s.checkAddresses(t, docs, false)
				if !maps.Equal(want, s.storedFiles(t, fixture.ws)) {
					t.Fatal("artifact ownership or content changed")
				}
			}
			verify()
			disk := treeHashes(t, s.repo.DataDir())
			if legacy {
				// Rediscover candidates instead of submitting a consumed plan.
				again := preview[app.RetireDocsResult](t, s, "retire_docs", writeArgs(active, "repeat", args{"prefix": "navigation/"}))
				if len(again.Docs) != 0 {
					t.Fatalf("repeat found %d remaining documents", len(again.Docs))
				}
				var items []artifacts.BatchItem
				for _, c := range catalogs[:3] {
					items = append(items, fixture.files[c.view]...)
				}
				owner := s.entity(t, projectOwner)
				repeated := s.collect(t, batchArgs(domain.Project{ID: active, Revision: owner.Revision}, items...))
				if !repeated.Complete || repeated.DeduplicatedCount != 314 || repeated.CopiedCount != 0 || repeated.SkippedCount != 0 {
					t.Fatalf("repeat: deduplicated %d, copied %d, skipped %d", repeated.DeduplicatedCount, repeated.CopiedCount, repeated.SkippedCount)
				}
				compareHashes(t, disk, treeHashes(t, s.repo.DataDir()))
				compareHashes(t, before, s.snapshot(t, "Repeat", false))
				verify()
			}
			s = s.rebuild(t)
			compareHashes(t, disk, treeHashes(t, s.repo.DataDir()))
			compareHashes(t, before, s.snapshot(t, "Reindex", false))
			verify()
			if legacy {
				undo := writeArgs(active, "restore", args{"operation_id": operation})
				registry := func() string {
					return callToolJSON[app.ListAliasesResult](t, s.harness, "list_aliases", args{"project": active}).Revision
				}
				rollback := preview[app.RollbackRetiredDocsResult](t, s, "rollback_retired_docs", undo)
				if rollback.State != "planned" || rollback.AliasesRevision != registry() ||
					rollback.RestoredAliasesRevision != plan["expected_aliases_revision"] || len(rollback.Bindings) != 314 {
					t.Fatal("rollback preview does not match the registry or original owners")
				}
				restored := callToolJSON[app.RollbackRetiredDocsResult](t, s.harness, "rollback_retired_docs", undo)
				if restored.State != "rolled_back" || registry() != rollback.RestoredAliasesRevision ||
					len(restored.Documents) != 406 || !maps.Equal(files, s.storedFiles(t, fixture.ws)) {
					t.Fatal("rollback did not restore documents and owners")
				}
				compareHashes(t, original, s.snapshot(t, "Rollback", true))
				s.checkAddresses(t, docs, true)
				apply()
				compareHashes(t, before, s.snapshot(t, "Reapply", false))
				verify()
				callToolJSON[domain.Doc](t, s.harness, "create_doc", writeArgs(active, "concurrent", args{"doc_id": "docs/new", "title": "Independent edit", "body": "[new link](scrolls://projects/demo-active/docs/legacy/p000)"}))
				undo["operation_id"] = operation
				s.reject(t, s.harness, "rollback_retired_docs", undo, domain.ErrCodeConflict)
			}
			compareHashes(t, fixture.source, treeHashes(t, fixture.ws))
		})
	}
}
