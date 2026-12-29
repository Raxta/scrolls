package markdown

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"scrolls/internal/domain"
)

const worklogHeadingLine = "## Worklog"

var worklogEntryHeaderRe = regexp.MustCompile(`^###\s+(\S+)\s*\|\s*actor:\s*([^|]+?)\s*\|\s*run:\s*(.+?)\s*$`)

// SplitTicketBody structurally separates a ticket's Markdown body into the description
// preceding "## Worklog" and the raw content inside "## Worklog" (fence-aware).
func SplitTicketBody(mdBody string) (description string, worklogRaw string, hasWorklog bool) {
	norm := NormalizeLF(mdBody)
	if norm == "" {
		return "", "", false
	}

	lines := strings.Split(norm, "\n")
	var ft fenceTracker
	worklogIdx := -1
	for i, line := range lines {
		if ft.ProcessLine(line) {
			continue
		}
		if level, text, ok := parseATXHeading(line); ok && level == 2 && strings.EqualFold(text, "Worklog") {
			worklogIdx = i
			break
		}
	}

	if worklogIdx == -1 {
		return strings.Trim(norm, "\n"), "", false
	}

	desc := strings.Trim(strings.Join(lines[:worklogIdx], "\n"), "\n")
	wl := strings.Trim(strings.Join(lines[worklogIdx+1:], "\n"), "\n")
	return desc, wl, true
}

// ParseWorklogEntries parses structured Worklog entries from the raw content of "## Worklog".
func ParseWorklogEntries(worklogRaw string) ([]domain.WorklogEntry, error) {
	norm := strings.TrimSpace(NormalizeLF(worklogRaw))
	if norm == "" {
		return []domain.WorklogEntry{}, nil
	}

	lines := strings.Split(NormalizeLF(worklogRaw), "\n")
	var entries []domain.WorklogEntry
	var current *domain.WorklogEntry
	var bodyLines []string
	var ft fenceTracker

	flush := func() {
		if current == nil {
			return
		}
		body := strings.Trim(strings.Join(bodyLines, "\n"), "\n")
		current.Body = body
		current.ArtifactIDs = extractArtifactIDs(body)
		entries = append(entries, *current)
		current = nil
		bodyLines = nil
	}

	for _, line := range lines {
		inFence := ft.ProcessLine(line)
		if !inFence && !isIndentedCode(line) {
			if m := worklogEntryHeaderRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				ts, err := time.Parse(time.RFC3339, m[1])
				if err != nil {
					return nil, domain.NewValidationError("worklog", "invalid_timestamp", fmt.Sprintf("invalid worklog entry timestamp %q: %v", m[1], err))
				}
				flush()
				current = &domain.WorklogEntry{
					Timestamp: ts.UTC(),
					Actor:     strings.TrimSpace(m[2]),
					RunID:     strings.TrimSpace(m[3]),
				}
				continue
			}
		}

		if current != nil {
			bodyLines = append(bodyLines, line)
		}
	}
	flush()

	if entries == nil {
		return []domain.WorklogEntry{}, nil
	}
	return entries, nil
}

// FormatWorklogEntry formats a single WorklogEntry in canonical Markdown form.
func FormatWorklogEntry(entry domain.WorklogEntry) (string, error) {
	if entry.Timestamp.IsZero() {
		return "", domain.NewValidationError("worklog.timestamp", "empty", "worklog entry timestamp must not be zero")
	}
	actor := strings.TrimSpace(entry.Actor)
	if actor == "" {
		return "", domain.NewValidationError("worklog.actor", "empty", "worklog entry actor must not be empty")
	}
	runID := strings.TrimSpace(entry.RunID)
	if runID == "" {
		return "", domain.NewValidationError("worklog.run_id", "empty", "worklog entry run_id must not be empty")
	}
	body := strings.Trim(NormalizeLF(entry.Body), "\n")
	if strings.TrimSpace(body) == "" {
		return "", domain.NewValidationError("worklog.body", "empty", "worklog entry body must not be empty")
	}

	header := fmt.Sprintf("### %s | actor: %s | run: %s", entry.Timestamp.UTC().Format(time.RFC3339Nano), actor, runID)
	return header + "\n" + body, nil
}

// AppendWorklog appends a new WorklogEntry to the "## Worklog" section of ticketBody,
// preserving the existing description and all previously recorded Worklog entries untouched.
func AppendWorklog(ticketBody string, entry domain.WorklogEntry) (string, error) {
	formatted, err := FormatWorklogEntry(entry)
	if err != nil {
		return "", err
	}

	desc, existingWorklog, _ := SplitTicketBody(ticketBody)
	var newWorklog string
	if existingWorklog != "" {
		newWorklog = existingWorklog + "\n\n" + formatted
	} else {
		newWorklog = formatted
	}

	return joinTicketBodyAndWorklog(desc, newWorklog), nil
}

// ReplaceTicketDescription replaces only the description part of ticketBody preceding "## Worklog",
// guaranteeing that existing "## Worklog" entries are preserved verbatim.
func ReplaceTicketDescription(ticketBody string, newDescription string) (string, error) {
	normDesc := strings.Trim(NormalizeLF(newDescription), "\n")
	if hasWorklogHeading(normDesc) {
		return "", domain.NewValidationError("body", "worklog_heading_forbidden", "ticket description must not contain a '## Worklog' heading")
	}

	_, existingWorklog, _ := SplitTicketBody(ticketBody)
	return joinTicketBodyAndWorklog(normDesc, existingWorklog), nil
}

// AssembleTicketBody builds a canonical ticket Markdown body from a description and structured Worklog entries.
func AssembleTicketBody(description string, entries []domain.WorklogEntry) (string, error) {
	normDesc := strings.Trim(NormalizeLF(description), "\n")
	if hasWorklogHeading(normDesc) {
		return "", domain.NewValidationError("body", "worklog_heading_forbidden", "ticket description must not contain a '## Worklog' heading")
	}

	formattedEntries := make([]string, 0, len(entries))
	for _, entry := range entries {
		formatted, err := FormatWorklogEntry(entry)
		if err != nil {
			return "", err
		}
		formattedEntries = append(formattedEntries, formatted)
	}

	return joinTicketBodyAndWorklog(normDesc, strings.Join(formattedEntries, "\n\n")), nil
}

// NewVerificationEntry keeps user-supplied commands out of Markdown syntax.
func NewVerificationEntry(run domain.TicketVerification) domain.WorklogEntry {
	entry := domain.WorklogEntry{Timestamp: run.RecordedAt, Actor: run.Actor, RunID: run.RunID}
	entry.Body = fmt.Sprintf("Git `%s` · %s · %s", run.TestedCommit, run.Outcome, run.Worktree)
	if run.ArtifactID != "" {
		entry.Body += " · [artifact:" + run.ArtifactID + "]"
		entry.ArtifactIDs = []string{run.ArtifactID}
	}
	entry.Body += "\n\ncovered_commits · `" + strings.Join(run.CoveredCommits, "`, `") + "`"
	fence := strings.Repeat("~", max(3, strings.Count(run.Scope, "~")+1))
	entry.Body += "\n\n" + fence + "\n" + NormalizeLF(run.Scope) + "\n" + fence
	return entry
}

// FormatArtifactWorklogEntry builds the standard Worklog entry body listing collected artifacts:
// "[artifact:<id>] <filename> (<kind>, <size>, sha256:<short>) — <caption>".
func FormatArtifactWorklogEntry(artifacts []domain.ArtifactMeta) string {
	if len(artifacts) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("Собраны доказательства выполнения:\n")
	for i, art := range artifacts {
		if i > 0 {
			b.WriteByte('\n')
		}
		shortSHA := art.SHA256
		if len(shortSHA) > 8 {
			shortSHA = shortSHA[:8]
		}
		sizeStr := formatArtifactSize(art.SizeBytes)
		fmt.Fprintf(&b, "- [artifact:%s] %s (%s, %s, sha256:%s)", art.ArtifactID, art.Filename, art.Kind, sizeStr, shortSHA)
		if caption := strings.TrimSpace(art.Caption); caption != "" {
			b.WriteString(" — ")
			b.WriteString(caption)
		}
	}
	return b.String()
}

// NewArtifactWorklogEntry constructs a WorklogEntry populated with the formatted artifact summary
// and extracted ArtifactIDs.
func NewArtifactWorklogEntry(timestamp time.Time, actor, runID string, artifacts []domain.ArtifactMeta) domain.WorklogEntry {
	ids := make([]string, 0, len(artifacts))
	for _, art := range artifacts {
		if art.ArtifactID != "" {
			ids = append(ids, art.ArtifactID)
		}
	}
	return domain.WorklogEntry{
		Timestamp:   timestamp.UTC(),
		Actor:       actor,
		RunID:       runID,
		Body:        FormatArtifactWorklogEntry(artifacts),
		ArtifactIDs: ids,
	}
}

func joinTicketBodyAndWorklog(desc string, worklogRaw string) string {
	var b strings.Builder
	if desc != "" {
		b.WriteString(desc)
		b.WriteString("\n\n")
	}
	b.WriteString(worklogHeadingLine)
	if worklogRaw != "" {
		b.WriteString("\n\n")
		b.WriteString(worklogRaw)
	}
	return b.String()
}

func hasWorklogHeading(md string) bool {
	if md == "" {
		return false
	}
	var ft fenceTracker
	for _, line := range strings.Split(NormalizeLF(md), "\n") {
		if ft.ProcessLine(line) {
			continue
		}
		if level, text, ok := parseATXHeading(line); ok && level == 2 && strings.EqualFold(text, "Worklog") {
			return true
		}
	}
	return false
}

func extractArtifactIDs(text string) []string {
	if !strings.Contains(text, "[artifact:") {
		return nil
	}
	seen := make(map[string]bool)
	var ids []string
	for _, link := range ExtractLinks(text, "") {
		if link.Kind != LinkArtifact || seen[link.LocalID] {
			continue
		}
		seen[link.LocalID] = true
		ids = append(ids, link.LocalID)
	}
	return ids
}

func formatArtifactSize(sizeBytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case sizeBytes < kb:
		return fmt.Sprintf("%d B", sizeBytes)
	case sizeBytes < mb:
		return fmt.Sprintf("%.1f KB", float64(sizeBytes)/float64(kb))
	case sizeBytes < gb:
		return fmt.Sprintf("%.1f MB", float64(sizeBytes)/float64(mb))
	default:
		return fmt.Sprintf("%.1f GB", float64(sizeBytes)/float64(gb))
	}
}
