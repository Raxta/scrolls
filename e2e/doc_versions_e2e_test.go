package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

func readHistory[T any](t *testing.T, s *stand, name string, in args, route string) T {
	t.Helper()
	agent := callToolJSON[args](t, s.agent, name, in)
	harness := callToolJSON[args](t, s.harness, name, in)
	rest := getJSON[args](t, s, route)
	if !reflect.DeepEqual(agent, rest) || !reflect.DeepEqual(agent, harness) {
		t.Fatalf("%s returned different JSON: agent=%v harness=%v REST=%v", name, agent, harness, rest)
	}
	schema, err := jsonschema.For[T](nil)
	check(t, err)
	resolved, err := schema.Resolve(nil)
	check(t, err)
	check(t, resolved.Validate(agent))
	raw, err := json.Marshal(agent)
	check(t, err)
	var result T
	check(t, json.Unmarshal(raw, &result))
	return result
}

func rejectHistory(t *testing.T, s *stand, name string, in args, route string, code domain.ErrorCode, status int) {
	t.Helper()
	mcp := callToolExpectDomainError(t, s.agent, name, in, code)
	resp, err := http.Get(s.server.URL + "/api/v1/" + route)
	check(t, err)
	defer resp.Body.Close()
	var rest domain.DomainError
	check(t, json.NewDecoder(resp.Body).Decode(&rest))
	if resp.StatusCode != status || rest.Code != mcp.Code || !reflect.DeepEqual(rest.Details, mcp.Details) {
		t.Fatalf("%s: MCP=%+v REST=%d %+v", name, mcp, resp.StatusCode, rest)
	}
}

func TestDocVersionsRead(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	create := func(id string) domain.Doc {
		return callToolJSON[domain.Doc](t, s.agent, "create_doc", writeArgs("demo", "initial", args{
			"doc_id": id, "title": "Страница", "body": "# Отчёт\n\nДо",
		}))
	}
	doc := create("docs/tests/report")
	other := create("docs/other")
	uid := doc.UID().String()
	const route = "projects/demo/doc-versions"
	query := "?uid=" + url.QueryEscape(uid)
	single := readHistory[app.DocVersionList](t, s, "list_doc_versions", args{"uid": uid}, route+query)
	if single.Total != 1 || !single.Versions[0].Current || single.Versions[0].Actor != "acceptance" ||
		single.Versions[0].Action != domain.ActionCreateDoc || single.Versions[0].Timestamp.IsZero() || single.Versions[0].OperationID == "" {
		t.Fatal(single)
	}
	first := single.Versions[0].VersionID
	live := callToolJSON[domain.Doc](t, s.agent, "replace_doc_body", writeArgs("demo", "edit", args{
		"doc_id": doc.ID, "body": "# Отчёт\n\nПосле\nИтог", "expected_revision": doc.Revision,
	}))
	s = s.rebuild(t)
	s.unchanged(t, func() {
		head := readHistory[app.DocVersionList](t, s, "list_doc_versions", args{"uid": uid, "limit": 1}, route+query+"&limit=1")
		if head.Total != 2 || len(head.Versions) != 1 || !head.HasMore || head.NextOffset != 1 ||
			!head.Versions[0].Current || head.Versions[0].PreviousVersionID != first || head.Versions[0].Revision != live.Revision {
			t.Fatal(head)
		}
		tail := readHistory[app.DocVersionList](t, s, "list_doc_versions", args{"uid": uid, "offset": 1}, route+query+"&offset=1")
		if tail.Total != 2 || tail.HasMore || tail.Versions[0].Current || tail.Versions[0].VersionID != first {
			t.Fatal(tail)
		}
		got := readHistory[app.DocVersionDetail](t, s, "get_doc_version", args{"uid": uid, "version_id": first}, route+"/"+first+query)
		if got.Current || got.Doc.Body != doc.Body || got.Doc.Title != doc.Title || got.Doc.UID() != doc.UID() ||
			got.Revision != doc.Revision || markdown.ComputeRevision([]byte(got.Markdown)) != doc.Revision {
			t.Fatal(got)
		}
		current := head.Versions[0].VersionID
		diff := func(from, to string) app.DocVersionDiff {
			return readHistory[app.DocVersionDiff](t, s, "diff_doc_versions", args{
				"uid": uid, "from_version_id": from, "to_version_id": to, "limit": 2, "offset": 2,
			}, route+"/diff"+query+"&from_version_id="+from+"&to_version_id="+to+"&limit=2&offset=2")
		}
		d := diff(first, current)
		if d.FromVersionID != first || d.ToVersionID != current || d.UID != uid || d.Removed != 1 || d.Added != 2 ||
			!d.HasMore || d.NextOffset != 4 || d.Total != 5 || d.Hunks[0].Lines[0].Text != "До" {
			t.Fatal(d)
		}
		if reverse := diff(current, first); reverse.Added != 1 || reverse.Removed != 2 {
			t.Fatal(reverse)
		}
		if same := diff(first, first); same.Total != 0 || same.HasMore || len(same.Metadata) != 0 {
			t.Fatal(same)
		}
		if entity := s.entity(t, uid); entity.Revision != live.Revision || entity.BodyMD != live.Body {
			t.Fatalf("get_entity no longer returns current data: %+v", entity)
		}
		rejectHistory(t, s, "list_doc_versions", args{"uid": uid, "project": "other"},
			"projects/other/doc-versions"+query, domain.ErrCodeValidationError, 400)
		rejectHistory(t, s, "list_doc_versions", args{"uid": uid, "limit": -1},
			route+query+"&limit=-1", domain.ErrCodeValidationError, 400)
		rejectHistory(t, s, "list_doc_versions", args{"uid": "demo:doc:docs/../secret"},
			route+"?uid=demo:doc:docs/../secret", domain.ErrCodeValidationError, 400)
		rejectHistory(t, s, "get_doc_version", args{"uid": other.UID().String(), "version_id": first},
			route+"/"+first+"?uid="+other.UID().String(), domain.ErrCodeNotFound, 404)
		for _, id := range []string{"../../project.md", strings.Repeat("a", 64)} {
			rejectHistory(t, s, "get_doc_version", args{"uid": uid, "version_id": id},
				route+"/"+url.PathEscape(id)+query, domain.ErrCodeNotFound, 404)
		}
	})
	check(t, s.repo.WriteFileAtomic("projects/demo/_versions/"+doc.ID+".history/"+first+".snapshot", []byte("damaged")))
	s.unchanged(t, func() {
		rejectHistory(t, s, "get_doc_version", args{"uid": uid, "version_id": first}, route+"/"+first+query, domain.ErrCodeValidationError, 400)
		rejectHistory(t, s, "diff_doc_versions", args{"uid": uid, "from_version_id": first, "to_version_id": first},
			route+"/diff"+query+"&from_version_id="+first+"&to_version_id="+first, domain.ErrCodeValidationError, 400)
	})
}
