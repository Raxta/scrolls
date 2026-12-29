package domain

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	projectSlugRe   = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	projectPrefixRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*$`)
	ticketIDRe      = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	epicIDRe        = regexp.MustCompile(`^EPIC-[0-9]+$`)
	adrIDRe         = regexp.MustCompile(`^ADR-[0-9]+$`)
	docSegmentRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	artifactIDRe    = regexp.MustCompile(`^art_[a-zA-Z0-9_-]+$`)
)

// EntityUID uniquely identifies any Scrolls entity in the form "<project>:<type>:<local_id>".
// For documents, local_id may contain nested slash-separated paths such as "docs/a/b".
type EntityUID struct {
	Project string
	Type    EntityType
	LocalID string
}

// NewEntityUID constructs and validates an EntityUID.
func NewEntityUID(project string, entityType EntityType, localID string) (EntityUID, error) {
	if err := ValidateProjectSlug(project); err != nil {
		return EntityUID{}, err
	}
	if !entityType.IsValid() {
		return EntityUID{}, NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unknown entity type %q", entityType))
	}
	if err := validateLocalID(project, entityType, localID); err != nil {
		return EntityUID{}, err
	}
	return EntityUID{
		Project: project,
		Type:    entityType,
		LocalID: localID,
	}, nil
}

// ParseEntityUID parses and validates a canonical EntityUID string ("<project>:<type>:<local_id>").
func ParseEntityUID(raw string) (EntityUID, error) {
	if raw == "" {
		return EntityUID{}, NewValidationError("uid", "empty", "entity UID must not be empty")
	}
	if strings.TrimSpace(raw) != raw {
		return EntityUID{}, NewValidationError("uid", "whitespace", "entity UID must not contain leading or trailing whitespace")
	}

	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 {
		return EntityUID{}, NewValidationError("uid", "invalid_format", fmt.Sprintf("entity UID %q must have format <project>:<type>:<local_id>", raw))
	}

	project, typStr, localID := parts[0], parts[1], parts[2]
	if strings.Contains(localID, ":") {
		return EntityUID{}, NewValidationError("uid", "invalid_local_id", fmt.Sprintf("local_id %q must not contain ':'", localID))
	}

	return NewEntityUID(project, EntityType(typStr), localID)
}

// String formats the EntityUID as "<project>:<type>:<local_id>".
func (u EntityUID) String() string {
	if u.IsZero() {
		return ""
	}
	return u.Project + ":" + string(u.Type) + ":" + u.LocalID
}

// IsZero reports whether the EntityUID is uninitialized.
func (u EntityUID) IsZero() bool {
	return u.Project == "" && u.Type == "" && u.LocalID == ""
}

// MarshalText implements encoding.TextMarshaler.
func (u EntityUID) MarshalText() ([]byte, error) {
	if u.IsZero() {
		return nil, NewValidationError("uid", "empty", "cannot marshal empty entity UID")
	}
	return []byte(u.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (u *EntityUID) UnmarshalText(text []byte) error {
	parsed, err := ParseEntityUID(string(text))
	if err != nil {
		return err
	}
	*u = parsed
	return nil
}

// ValidateProjectSlug validates a lowercase hyphen-separated project slug (e.g. "scrolls", "payments-core").
func ValidateProjectSlug(slug string) error {
	if slug == "" {
		return NewValidationError("project", "empty", "project slug must not be empty")
	}
	if !projectSlugRe.MatchString(slug) {
		return NewValidationError("project", "invalid_slug", fmt.Sprintf("invalid project slug %q: must match lowercase alphanumeric hyphen-separated format", slug))
	}
	return nil
}

// ValidateProjectPrefix validates an uppercase ticket prefix (e.g. "SCROLLS").
func ValidateProjectPrefix(prefix string) error {
	if prefix == "" {
		return NewValidationError("prefix", "empty", "project prefix must not be empty")
	}
	if !projectPrefixRe.MatchString(prefix) {
		return NewValidationError("prefix", "invalid_prefix", fmt.Sprintf("invalid project prefix %q: must start with A-Z and contain only A-Z, 0-9", prefix))
	}
	return nil
}

// ValidateTicketID validates a ticket local ID such as "SCROLLS-001".
func ValidateTicketID(id string) error {
	if id == "" {
		return NewValidationError("local_id", "empty", "ticket ID must not be empty")
	}
	if !ticketIDRe.MatchString(id) {
		return NewValidationError("local_id", "invalid_ticket_id", fmt.Sprintf("invalid ticket ID %q: expected <PREFIX>-<SEQ>", id))
	}
	return nil
}

// ValidateEpicID validates an epic local ID independently of the project's ticket prefix.
func ValidateEpicID(id string) error {
	if id == "" {
		return NewValidationError("local_id", "empty", "epic ID must not be empty")
	}
	if !epicIDRe.MatchString(id) {
		return NewValidationError("local_id", "invalid_epic_id", fmt.Sprintf("invalid epic ID %q: expected EPIC-<SEQ>", id))
	}
	return nil
}

// ValidateADRID validates an ADR local ID such as "ADR-001".
func ValidateADRID(id string) error {
	if id == "" {
		return NewValidationError("local_id", "empty", "ADR ID must not be empty")
	}
	if !adrIDRe.MatchString(id) {
		return NewValidationError("local_id", "invalid_adr_id", fmt.Sprintf("invalid ADR ID %q: expected ADR-<SEQ>", id))
	}
	return nil
}

// ValidateDocID validates a document local ID such as "docs/architecture" or "docs/a/b".
// It rejects path traversal, backslashes, empty segments, trailing slashes, and ".md" suffixes.
func ValidateDocID(id string) error {
	if id == "" {
		return NewValidationError("local_id", "empty", "doc ID must not be empty")
	}
	if strings.Contains(id, "\\") {
		return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: backslashes are not allowed", id))
	}
	if strings.HasSuffix(id, ".md") {
		return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: must not include .md extension", id))
	}
	if !strings.HasPrefix(id, "docs/") {
		return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: must start with \"docs/\"", id))
	}

	rest := strings.TrimPrefix(id, "docs/")
	if rest == "" {
		return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: missing document path after \"docs/\"", id))
	}

	segments := strings.Split(rest, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: contains empty or traversal path segment", id))
		}
		if !docSegmentRe.MatchString(seg) {
			return NewValidationError("local_id", "invalid_doc_id", fmt.Sprintf("invalid doc ID %q: segment %q must contain only lowercase letters, digits, '-' or '_'", id, seg))
		}
	}
	return nil
}

// ValidateArtifactID validates an artifact identifier such as "art_20261225_9a1f".
func ValidateArtifactID(id string) error {
	if id == "" {
		return NewValidationError("artifact_id", "empty", "artifact ID must not be empty")
	}
	if !artifactIDRe.MatchString(id) {
		return NewValidationError("artifact_id", "invalid_artifact_id", fmt.Sprintf("invalid artifact ID %q: must start with \"art_\"", id))
	}
	return nil
}

// NormalizeExternalRef trims and validates an optional (external_source, external_id) pair.
// Either both fields must be empty/nil (returning nil, nil, nil), or both must be non-empty
// single-line strings without ASCII control characters.
func NormalizeExternalRef(source, id *string) (*string, *string, error) {
	var srcStr, idStr string
	if source != nil {
		srcStr = strings.TrimSpace(*source)
	}
	if id != nil {
		idStr = strings.TrimSpace(*id)
	}
	if srcStr == "" && idStr == "" {
		return nil, nil, nil
	}
	if srcStr == "" {
		return nil, nil, NewValidationError("external_source", "empty", "external_source is required when external_id is provided")
	}
	if idStr == "" {
		return nil, nil, NewValidationError("external_id", "empty", "external_id is required when external_source is provided")
	}
	if hasControlChars(srcStr) {
		return nil, nil, NewValidationError("external_source", "invalid_format", "external_source must not contain control characters or newlines")
	}
	if hasControlChars(idStr) {
		return nil, nil, NewValidationError("external_id", "invalid_format", "external_id must not contain control characters or newlines")
	}
	return &srcStr, &idStr, nil
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validateLocalID(project string, entityType EntityType, localID string) error {
	switch entityType {
	case EntityTypeProject:
		if err := ValidateProjectSlug(localID); err != nil {
			return NewValidationError("local_id", "invalid_project_local_id", err.Error())
		}
		if localID != project {
			return NewValidationError("local_id", "project_id_mismatch", fmt.Sprintf("project entity local_id %q must match project slug %q", localID, project))
		}
		return nil
	case EntityTypeTicket:
		return ValidateTicketID(localID)
	case EntityTypeEpic:
		return ValidateEpicID(localID)
	case EntityTypeADR:
		return ValidateADRID(localID)
	case EntityTypeDoc:
		return ValidateDocID(localID)
	case EntityTypeArtifact:
		return ValidateArtifactID(localID)
	default:
		return NewValidationError("type", "invalid_entity_type", fmt.Sprintf("unknown entity type %q", entityType))
	}
}
