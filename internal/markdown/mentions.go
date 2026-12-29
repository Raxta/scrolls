package markdown

import (
	"strings"

	"scrolls/internal/domain"
)

// Mention represents a unique graph target. An empty Project means the source project.
type Mention struct {
	Project string            `json:"project,omitempty"`
	Type    domain.EntityType `json:"type"`
	Target  string            `json:"target"`
}

// ExtractMentions preserves the original graph API for Markdown without a source path.
// Use ExtractLinks for individual occurrences, path hints and external URLs.
func ExtractMentions(md, projectPrefix string) []Mention {
	return GraphMentions(ExtractLinks(md, ""), projectPrefix)
}

// GraphMentions projects explicit entity references into the existing graph.
// A file or an inline path hint requires a lookup before it can become an edge.
func GraphMentions(links []LinkOccurrence, projectPrefix string) []Mention {
	seen := make(map[Mention]bool)
	out := make([]Mention, 0)
	for _, link := range links {
		if link.Reason != "" || link.External {
			continue
		}
		m := Mention{Project: link.Project, Type: link.Type, Target: link.LocalID}
		if m.Type == "" {
			if link.Kind != LinkPath && link.Kind != LinkMarkdown {
				continue
			}
			// Legacy Markdown links to canonical doc files used the .md suffix.
			id, _, _ := strings.Cut(link.Target, "#")
			if !strings.HasPrefix(id, "docs/") || id != link.NormalizedPath {
				continue
			}
			if link.Kind == LinkMarkdown {
				id = strings.TrimSuffix(id, ".md")
			}
			if domain.ValidateDocID(id) != nil {
				continue
			}
			m.Type, m.Target = domain.EntityTypeDoc, id
		}
		if m.Project == "" && m.Type == domain.EntityTypeTicket && projectPrefix != "" && !strings.HasPrefix(m.Target, projectPrefix+"-") {
			continue
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}
