package e2e

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func TestDocVersionBrowser(t *testing.T) {
	if os.Getenv("SCROLLS_BROWSER") == "" {
		t.Skip("set SCROLLS_BROWSER to a Playwright channel or browser executable")
	}
	s := startStand(t, t.TempDir())
	s.project(t, "demo", t.TempDir())
	create := func(id, title, body string) domain.Doc {
		return callToolJSON[domain.Doc](t, s.agent, "create_doc", writeArgs("demo", "create", args{
			"actor": "Alex", "doc_id": id, "title": title, "body": body,
		}))
	}
	create("docs/setup", "Setup", "## Start here")
	doc := create("docs/releases", "Release report", strings.Repeat("LongLine", 400)+"\n"+strings.Repeat("Legacy row\n", 120))
	edit := func(actor, body string) {
		doc = callToolJSON[domain.Doc](t, s.agent, "replace_doc_body", writeArgs("demo", "edit", args{
			"actor": actor, "doc_id": doc.ID, "expected_revision": doc.Revision, "body": body,
		}))
	}
	const intro = "## Test results\n\nAll checks ran on the staging server.\n\n"
	const footer = "\n\n## Next steps\n\nReview the **release checklist**."
	edit("Sam", intro+"- 36 passed\n- 2 pending\n\n<script>window.unsafe = true</script>"+footer)
	edit("Robin", intro+"- 38 passed\n- 0 pending\n\nReady for review."+footer)

	runBrowserScript(t, s, "doc-versions.mjs", func(line string) {
		// Perform the live write outside the browser, after the user has picked a pair.
		switch line {
		case "Ready for SSE":
			edit("Alex", "## Latest release\n\nReview complete.")
		case "Ready for second SSE":
			edit("Sam", "## Follow-up\n\nChecklist complete.")
		}
	})
}

func runBrowserScript(t *testing.T, s *stand, name string, onLine func(string)) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join(findRepoRoot(t), "web", "browser", name), s.server.URL)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	check(t, err)
	check(t, cmd.Start())
	log := bufio.NewScanner(out)
	for log.Scan() {
		t.Log(log.Text())
		onLine(log.Text())
	}
	check(t, log.Err())
	if err := cmd.Wait(); err != nil {
		t.Fatalf("browser: %v\n%s", err, stderr.String())
	}
}
