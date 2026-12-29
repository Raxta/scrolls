package e2e

import (
	"fmt"
	"os"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

func TestTicketPreferencesBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	for _, project := range []string{active, archive} {
		s.project(t, project, t.TempDir())
		callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(project, "board", args{
			"title": "Ticket in " + project, "status": "ready",
		}))
	}
	runBrowserScript(t, s, "ticket-preferences.mjs", func(string) {})
	runBrowserScript(t, s, "settings.mjs", func(string) {})
}

func TestTicketBoardReturnBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	s.project(t, archive, t.TempDir())
	callToolJSON[domain.Ticket](t, s.harness, "create_ticket", writeArgs(archive, "other", args{"title": "Other project"}))

	var tickets []args
	for i := range 24 {
		tickets = append(tickets, args{
			"title": fmt.Sprintf("Table %d", i), "status": "ready", "priority": "high",
			"assignee": "sam", "labels": []string{"web"}, "epic_ref": "board",
		})
	}
	for _, status := range []string{"ready", "review"} {
		for i := range 18 {
			tickets = append(tickets, args{
				"title": fmt.Sprintf("Card %s %d", status, i), "status": status,
				"priority": "low", "labels": []string{"ui"},
				"body": "[Jump](#details)\n\n## Details\n\nTicket details.",
			})
		}
	}
	tickets = append(tickets, args{"title": "Reassign", "assignee": "alex"})
	created := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "board", args{
		"epics":   []args{{"ref": "board", "title": "Board", "status": "active", "body": goal}},
		"tickets": tickets,
	}))
	s = s.rebuild(t)
	runBrowserScript(t, s, "ticket-board.mjs", func(line string) {
		if line == "Reassign" {
			ticket := created.Tickets[len(created.Tickets)-1]
			callToolJSON[domain.Ticket](t, s.harness, "update_ticket_fields", writeArgs(active, "move", args{
				"ticket_id": ticket.ID, "expected_revision": ticket.Revision, "assignee": "robin",
			}))
		}
	})
}
