package e2e

import (
	"fmt"
	"os"
	"testing"

	"scrolls/internal/app"
)

func TestEpicTicketGroupsBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, active, t.TempDir())
	var epics, tickets []args
	for _, ref := range []string{"later", "both", "small"} {
		epics = append(epics, args{"ref": ref, "title": ref, "status": "active", "body": goal})
	}
	add := func(ref, status string, count int) {
		for range count {
			tickets = append(tickets, args{
				"epic_ref": ref, "title": fmt.Sprintf("Task %d", len(tickets)+1), "status": status,
			})
		}
	}
	add("later", "done", 22)
	add("later", "backlog", 2)
	add("later", "blocked", 1)
	add("both", "backlog", 11)
	add("both", "done", 12)
	add("small", "done", 9)
	add("small", "blocked", 1)
	callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs(active, "groups", args{
		"epics": epics, "tickets": tickets,
	}))
	runBrowserScript(t, s, "epic-tickets.mjs", func(string) {})
}
