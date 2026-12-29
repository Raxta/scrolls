package e2e

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

func TestTicketAssignee(t *testing.T) {
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())

	// Compare each write with the canonical file and both read transports.
	verify := func(step string, ticket domain.Ticket, want string) {
		t.Helper()
		uid := ticket.UID().String()
		md, _, err := s.repo.ReadTicket("demo", ticket.ID)
		check(t, err)
		for _, got := range []*domain.Ticket{&ticket, md} {
			if got.Revision != ticket.Revision || (want == "") != (got.Assignee == nil) || got.Assignee != nil && *got.Assignee != want {
				t.Fatalf("%s: unexpected ticket: %+v", step, got)
			}
		}
		for _, got := range []sqlite.EntityDetail{s.entity(t, uid), getJSON[sqlite.EntityDetail](t, s, "entities/"+uid)} {
			if got.Assignee != want || got.Revision != ticket.Revision {
				t.Fatalf("%s: unexpected detail: %+v", step, got)
			}
		}
		type list struct{ Entities []sqlite.EntitySummary }
		mcp := callToolJSON[list](t, s.agent, "list_entities", args{"project": "demo", "type": "ticket", "assignee": want})
		rest := getJSON[list](t, s, "projects/demo/entities?type=ticket&assignee="+url.QueryEscape(want))
		for _, page := range []list{mcp, rest} {
			found := false
			for _, row := range page.Entities {
				if want != "" && row.Assignee != want {
					t.Fatalf("%s: filter mismatch: %+v", step, row)
				}
				if row.UID == uid && row.Revision == ticket.Revision && row.Assignee == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: missing %s with assignee %q: %+v", step, uid, want, page)
			}
		}
		t.Logf("%s %s status=%s revision=%s assignee=%q", step, ticket.ID, ticket.Status, ticket.Revision, want)
	}
	start := func(ticket domain.Ticket) domain.Ticket {
		return callToolJSON[domain.Ticket](t, s.agent, "update_ticket_status", writeArgs("demo", "start", args{
			"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "actor": "dispatcher", "status": "in_progress",
		}))
	}

	original := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "original", args{"title": "Original", "status": "ready"}))
	verify("Harness create_ticket", original, "")
	verify("Agent update_ticket_status without assignment", start(original), "")
	created := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "create", args{"title": "Assigned", "assignee": "alex"}))
	verify("Harness create_ticket", created, "alex")
	imported := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs("demo", "import", args{
		"tickets": []args{{"title": "Imported", "status": "ready", "assignee": "sam"}},
	}))
	ticket := *imported.Tickets[0]
	verify("Harness import_batch", ticket, "sam")
	change := func(fields args) args {
		fields["ticket_id"] = ticket.ID
		fields["expected_revision"] = ticket.Revision
		return writeArgs("demo", "edit", fields)
	}
	ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", change(args{"priority": "high"}))
	verify("Harness update_ticket_fields omitted", ticket, "sam")
	ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", change(args{"assignee": ""}))
	verify("Harness update_ticket_fields clear", ticket, "")

	// Run the documented handoff so a missing assignee in the example fails the test.
	guide, err := os.ReadFile("../docs/integration.md")
	check(t, err)
	example := regexp.MustCompile("(?s)```json\\s+(\\{\\s*\"name\"\\s*:\\s*\"update_ticket_fields\".*?})\\s*```").FindSubmatch(guide)
	if example == nil {
		t.Fatal("missing Harness assignment example in integration guide")
	}
	var request struct{ Arguments args }
	check(t, json.Unmarshal(example[1], &request))
	request.Arguments["expected_revision"] = ticket.Revision
	ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", request.Arguments)
	verify("Harness update_ticket_fields assign", ticket, "worker")
	ticket = start(ticket)
	verify("Agent update_ticket_status", ticket, "worker")

	reassign := change(args{"assignee": "robin"})
	ticket = callToolJSON[domain.Ticket](t, s.agent, "append_ticket_worklog", change(args{"actor": "reviewer", "body": "Checked"}))
	verify("Agent append_ticket_worklog", ticket, "worker")
	s.reject(t, s.harness, "update_ticket_fields", reassign, domain.ErrCodeConflict)
	verify("Harness update_ticket_fields CONFLICT", ticket, "worker")
	reassign["expected_revision"] = s.entity(t, ticket.UID().String()).Revision
	ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", reassign)
	verify("Harness update_ticket_fields retry", ticket, "robin")
	s = s.rebuild(t)
	verify("restart + reindex", ticket, "robin")
}

func TestTicketAssigneeBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	ticket := callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs("demo", "create", args{
		"title": "Check assignee", "status": "in_progress", "assignee": "sam",
	}))
	s = s.rebuild(t)
	runBrowserScript(t, s, "ticket-assignee.mjs", func(line string) {
		if line == "Replace" || line == "Clear" {
			assignee := "robin"
			if line == "Clear" {
				assignee = ""
			}
			ticket = callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", writeArgs("demo", "edit", args{
				"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "assignee": assignee,
			}))
			t.Logf("Harness update_ticket_fields revision=%s assignee=%q", ticket.Revision, assignee)
		}
	})
}
