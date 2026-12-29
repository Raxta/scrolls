package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/storage/sqlite"
)

type ListBrokenLinksRequest struct {
	sqlite.BrokenLinkFilter
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type DiagnosticPage struct {
	Total         int                      `json:"total"`
	Occurrences   int                      `json:"occurrences"`
	Sources       int                      `json:"sources"`
	UniqueTargets int                      `json:"unique_targets"`
	Errors        int                      `json:"errors"`
	Warnings      int                      `json:"warnings"`
	Info          int                      `json:"info"`
	Issues        []sqlite.ValidationIssue `json:"issues"`
	Truncated     bool                     `json:"truncated"`
	NextCursor    string                   `json:"next_cursor,omitempty"`
}

type diagnostics struct {
	DiagnosticPage
	limit            int
	cursor           string
	sources, targets map[string]bool
}

func newDiagnostics(limit int, cursor string) (*diagnostics, error) {
	if limit < 0 || limit > 1000 {
		return nil, domain.NewValidationError("limit", "out_of_range", "limit must be between 1 and 1000")
	}
	if limit == 0 {
		limit = 100
	}
	page := &diagnostics{limit: limit, sources: make(map[string]bool), targets: make(map[string]bool)}
	page.Issues = []sqlite.ValidationIssue{}
	if cursor != "" {
		key, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(key) != sha256.Size {
			return nil, invalidCursor()
		}
		page.cursor = cursor
	}
	return page, nil
}

func invalidCursor() error {
	return domain.NewValidationError("cursor", "invalid_cursor", "cursor does not match a diagnostic in this selection")
}

// Identify the last issue instead of counting skipped rows. Removing earlier
// issues must not make the next page omit a still-unresolved link.
func issueCursor(issue sqlite.ValidationIssue) string {
	key := issue.SourceUID + "\x00" + strconv.Itoa(issue.Ordinal)
	if issue.SourceUID == "" {
		key = strings.Join([]string{issue.Category, issue.FilePath, issue.Code, issue.Message}, "\x00")
	}
	sum := sha256.Sum256([]byte(key))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (p *diagnostics) add(issue sqlite.ValidationIssue) {
	if issue.SourceUID != "" {
		p.Occurrences++
		p.sources[issue.SourceUID] = true
		key := issue.TargetUID
		if key == "" {
			key = issue.CanonicalURI
		}
		if key == "" {
			// Paths are local to a project. Use the normalized destination, not the
			// Markdown label or spelling, when counting unresolved links.
			project, _, _ := strings.Cut(issue.SourceUID, ":")
			key = project + "\x00" + issue.LookupKey
		}
		p.targets[key] = true
	}
	switch issue.Severity {
	case "info":
		p.Info++
	case "warning":
		p.Warnings++
	default:
		p.Errors++
	}
	p.Total++
	if p.cursor != "" {
		if issueCursor(issue) == p.cursor {
			p.cursor = ""
		}
		return
	}
	if len(p.Issues) < p.limit {
		p.Issues = append(p.Issues, issue)
	} else {
		p.Truncated = true
	}
}

func (p *diagnostics) result() (*DiagnosticPage, error) {
	if p.cursor != "" {
		return nil, invalidCursor()
	}
	p.Sources = len(p.sources)
	p.UniqueTargets = len(p.targets)
	if p.Truncated {
		p.NextCursor = issueCursor(p.Issues[len(p.Issues)-1])
	}
	return &p.DiagnosticPage, nil
}

func (s *AppService) ListBrokenLinks(ctx context.Context, req ListBrokenLinksRequest) (*DiagnosticPage, error) {
	finish, err := s.indexer.BeginDocRead()
	if err != nil {
		return nil, err
	}
	defer finish()
	if req.ProjectID != "" {
		if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
			return nil, err
		}
	}
	if req.SourceUID != "" {
		uid, err := domain.ParseEntityUID(req.SourceUID)
		if err != nil {
			return nil, err
		}
		if req.ProjectID != "" && req.ProjectID != uid.Project {
			return nil, domain.NewValidationError("source_uid", "wrong_project", "source must belong to the selected project")
		}
	}
	if req.Severity != "" && req.Severity != "error" && req.Severity != "warning" && req.Severity != "info" {
		return nil, domain.NewValidationError("severity", "invalid_severity", "expected error, warning or info")
	}
	page, err := newDiagnostics(req.Limit, req.Cursor)
	if err != nil {
		return nil, err
	}
	if err := s.db.VisitLinkIssues(ctx, req.BrokenLinkFilter, page.add); err != nil {
		return nil, err
	}
	return page.result()
}

func disabled(flag *bool) bool { return flag != nil && !*flag }

func (req ValidateProjectRequest) include(issue sqlite.ValidationIssue) bool {
	if disabled(req.CheckLinks) && (issue.SourceUID != "" || issue.Category == "alias" || issue.Category == "dependency_cycle" || issue.Category == "adr_symmetry") {
		return false
	}
	if !disabled(req.CheckArtifactLinks) && !disabled(req.CheckCrossProjectLinks) {
		return true
	}
	project, _, _ := strings.Cut(issue.UID, ":")
	if project == "" {
		parts := strings.Split(issue.FilePath, "/")
		if len(parts) > 1 {
			project = parts[1]
		}
	}
	artifact := issue.Category == "artifact" || issue.LinkKind == "artifact" || issue.LinkKind == "markdown_image"
	cross := false
	for _, target := range append([]string{issue.TargetUID, issue.CanonicalURI}, issue.Candidates...) {
		if target == "" {
			continue
		}
		if strings.HasPrefix(target, "scrolls://projects/") {
			dest, _, _ := strings.Cut(strings.TrimPrefix(target, "scrolls://projects/"), "/")
			cross = cross || dest != project
		} else if uid, err := domain.ParseEntityUID(target); err == nil {
			artifact = artifact || uid.Type == domain.EntityTypeArtifact
			cross = cross || uid.Project != project
		}
	}
	if len(issue.Cycle) > 0 {
		first, _, _ := strings.Cut(issue.Cycle[0], ":")
		for _, uid := range issue.Cycle {
			if !strings.HasPrefix(uid, first+":") {
				cross = true
				break
			}
		}
	}
	return !(disabled(req.CheckArtifactLinks) && artifact || disabled(req.CheckCrossProjectLinks) && cross)
}
