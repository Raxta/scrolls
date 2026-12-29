package markdown

import (
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func TestUpdateDocSectionFenceAwareBackticksAndTildes(t *testing.T) {
	doc := strings.Join([]string{
		"## Setup",
		"",
		"```bash",
		"# Not a heading",
		"## Target",
		"### Sub",
		"```",
		"",
		"~~~python",
		"# Another comment",
		"## Target",
		"~~~",
		"",
		"## Target",
		"",
		"Old intro.",
		"",
		"### Nested H3",
		"",
		"Old nested content.",
		"",
		"## After",
		"",
		"Keep this section.",
	}, "\n")

	updated, err := UpdateDocSection(doc, "Target", "New target content.")
	if err != nil {
		t.Fatalf("UpdateDocSection failed: %v", err)
	}

	// Code fences before Target must remain intact.
	if !strings.Contains(updated, "```bash\n# Not a heading\n## Target\n### Sub\n```") {
		t.Fatalf("backtick fenced block was corrupted:\n%s", updated)
	}
	if !strings.Contains(updated, "~~~python\n# Another comment\n## Target\n~~~") {
		t.Fatalf("tilde fenced block was corrupted:\n%s", updated)
	}
	// Old content and nested H3 inside H2 Target must be replaced up to ## After.
	if strings.Contains(updated, "Old intro.") || strings.Contains(updated, "### Nested H3") || strings.Contains(updated, "Old nested content.") {
		t.Fatalf("old H2 section content was not fully replaced:\n%s", updated)
	}
	if !strings.Contains(updated, "## Target\n\nNew target content.\n\n## After\n\nKeep this section.") {
		t.Fatalf("unexpected updated section layout:\n%s", updated)
	}
}

func TestUpdateDocSectionH3StopsAtNextH3OrH2(t *testing.T) {
	doc := strings.Join([]string{
		"## Parent",
		"",
		"### First",
		"",
		"Old first.",
		"",
		"#### Deep H4",
		"",
		"Old deep.",
		"",
		"### Second",
		"",
		"Keep second.",
		"",
		"## Next H2",
		"",
		"Keep next H2.",
	}, "\n")

	updated, err := UpdateDocSection(doc, "### First", "New first.")
	if err != nil {
		t.Fatalf("UpdateDocSection(### First) failed: %v", err)
	}
	if strings.Contains(updated, "Old first.") || strings.Contains(updated, "#### Deep H4") {
		t.Fatalf("H3 section including H4 child was not replaced:\n%s", updated)
	}
	if !strings.Contains(updated, "### First\n\nNew first.\n\n### Second\n\nKeep second.") {
		t.Fatalf("H3 replacement did not stop cleanly at next H3:\n%s", updated)
	}

	// Update Second (which ends at ## Next H2).
	updated2, err := UpdateDocSection(updated, "Second", "New second.")
	if err != nil {
		t.Fatalf("UpdateDocSection(Second) failed: %v", err)
	}
	if !strings.Contains(updated2, "### Second\n\nNew second.\n\n## Next H2\n\nKeep next H2.") {
		t.Fatalf("H3 replacement did not stop cleanly at next H2:\n%s", updated2)
	}
}

func TestUpdateDocSectionAmbiguousSection(t *testing.T) {
	doc := "## Overview\n\nFirst.\n\n## Overview\n\nSecond."
	_, err := UpdateDocSection(doc, "Overview", "Updated.")
	if err == nil {
		t.Fatalf("expected AMBIGUOUS_SECTION error, got nil")
	}
	code, ok := domain.ErrorCodeOf(err)
	if !ok || code != domain.ErrCodeAmbiguousSection {
		t.Fatalf("expected AMBIGUOUS_SECTION, got %v", err)
	}
}

func TestUpdateDocSectionNotFound(t *testing.T) {
	doc := "## Intro\n\nHello."
	_, err := UpdateDocSection(doc, "Missing", "Updated.")
	if err == nil {
		t.Fatalf("expected NOT_FOUND error, got nil")
	}
	code, ok := domain.ErrorCodeOf(err)
	if !ok || code != domain.ErrCodeNotFound {
		t.Fatalf("expected NOT_FOUND, got %v", err)
	}
}

func TestUpdateDocSectionNestedLongerFence(t *testing.T) {
	// A 4-backtick fence containing a 3-backtick fence and a fake heading.
	doc := strings.Join([]string{
		"## Example",
		"",
		"````markdown",
		"```",
		"## Real",
		"```",
		"````",
		"",
		"## Real",
		"",
		"Actual body.",
	}, "\n")

	updated, err := UpdateDocSection(doc, "Real", "Replaced body.")
	if err != nil {
		t.Fatalf("UpdateDocSection failed: %v", err)
	}
	if !strings.Contains(updated, "````markdown\n```\n## Real\n```\n````") {
		t.Fatalf("4-backtick fence was broken:\n%s", updated)
	}
	if !strings.HasSuffix(updated, "## Real\n\nReplaced body.") {
		t.Fatalf("actual section was not replaced:\n%s", updated)
	}
}
