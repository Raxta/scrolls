package markdown

import (
	"fmt"
	"strings"

	"scrolls/internal/domain"
)

// Section represents a parsed Markdown ATX heading section outside fenced code blocks.
type Section struct {
	Level     int    // 1..6
	Heading   string // Trimmed heading text without leading '#' markers
	StartLine int    // 0-based line index of the heading line
	EndLine   int    // Exclusive 0-based line index where the section ends
}

// fenceTracker tracks CommonMark fenced code block state across lines (``` and ~~~).
type fenceTracker struct {
	active bool
	char   byte
	count  int
}

// ProcessLine updates the fence state for line and reports whether line is inside
// (or is an opening/closing delimiter of) a fenced code block.
func (f *fenceTracker) ProcessLine(line string) bool {
	trimmed, indent := stripUpToThreeSpaces(line)
	if indent > 3 {
		return f.active
	}

	if !f.active {
		if len(trimmed) < 3 {
			return false
		}
		ch := trimmed[0]
		if ch != '`' && ch != '~' {
			return false
		}
		n := countLeadingByte(trimmed, ch)
		if n < 3 {
			return false
		}
		rest := trimmed[n:]
		// Per CommonMark, backtick fence info strings cannot contain backticks.
		if ch == '`' && strings.ContainsRune(rest, '`') {
			return false
		}
		f.active = true
		f.char = ch
		f.count = n
		return true
	}

	// Currently inside a fenced code block: check for a valid closing fence.
	if len(trimmed) >= f.count && trimmed[0] == f.char {
		n := countLeadingByte(trimmed, f.char)
		if n >= f.count && strings.Trim(trimmed[n:], " \t") == "" {
			f.active = false
			f.char = 0
			f.count = 0
			return true
		}
	}
	return true
}

func stripUpToThreeSpaces(line string) (string, int) {
	indent := 0
	for indent < len(line) && line[indent] == ' ' && indent < 4 {
		indent++
	}
	if indent > 3 {
		return line, indent
	}
	return line[indent:], indent
}

func countLeadingByte(s string, b byte) int {
	n := 0
	for n < len(s) && s[n] == b {
		n++
	}
	return n
}

// parseATXHeading parses a CommonMark ATX heading line (levels 1..6).
func parseATXHeading(line string) (level int, text string, ok bool) {
	trimmed, indent := stripUpToThreeSpaces(line)
	if indent > 3 || len(trimmed) == 0 || trimmed[0] != '#' {
		return 0, "", false
	}

	level = countLeadingByte(trimmed, '#')
	if level < 1 || level > 6 {
		return 0, "", false
	}

	rest := trimmed[level:]
	if len(rest) > 0 && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "", false
	}

	rest = strings.TrimSpace(rest)
	// Strip optional closing sequence of '#' preceded by space or tab.
	if strings.HasSuffix(rest, "#") {
		i := len(rest) - 1
		for i >= 0 && rest[i] == '#' {
			i--
		}
		if i < 0 {
			rest = ""
		} else if rest[i] == ' ' || rest[i] == '\t' {
			rest = strings.TrimSpace(rest[:i])
		}
	}

	return level, rest, true
}

// ParseSections extracts all ATX headings outside fenced code blocks along with their line spans.
// Each section of level H_k spans from its heading line up to the next heading of level <= H_k (or EOF).
func ParseSections(body string) []Section {
	norm := NormalizeLF(body)
	if norm == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")

	var headings []Section
	var ft fenceTracker
	for i, line := range lines {
		if ft.ProcessLine(line) {
			continue
		}
		if level, text, ok := parseATXHeading(line); ok {
			headings = append(headings, Section{
				Level:     level,
				Heading:   text,
				StartLine: i,
				EndLine:   len(lines),
			})
		}
	}

	for i := range headings {
		for j := i + 1; j < len(headings); j++ {
			if headings[j].Level <= headings[i].Level {
				headings[i].EndLine = headings[j].StartLine
				break
			}
		}
	}

	return headings
}

// UpdateDocSection performs a fence-aware replacement of an H2 or H3 Markdown section.
// The heading argument may be either a plain heading title (e.g. "Endpoints") matching H2/H3,
// or an explicit ATX heading (e.g. "## Endpoints" or "### Details").
//
// It replaces the body of the matched section of level H_k up to the next heading of level <= H_k.
// Returns NOT_FOUND if no section matches, or AMBIGUOUS_SECTION if multiple sections match.
func UpdateDocSection(body string, heading string, newContent string) (string, error) {
	target := strings.TrimSpace(heading)
	if target == "" {
		return "", domain.NewValidationError("heading", "empty", "section heading must not be empty")
	}

	targetLevel := 0
	targetText := target
	if lvl, txt, ok := parseATXHeading(target); ok {
		if lvl != 2 && lvl != 3 {
			return "", domain.NewValidationError("heading", "unsupported_level", fmt.Sprintf("UpdateDocSection only supports H2 and H3 headings, got H%d", lvl))
		}
		if txt == "" {
			return "", domain.NewValidationError("heading", "empty", "section heading text must not be empty")
		}
		targetLevel = lvl
		targetText = txt
	}

	normBody := NormalizeLF(body)
	lines := strings.Split(normBody, "\n")
	sections := ParseSections(normBody)

	var matches []Section
	for _, sec := range sections {
		if targetLevel == 0 {
			if sec.Level != 2 && sec.Level != 3 {
				continue
			}
		} else if sec.Level != targetLevel {
			continue
		}
		if sec.Heading == targetText {
			matches = append(matches, sec)
		}
	}

	if len(matches) == 0 {
		return "", domain.NewNotFoundError(heading, fmt.Sprintf("section %q not found", heading))
	}
	if len(matches) > 1 {
		return "", domain.NewAmbiguousSectionError(heading, len(matches), "")
	}

	match := matches[0]
	normContent := strings.Trim(NormalizeLF(newContent), "\n")

	before := strings.Join(lines[:match.StartLine+1], "\n")
	var out strings.Builder
	out.WriteString(before)
	if normContent != "" {
		out.WriteString("\n\n")
		out.WriteString(normContent)
	}
	if match.EndLine < len(lines) {
		after := strings.TrimLeft(strings.Join(lines[match.EndLine:], "\n"), "\n")
		if after != "" {
			out.WriteString("\n\n")
			out.WriteString(after)
		}
	}

	return out.String(), nil
}
