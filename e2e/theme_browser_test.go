package e2e

import (
	"os"
	"testing"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

func TestThemeBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, "demo", "")
	const intro = "## Release checklist\n\nRead the [guide](#checks) and ADR-001. Run `check` before release.\n\n"
	const code = "## Checks\n\n```js\n// Check the release\nconst ready = passed === 12\nconsole.log('Ready', ready)\n```\n"
	var tickets []args
	for _, row := range []struct{ status, priority, task string }{
		{"backlog", "low", "Plan release"},
		{"ready", "medium", "Test on mobile"},
		{"in_progress", "high", "Update guide"},
		{"blocked", "critical", "Check results"},
		{"review", "medium", "Review changes"},
		{"done", "high", "Publish notes"},
		{"canceled", "low", "Remove draft"},
	} {
		for _, feature := range []string{"Search", "Reports", "Export"} {
			tickets = append(tickets, args{
				"title": feature + " · " + row.task, "priority": row.priority, "status": row.status,
				"assignee": "sam", "labels": []string{"web"}, "epic_ref": "release", "body": intro + code,
			})
		}
	}
	created := callToolJSON[app.ImportBatchResult](t, s.harness, "import_batch", writeArgs("demo", "release", args{
		"epics":   []args{{"ref": "release", "title": "Release checklist", "status": "active", "body": goal}},
		"adrs":    []args{{"title": "Release schedule", "status": "accepted", "body": "Publish once a week."}},
		"docs":    []args{{"doc_id": "docs/guide", "title": "Release guide", "status": "draft", "body": intro + "Review pending.\n\n" + code}},
		"tickets": tickets,
	}))
	doc := created.Docs[0]
	callToolJSON[domain.Doc](t, s.agent, "replace_doc_body", writeArgs("demo", "review", args{
		"doc_id": doc.ID, "expected_revision": doc.Revision, "body": intro + "> Review complete.\n\n" + code,
	}))
	runBrowserScript(t, s, "theme.mjs", func(string) {})
}
