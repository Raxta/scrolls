package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"scrolls/internal/managed"
)

func digest(path string) string {
	return fmt.Sprintf("%x", sha256.Sum256(must(os.ReadFile(path))))
}

type tree map[string]string

func inventory(dir string) tree {
	files := tree{}
	check(fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		check(err)
		if path == "_index" {
			return fs.SkipDir
		}
		if !entry.IsDir() {
			require(entry.Type().IsRegular(), "unexpected file type")
			files[path] = digest(filepath.Join(dir, path))
		}
		return nil
	}))
	has := func(part string) bool {
		for path := range files {
			if strings.Contains(path, part) {
				return true
			}
		}
		return false
	}
	require(has("_versions/") && has("_audit/") && has("_artifacts/"), "missing history, audit or attachments")
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte{0, 42, 255, 7}))
	for name, hash := range files {
		if strings.HasPrefix(name, "_artifacts/") && hash == expected {
			return files
		}
	}
	panic("wrong attachment bytes")
}

func (expected tree) compare(dir string) {
	require(maps.Equal(expected, inventory(dir)), "different canonical data")
}

func (expected tree) snapshot(c managed.Current, id, tag string) {
	backup := filepath.Join(c.Root, "backups", id)
	data := filepath.Join(backup, "data")
	var s managed.Snapshot
	check(json.Unmarshal(must(os.ReadFile(filepath.Join(backup, "manifest.json"))), &s))
	require(id != "" && s.SnapshotID == id && s.Verified && s.Installation.Tag == tag &&
		s.Installation.InstallID == c.Installation.InstallID && s.Installation.Revision == revisions[tag], "wrong snapshot")
	for _, f := range s.Files {
		require(fs.ValidPath(f.Path) && digest(filepath.Join(data, f.Path)) == f.SHA256, "snapshot checksum mismatch")
	}
	expected.compare(data)
}

type authorization string

func (token authorization) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
}

func (t trial) connect(role string) *mcp.ClientSession {
	token := t.agent
	if role == "harness" {
		token = t.harness
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "acceptance", Version: "1"}, nil)
	session := must(client.Connect(t.ctx, &mcp.StreamableClientTransport{
		Endpoint: "http://" + t.addr + "/mcp/" + role, HTTPClient: &http.Client{Transport: authorization(token), Timeout: 10 * time.Second},
	}, nil))
	return session
}

type args map[string]any

func (t trial) call(s *mcp.ClientSession, name string, params args) string {
	if name != "create_project" {
		params["project"] = "accept"
	}
	if name != "get_entity" && name != "list_doc_versions" {
		params["actor"], params["run_id"] = "checker", "acceptance"
	}
	r := must(s.CallTool(t.ctx, &mcp.CallToolParams{Name: name, Arguments: params}))
	require(!r.IsError && len(r.Content) > 0, "MCP failed: "+name)
	return r.Content[0].(*mcp.TextContent).Text
}

func revision(raw string) string {
	var entity struct{ Revision string }
	check(json.Unmarshal([]byte(raw), &entity))
	require(entity.Revision != "", "missing entity revision")
	return entity.Revision
}

func (t trial) seed() {
	h := t.connect("harness")
	defer h.Close()
	ws := filepath.Join(t.work, "workspace")
	check(os.Mkdir(ws, 0700))
	check(os.WriteFile(filepath.Join(ws, "proof.bin"), []byte{0, 42, 255, 7}, 0600))
	t.call(h, "create_project", args{"id": "accept", "prefix": "EX", "title": "Acceptance", "workspace_root": ws})
	ticket := t.call(h, "create_ticket", args{"title": "Check restoration", "assignee": "sam", "status": "in_progress"})
	t.call(h, "collect_ticket_artifacts", args{"ticket_id": "EX-001", "expected_revision": revision(ticket), "mode": "copy", "items": []args{{"path": "proof.bin"}}})
	doc := t.call(h, "create_doc", args{"doc_id": "docs/guide", "title": "Guide", "body": "Initial version"})
	t.call(h, "append_doc", args{"doc_id": "docs/guide", "content": "Second version", "expected_revision": revision(doc)})
}

const ticketUID = "accept:ticket:EX-001"
const docUID = "accept:doc:docs/guide"
const late = "Recorded after update"

func (t trial) addWork() {
	a := t.connect("agent")
	defer a.Close()
	current := t.call(a, "get_entity", args{"uid": ticketUID})
	t.call(a, "append_ticket_worklog", args{"ticket_id": "EX-001", "expected_revision": revision(current), "body": late})
}

func (t trial) inspectData(after bool) {
	for _, role := range []string{"harness", "agent"} {
		session := t.connect(role)
		defer session.Close()
		tools := must(session.ListTools(t.ctx, nil))
		canCreate := false
		for _, tool := range tools.Tools {
			if tool.Name == "create_project" {
				canCreate = true
			}
		}
		require(canCreate == (role == "harness"), "wrong MCP role")
		raw := t.call(session, "get_entity", args{"uid": ticketUID})
		var ticket struct {
			Assignee, Title string
			Body            string `json:"body_md"`
		}
		check(json.Unmarshal([]byte(raw), &ticket))
		require(ticket.Title == "Check restoration" && ticket.Assignee == "sam" &&
			strings.Contains(ticket.Body, late) == after, "ticket, assignment or worklog changed")
		doc := t.call(session, "get_entity", args{"uid": docUID})
		require(strings.Contains(doc, "Initial version") && strings.Contains(doc, "Second version"), "document changed")
		versions := t.call(session, "list_doc_versions", args{"uid": docUID})
		var history struct{ Versions []json.RawMessage }
		check(json.Unmarshal([]byte(versions), &history))
		require(len(history.Versions) == 2, "missing history")
	}
}
