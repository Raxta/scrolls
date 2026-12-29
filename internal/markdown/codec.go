package markdown

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"scrolls/internal/domain"
)

// ComputeRevision returns the lowercase hex SHA-256 digest of the exact file bytes.
func ComputeRevision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// NormalizeLF converts CRLF ("\r\n") and bare CR ("\r") line endings to LF ("\n").
func NormalizeLF(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// SplitFrontmatter separates a Markdown document with YAML frontmatter into
// the raw YAML block (without "---" delimiters) and the normalized LF body.
func SplitFrontmatter(data []byte) (frontmatterYAML string, body string, err error) {
	text := NormalizeLF(string(data))
	if !strings.HasPrefix(text, "---\n") {
		return "", "", domain.NewValidationError("frontmatter", "missing_opening_delimiter", "document must start with '---' YAML frontmatter delimiter")
	}

	rest := text[len("---\n"):]
	lines := strings.Split(rest, "\n")
	closeIdx := -1
	for i, line := range lines {
		if line == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx == -1 {
		return "", "", domain.NewValidationError("frontmatter", "missing_closing_delimiter", "unterminated YAML frontmatter: missing closing '---'")
	}

	frontmatterYAML = strings.Join(lines[:closeIdx], "\n")
	if strings.TrimSpace(frontmatterYAML) == "" {
		return "", "", domain.NewValidationError("frontmatter", "empty", "YAML frontmatter must not be empty")
	}

	if closeIdx+1 < len(lines) {
		body = strings.Join(lines[closeIdx+1:], "\n")
		body = strings.TrimLeft(body, "\n")
		body = strings.TrimRight(body, "\n")
	}

	return frontmatterYAML, body, nil
}

// Typed frontmatter structs enforce strict canonical field ordering during YAML marshaling.

type frontmatterTypeProbe struct {
	Type string `yaml:"type"`
}

type projectFrontmatter struct {
	Type          string    `yaml:"type"`
	ID            string    `yaml:"id"`
	Prefix        string    `yaml:"prefix"`
	Title         string    `yaml:"title"`
	Status        string    `yaml:"status"`
	WorkspaceRoot string    `yaml:"workspace_root"`
	CreatedAt     time.Time `yaml:"created_at"`
	UpdatedAt     time.Time `yaml:"updated_at"`
}

type ticketFrontmatter struct {
	Type             string   `yaml:"type"`
	ID               string   `yaml:"id"`
	Project          string   `yaml:"project"`
	Title            string   `yaml:"title"`
	Status           string   `yaml:"status"`
	Priority         string   `yaml:"priority"`
	Assignee         *string  `yaml:"assignee"`
	RequiresEvidence bool     `yaml:"requires_evidence"`
	Labels           []string `yaml:"labels"`
	EpicID           *string  `yaml:"epic_id,omitempty"`
	DependsOn        []string `yaml:"depends_on"`
	RelatedADRs      []string `yaml:"related_adrs"`

	Commits       []domain.TicketCommit       `yaml:"commits,omitempty"`
	Verifications []domain.TicketVerification `yaml:"verifications,omitempty"`

	ExternalSource *string   `yaml:"external_source,omitempty"`
	ExternalID     *string   `yaml:"external_id,omitempty"`
	SourcePath     *string   `yaml:"source_path,omitempty"`
	CreatedAt      time.Time `yaml:"created_at"`
	UpdatedAt      time.Time `yaml:"updated_at"`
}

type epicFrontmatter struct {
	Type           string    `yaml:"type"`
	ID             string    `yaml:"id"`
	Project        string    `yaml:"project"`
	Title          string    `yaml:"title"`
	Status         string    `yaml:"status"`
	DependsOn      []string  `yaml:"depends_on"`
	RelatedDocs    []string  `yaml:"related_docs"`
	RelatedADRs    []string  `yaml:"related_adrs"`
	ExternalSource *string   `yaml:"external_source,omitempty"`
	ExternalID     *string   `yaml:"external_id,omitempty"`
	SourcePath     *string   `yaml:"source_path,omitempty"`
	CreatedAt      time.Time `yaml:"created_at"`
	UpdatedAt      time.Time `yaml:"updated_at"`
}

type adrFrontmatter struct {
	Type           string    `yaml:"type"`
	ID             string    `yaml:"id"`
	Project        string    `yaml:"project"`
	Title          string    `yaml:"title"`
	Status         string    `yaml:"status"`
	Supersedes     *string   `yaml:"supersedes"`
	SupersededBy   *string   `yaml:"superseded_by"`
	ExternalSource *string   `yaml:"external_source,omitempty"`
	ExternalID     *string   `yaml:"external_id,omitempty"`
	SourcePath     *string   `yaml:"source_path,omitempty"`
	CreatedAt      time.Time `yaml:"created_at"`
	UpdatedAt      time.Time `yaml:"updated_at"`
}

type docFrontmatter struct {
	Type           string    `yaml:"type"`
	ID             string    `yaml:"id"`
	Project        string    `yaml:"project"`
	Title          string    `yaml:"title"`
	Status         string    `yaml:"status"`
	Tags           []string  `yaml:"tags"`
	RelatedADRs    []string  `yaml:"related_adrs"`
	ExternalSource *string   `yaml:"external_source,omitempty"`
	ExternalID     *string   `yaml:"external_id,omitempty"`
	SourcePath     *string   `yaml:"source_path,omitempty"`
	CreatedAt      time.Time `yaml:"created_at"`
	UpdatedAt      time.Time `yaml:"updated_at"`
}

// DetectEntityType inspects the YAML frontmatter and returns the declared entity type.
func DetectEntityType(data []byte) (domain.EntityType, error) {
	fmYAML, _, err := SplitFrontmatter(data)
	if err != nil {
		return "", err
	}
	var probe frontmatterTypeProbe
	if err := yaml.Unmarshal([]byte(fmYAML), &probe); err != nil {
		return "", domain.NewValidationError("frontmatter", "invalid_yaml", fmt.Sprintf("invalid YAML frontmatter: %v", err))
	}
	et := domain.EntityType(probe.Type)
	if !et.IsValid() {
		return "", domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unknown frontmatter type %q", probe.Type))
	}
	return et, nil
}

// ParseAny detects the entity type and parses data into *domain.Project, *domain.Ticket,
// *domain.Epic, *domain.ADR, or *domain.Doc.
func ParseAny(data []byte) (domain.EntityType, any, error) {
	et, err := DetectEntityType(data)
	if err != nil {
		return "", nil, err
	}
	switch et {
	case domain.EntityTypeProject:
		e, err := ParseProject(data)
		return et, e, err
	case domain.EntityTypeTicket:
		e, err := ParseTicket(data)
		return et, e, err
	case domain.EntityTypeEpic:
		e, err := ParseEpic(data)
		return et, e, err
	case domain.EntityTypeADR:
		e, err := ParseADR(data)
		return et, e, err
	case domain.EntityTypeDoc:
		e, err := ParseDoc(data)
		return et, e, err
	default:
		return "", nil, domain.NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unsupported entity type %q", et))
	}
}

// ParseProject parses a project.md file into a domain.Project.
func ParseProject(data []byte) (*domain.Project, error) {
	fmYAML, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, err
	}
	var fm projectFrontmatter
	if err := decodeStrictYAML(fmYAML, &fm); err != nil {
		return nil, err
	}
	if fm.Type != string(domain.EntityTypeProject) {
		return nil, domain.NewValidationError("type", "type_mismatch", fmt.Sprintf("expected frontmatter type %q, got %q", domain.EntityTypeProject, fm.Type))
	}
	if err := domain.ValidateProjectSlug(fm.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectPrefix(fm.Prefix); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fm.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "project title must not be empty")
	}
	status := domain.ProjectStatus(fm.Status)
	if !status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid project status %q", fm.Status))
	}
	if err := validateTimestamps(fm.CreatedAt, fm.UpdatedAt); err != nil {
		return nil, err
	}

	return &domain.Project{
		ID:            fm.ID,
		Prefix:        fm.Prefix,
		Title:         fm.Title,
		Status:        status,
		WorkspaceRoot: fm.WorkspaceRoot,
		Body:          body,
		Revision:      ComputeRevision(data),
		CreatedAt:     fm.CreatedAt.UTC(),
		UpdatedAt:     fm.UpdatedAt.UTC(),
	}, nil
}

// FormatProject serializes a domain.Project into canonical LF Markdown with fixed-order YAML frontmatter.
func FormatProject(p *domain.Project) ([]byte, error) {
	if p == nil {
		return nil, domain.NewValidationError("project", "nil", "project must not be nil")
	}
	if err := domain.ValidateProjectSlug(p.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectPrefix(p.Prefix); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "project title must not be empty")
	}
	if !p.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid project status %q", p.Status))
	}
	if err := validateTimestamps(p.CreatedAt, p.UpdatedAt); err != nil {
		return nil, err
	}

	fm := projectFrontmatter{
		Type:          string(domain.EntityTypeProject),
		ID:            p.ID,
		Prefix:        p.Prefix,
		Title:         p.Title,
		Status:        string(p.Status),
		WorkspaceRoot: p.WorkspaceRoot,
		CreatedAt:     p.CreatedAt.UTC(),
		UpdatedAt:     p.UpdatedAt.UTC(),
	}
	return formatDocument(fm, p.Body)
}

// ParseTicket parses a ticket Markdown file into a domain.Ticket, separating description body from ## Worklog.
func ParseTicket(data []byte) (*domain.Ticket, error) {
	fmYAML, fullBody, err := SplitFrontmatter(data)
	if err != nil {
		return nil, err
	}
	var fm ticketFrontmatter
	if err := decodeStrictYAML(fmYAML, &fm); err != nil {
		return nil, err
	}
	if fm.Type != string(domain.EntityTypeTicket) {
		return nil, domain.NewValidationError("type", "type_mismatch", fmt.Sprintf("expected frontmatter type %q, got %q", domain.EntityTypeTicket, fm.Type))
	}
	if err := domain.ValidateTicketID(fm.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(fm.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fm.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ticket title must not be empty")
	}
	status := domain.TicketStatus(fm.Status)
	if !status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ticket status %q", fm.Status))
	}
	priority := domain.TicketPriority(fm.Priority)
	if !priority.IsValid() {
		return nil, domain.NewValidationError("priority", "invalid_priority", fmt.Sprintf("invalid ticket priority %q", fm.Priority))
	}
	if fm.EpicID != nil {
		if err := domain.ValidateEpicID(*fm.EpicID); err != nil {
			return nil, err
		}
	}
	if err := domain.ValidateTicketCommits(fm.Commits); err != nil {
		return nil, err
	}
	if err := domain.ValidateTicketVerifications(fm.Commits, fm.Verifications); err != nil {
		return nil, err
	}
	if err := validateTimestamps(fm.CreatedAt, fm.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(fm.ExternalSource, fm.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(fm.SourcePath)
	if err != nil {
		return nil, err
	}

	desc, worklogRaw, _ := SplitTicketBody(fullBody)
	entries, err := ParseWorklogEntries(worklogRaw)
	if err != nil {
		return nil, err
	}

	return &domain.Ticket{
		ID:               fm.ID,
		Project:          fm.Project,
		Title:            fm.Title,
		Status:           status,
		Priority:         priority,
		Assignee:         cloneStringPtr(fm.Assignee),
		RequiresEvidence: fm.RequiresEvidence,
		Labels:           nonNilSlice(fm.Labels),
		EpicID:           cloneStringPtr(fm.EpicID),
		DependsOn:        nonNilSlice(fm.DependsOn),
		RelatedADRs:      nonNilSlice(fm.RelatedADRs),
		Commits:          fm.Commits,
		Verifications:    fm.Verifications,
		ExternalSource:   extSrc,
		ExternalID:       extID,
		SourcePath:       sourcePath,
		Body:             desc,
		Worklog:          entries,
		Revision:         ComputeRevision(data),
		CreatedAt:        fm.CreatedAt.UTC(),
		UpdatedAt:        fm.UpdatedAt.UTC(),
	}, nil
}

// FormatTicket serializes a domain.Ticket into canonical LF Markdown with fixed-order YAML frontmatter
// and a trailing ## Worklog section.
func FormatTicket(t *domain.Ticket) ([]byte, error) {
	return formatTicket(t, nil)
}

// FormatTicketFields preserves the original description and Worklog, including
// historical text that cannot be represented as structured worklog entries.
func FormatTicketFields(t *domain.Ticket, original []byte) ([]byte, error) {
	_, body, err := SplitFrontmatter(original)
	if err != nil {
		return nil, err
	}
	return formatTicket(t, &body)
}

// FormatTicketWithEntry preserves unstructured Worklog text on a combined
// frontmatter update and append.
func FormatTicketWithEntry(t *domain.Ticket, original []byte, entry domain.WorklogEntry) ([]byte, error) {
	_, body, err := SplitFrontmatter(original)
	if err != nil {
		return nil, err
	}
	body, err = AppendWorklog(body, entry)
	if err != nil {
		return nil, err
	}
	return formatTicket(t, &body)
}

func formatTicket(t *domain.Ticket, originalBody *string) ([]byte, error) {
	if t == nil {
		return nil, domain.NewValidationError("ticket", "nil", "ticket must not be nil")
	}
	if err := domain.ValidateTicketID(t.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(t.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(t.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ticket title must not be empty")
	}
	if !t.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ticket status %q", t.Status))
	}
	if !t.Priority.IsValid() {
		return nil, domain.NewValidationError("priority", "invalid_priority", fmt.Sprintf("invalid ticket priority %q", t.Priority))
	}
	if t.EpicID != nil {
		if err := domain.ValidateEpicID(*t.EpicID); err != nil {
			return nil, err
		}
	}
	if err := domain.ValidateTicketCommits(t.Commits); err != nil {
		return nil, err
	}
	if err := domain.ValidateTicketVerifications(t.Commits, t.Verifications); err != nil {
		return nil, err
	}
	if err := validateTimestamps(t.CreatedAt, t.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(t.ExternalSource, t.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(t.SourcePath)
	if err != nil {
		return nil, err
	}

	var fullBody string
	if originalBody != nil {
		fullBody = *originalBody
	} else {
		fullBody, err = AssembleTicketBody(t.Body, t.Worklog)
		if err != nil {
			return nil, err
		}
	}

	fm := ticketFrontmatter{
		Type:             string(domain.EntityTypeTicket),
		ID:               t.ID,
		Project:          t.Project,
		Title:            t.Title,
		Status:           string(t.Status),
		Priority:         string(t.Priority),
		Assignee:         cloneStringPtr(t.Assignee),
		RequiresEvidence: t.RequiresEvidence,
		Labels:           nonNilSlice(t.Labels),
		EpicID:           cloneStringPtr(t.EpicID),
		DependsOn:        nonNilSlice(t.DependsOn),
		RelatedADRs:      nonNilSlice(t.RelatedADRs),
		Commits:          t.Commits,
		Verifications:    t.Verifications,
		ExternalSource:   extSrc,
		ExternalID:       extID,
		SourcePath:       sourcePath,
		CreatedAt:        t.CreatedAt.UTC(),
		UpdatedAt:        t.UpdatedAt.UTC(),
	}
	return formatDocument(fm, fullBody)
}

func (fm *epicFrontmatter) normalize() error {
	if fm.Type != string(domain.EntityTypeEpic) {
		return domain.NewValidationError("type", "type_mismatch", fmt.Sprintf("expected frontmatter type %q, got %q", domain.EntityTypeEpic, fm.Type))
	}
	if err := domain.ValidateEpicID(fm.ID); err != nil {
		return err
	}
	if err := domain.ValidateProjectSlug(fm.Project); err != nil {
		return err
	}
	if strings.TrimSpace(fm.Title) == "" {
		return domain.NewValidationError("title", "empty", "epic title must not be empty")
	}
	if !domain.EpicStatus(fm.Status).IsValid() {
		return domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid epic status %q", fm.Status))
	}
	if err := validateTimestamps(fm.CreatedAt, fm.UpdatedAt); err != nil {
		return err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(fm.ExternalSource, fm.ExternalID)
	if err != nil {
		return err
	}
	sourcePath, err := NormalizeSourcePath(fm.SourcePath)
	if err != nil {
		return err
	}
	fm.DependsOn = nonNilSlice(fm.DependsOn)
	fm.RelatedDocs = nonNilSlice(fm.RelatedDocs)
	fm.RelatedADRs = nonNilSlice(fm.RelatedADRs)
	fm.ExternalSource, fm.ExternalID = extSrc, extID
	fm.SourcePath = sourcePath
	fm.CreatedAt = fm.CreatedAt.UTC()
	fm.UpdatedAt = fm.UpdatedAt.UTC()
	return nil
}

// ParseEpic reads an epic and computes its revision from the original file bytes.
func ParseEpic(data []byte) (*domain.Epic, error) {
	fmYAML, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, err
	}
	var fm epicFrontmatter
	if err := decodeStrictYAML(fmYAML, &fm); err != nil {
		return nil, err
	}
	if err := fm.normalize(); err != nil {
		return nil, err
	}
	return &domain.Epic{
		ID:             fm.ID,
		Project:        fm.Project,
		Title:          fm.Title,
		Status:         domain.EpicStatus(fm.Status),
		DependsOn:      fm.DependsOn,
		RelatedDocs:    fm.RelatedDocs,
		RelatedADRs:    fm.RelatedADRs,
		ExternalSource: fm.ExternalSource,
		ExternalID:     fm.ExternalID,
		SourcePath:     fm.SourcePath,
		Body:           body,
		Revision:       ComputeRevision(data),
		CreatedAt:      fm.CreatedAt,
		UpdatedAt:      fm.UpdatedAt,
	}, nil
}

// FormatEpic serializes an epic with canonical YAML field order and LF line endings.
func FormatEpic(e *domain.Epic) ([]byte, error) {
	if e == nil {
		return nil, domain.NewValidationError("epic", "nil", "epic must not be nil")
	}
	fm := epicFrontmatter{
		Type:           string(domain.EntityTypeEpic),
		ID:             e.ID,
		Project:        e.Project,
		Title:          e.Title,
		Status:         string(e.Status),
		DependsOn:      e.DependsOn,
		RelatedDocs:    e.RelatedDocs,
		RelatedADRs:    e.RelatedADRs,
		ExternalSource: e.ExternalSource,
		ExternalID:     e.ExternalID,
		SourcePath:     e.SourcePath,
		CreatedAt:      e.CreatedAt,
		UpdatedAt:      e.UpdatedAt,
	}
	if err := fm.normalize(); err != nil {
		return nil, err
	}
	return formatDocument(fm, e.Body)
}

// ParseADR parses an ADR Markdown file into a domain.ADR.
func ParseADR(data []byte) (*domain.ADR, error) {
	fmYAML, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, err
	}
	var fm adrFrontmatter
	if err := decodeStrictYAML(fmYAML, &fm); err != nil {
		return nil, err
	}
	if fm.Type != string(domain.EntityTypeADR) {
		return nil, domain.NewValidationError("type", "type_mismatch", fmt.Sprintf("expected frontmatter type %q, got %q", domain.EntityTypeADR, fm.Type))
	}
	if err := domain.ValidateADRID(fm.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(fm.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fm.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ADR title must not be empty")
	}
	status := domain.ADRStatus(fm.Status)
	if !status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ADR status %q", fm.Status))
	}
	if err := validateTimestamps(fm.CreatedAt, fm.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(fm.ExternalSource, fm.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(fm.SourcePath)
	if err != nil {
		return nil, err
	}

	return &domain.ADR{
		ID:             fm.ID,
		Project:        fm.Project,
		Title:          fm.Title,
		Status:         status,
		Supersedes:     cloneStringPtr(fm.Supersedes),
		SupersededBy:   cloneStringPtr(fm.SupersededBy),
		ExternalSource: extSrc,
		ExternalID:     extID,
		SourcePath:     sourcePath,
		Body:           body,
		Revision:       ComputeRevision(data),
		CreatedAt:      fm.CreatedAt.UTC(),
		UpdatedAt:      fm.UpdatedAt.UTC(),
	}, nil
}

// FormatADR serializes a domain.ADR into canonical LF Markdown with fixed-order YAML frontmatter.
func FormatADR(a *domain.ADR) ([]byte, error) {
	if a == nil {
		return nil, domain.NewValidationError("adr", "nil", "ADR must not be nil")
	}
	if err := domain.ValidateADRID(a.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(a.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ADR title must not be empty")
	}
	if !a.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ADR status %q", a.Status))
	}
	if err := validateTimestamps(a.CreatedAt, a.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(a.ExternalSource, a.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(a.SourcePath)
	if err != nil {
		return nil, err
	}

	fm := adrFrontmatter{
		Type:           string(domain.EntityTypeADR),
		ID:             a.ID,
		Project:        a.Project,
		Title:          a.Title,
		Status:         string(a.Status),
		Supersedes:     cloneStringPtr(a.Supersedes),
		SupersededBy:   cloneStringPtr(a.SupersededBy),
		ExternalSource: extSrc,
		ExternalID:     extID,
		SourcePath:     sourcePath,
		CreatedAt:      a.CreatedAt.UTC(),
		UpdatedAt:      a.UpdatedAt.UTC(),
	}
	return formatDocument(fm, a.Body)
}

// ParseDoc parses a documentation Markdown file into a domain.Doc.
func ParseDoc(data []byte) (*domain.Doc, error) {
	fmYAML, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, err
	}
	var fm docFrontmatter
	if err := decodeStrictYAML(fmYAML, &fm); err != nil {
		return nil, err
	}
	if fm.Type != string(domain.EntityTypeDoc) {
		return nil, domain.NewValidationError("type", "type_mismatch", fmt.Sprintf("expected frontmatter type %q, got %q", domain.EntityTypeDoc, fm.Type))
	}
	if err := domain.ValidateDocID(fm.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(fm.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fm.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "doc title must not be empty")
	}
	status := domain.DocStatus(fm.Status)
	if !status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", fm.Status))
	}
	if err := validateTimestamps(fm.CreatedAt, fm.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(fm.ExternalSource, fm.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(fm.SourcePath)
	if err != nil {
		return nil, err
	}

	return &domain.Doc{
		ID:             fm.ID,
		Project:        fm.Project,
		Title:          fm.Title,
		Status:         status,
		Tags:           nonNilSlice(fm.Tags),
		RelatedADRs:    nonNilSlice(fm.RelatedADRs),
		ExternalSource: extSrc,
		ExternalID:     extID,
		SourcePath:     sourcePath,
		Body:           body,
		Revision:       ComputeRevision(data),
		CreatedAt:      fm.CreatedAt.UTC(),
		UpdatedAt:      fm.UpdatedAt.UTC(),
	}, nil
}

// FormatDoc serializes a domain.Doc into canonical LF Markdown with fixed-order YAML frontmatter.
func FormatDoc(d *domain.Doc) ([]byte, error) {
	if d == nil {
		return nil, domain.NewValidationError("doc", "nil", "doc must not be nil")
	}
	if err := domain.ValidateDocID(d.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(d.Project); err != nil {
		return nil, err
	}
	if strings.TrimSpace(d.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "doc title must not be empty")
	}
	if !d.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", d.Status))
	}
	if err := validateTimestamps(d.CreatedAt, d.UpdatedAt); err != nil {
		return nil, err
	}
	extSrc, extID, err := domain.NormalizeExternalRef(d.ExternalSource, d.ExternalID)
	if err != nil {
		return nil, err
	}
	sourcePath, err := NormalizeSourcePath(d.SourcePath)
	if err != nil {
		return nil, err
	}

	fm := docFrontmatter{
		Type:           string(domain.EntityTypeDoc),
		ID:             d.ID,
		Project:        d.Project,
		Title:          d.Title,
		Status:         string(d.Status),
		Tags:           nonNilSlice(d.Tags),
		RelatedADRs:    nonNilSlice(d.RelatedADRs),
		ExternalSource: extSrc,
		ExternalID:     extID,
		SourcePath:     sourcePath,
		CreatedAt:      d.CreatedAt.UTC(),
		UpdatedAt:      d.UpdatedAt.UTC(),
	}
	return formatDocument(fm, d.Body)
}

func decodeStrictYAML(fmYAML string, dst any) error {
	dec := yaml.NewDecoder(strings.NewReader(fmYAML))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return domain.NewValidationError("frontmatter", "empty", "YAML frontmatter must not be empty")
		}
		return domain.NewValidationError("frontmatter", "invalid_yaml", fmt.Sprintf("invalid YAML frontmatter: %v", err))
	}
	return nil
}

func formatDocument(frontmatter any, body string) ([]byte, error) {
	var yamlBuf bytes.Buffer
	enc := yaml.NewEncoder(&yamlBuf)
	enc.SetIndent(2)
	if err := enc.Encode(frontmatter); err != nil {
		return nil, domain.NewValidationError("frontmatter", "marshal_failed", fmt.Sprintf("failed to marshal YAML frontmatter: %v", err))
	}
	if err := enc.Close(); err != nil {
		return nil, domain.NewValidationError("frontmatter", "marshal_failed", fmt.Sprintf("failed to close YAML encoder: %v", err))
	}

	yamlText := NormalizeLF(yamlBuf.String())
	if !strings.HasSuffix(yamlText, "\n") {
		yamlText += "\n"
	}

	normBody := NormalizeLF(body)
	normBody = strings.TrimLeft(normBody, "\n")
	normBody = strings.TrimRight(normBody, "\n")

	var out bytes.Buffer
	out.WriteString("---\n")
	out.WriteString(yamlText)
	out.WriteString("---\n")
	if normBody != "" {
		out.WriteString("\n")
		out.WriteString(normBody)
		out.WriteString("\n")
	}
	return out.Bytes(), nil
}

func validateTimestamps(createdAt, updatedAt time.Time) error {
	if createdAt.IsZero() {
		return domain.NewValidationError("created_at", "empty", "created_at must not be zero")
	}
	if updatedAt.IsZero() {
		return domain.NewValidationError("updated_at", "empty", "updated_at must not be zero")
	}
	return nil
}

func nonNilSlice(s []string) []string {
	if len(s) == 0 {
		return []string{}
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
