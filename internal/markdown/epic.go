package markdown

import (
	"regexp"
	"strings"
)

// EpicDescription reads the same sections for activation and for the context view.
// Imported descriptions can also put both labels in a single paragraph.
func EpicDescription(body string) (goal, criteria string) {
	body = NormalizeLF(body)
	lines := strings.Split(body, "\n")
	sections := ParseSections(body)
	for _, section := range sections {
		text := strings.TrimSpace(strings.Join(lines[section.StartLine+1:section.EndLine], "\n"))
		switch strings.ToLower(strings.TrimSuffix(section.Heading, ":")) {
		case "цель", "goal":
			goal = text
		case "критерии", "критерии завершения", "критерии приемки", "критерии приёмки", "criteria", "completion criteria", "acceptance criteria":
			criteria = text
		}
	}
	if goal == "" && criteria == "" && len(sections) == 0 {
		if m := inlineDescription.FindStringSubmatch(strings.TrimSpace(body)); m != nil {
			return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		}
	}
	return goal, criteria
}

var inlineDescription = regexp.MustCompile(`(?is)^(?:цель|goal)\s*[:—–-]\s*(.*?)\s+(?:готово,\s*когда\s+|(?:критерии(?: завершения| при[её]мки)?|(?:completion |acceptance )?criteria)\s*[:—–-]\s*)(.+)$`)
