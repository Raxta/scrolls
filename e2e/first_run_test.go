package e2e

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

// Execute the published tools/call parameters, including the IDs used for retries.
func firstRunCalls(t *testing.T) map[string]args {
	t.Helper()
	fence := regexp.MustCompile("(?s)```json\\s+(.*?)\\s*```")
	read := func(path string) map[string]args {
		guide, err := os.ReadFile(path)
		check(t, err)
		calls := map[string]args{}
		tools := []string{"create_project", "create_epic", "create_ticket", "get_entity"}
		examples := fence.FindAllSubmatch(guide, -1)
		if len(examples) != len(tools) {
			t.Fatalf("%s: got %d MCP examples, want %d", path, len(examples), len(tools))
		}
		for i, example := range examples {
			var call struct {
				Name      string
				Arguments args
			}
			check(t, json.Unmarshal(example[1], &call))
			if call.Name != tools[i] {
				t.Fatalf("%s: got %q, want %q", path, call.Name, tools[i])
			}
			calls[call.Name] = call.Arguments
		}
		return calls
	}
	calls := read("../docs/first-run.md")
	if !reflect.DeepEqual(calls, read("../docs/first-run.ru.md")) {
		t.Fatal("the first-run guides use different MCP calls")
	}
	return calls
}

func TestFirstRun(t *testing.T) {
	calls := firstRunCalls(t)
	s := startStand(t, t.TempDir())
	callToolJSON[domain.Project](t, s.harness, "create_project", calls["create_project"])
	read := func() string {
		ticket := callToolJSON[sqlite.EntityDetail](t, s.agent, "get_entity", calls["get_entity"])
		if ticket.UID != "demo:ticket:DEMO-001" || ticket.Assignee != "alex" || ticket.Status != "ready" ||
			ticket.Epic == nil || ticket.Epic.ID != "EPIC-001" || s.count(t, "SELECT count(*) FROM entities") != 3 {
			t.Fatalf("unexpected first ticket: %+v", ticket)
		}
		return ticket.Revision
	}
	write := func() {
		callToolJSON[domain.Epic](t, s.harness, "create_epic", calls["create_epic"])
		callToolJSON[domain.Ticket](t, s.harness, "create_ticket", calls["create_ticket"])
	}
	write()
	revision := read()
	s = s.rebuild(t)
	if read() != revision {
		t.Fatal("ticket changed after restart and reindex")
	}
	write()
	if read() != revision {
		t.Fatal("repeating the demo changed the ticket")
	}
}

func TestFirstRunBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	calls := firstRunCalls(t)
	s := startStand(t, t.TempDir())
	runBrowserScript(t, s, "first-run.mjs", func(line string) {
		switch line {
		case "Create project":
			callToolJSON[domain.Project](t, s.harness, "create_project", calls["create_project"])
		case "Create ticket":
			callToolJSON[domain.Epic](t, s.harness, "create_epic", calls["create_epic"])
			callToolJSON[domain.Ticket](t, s.harness, "create_ticket", calls["create_ticket"])
		}
	})
}
