package domain

import "time"

// Role defines the caller identity role in the dual-contour MCP and audit model.
type Role string

const (
	RoleHarness Role = "harness"
	RoleAgent   Role = "agent"
	RoleSystem  Role = "system"
)

// IsValid reports whether r is a known role (harness, agent, or system).
func (r Role) IsValid() bool {
	switch r {
	case RoleHarness, RoleAgent, RoleSystem:
		return true
	default:
		return false
	}
}

// IsActorRole reports whether r is an interactive API caller role (harness or agent).
func (r Role) IsActorRole() bool {
	return r == RoleHarness || r == RoleAgent
}

// EntityType identifies the kind of entity stored in Scrolls.
type EntityType string

const (
	EntityTypeProject  EntityType = "project"
	EntityTypeTicket   EntityType = "ticket"
	EntityTypeEpic     EntityType = "epic"
	EntityTypeADR      EntityType = "adr"
	EntityTypeDoc      EntityType = "doc"
	EntityTypeArtifact EntityType = "artifact"
)

// IsValid reports whether t is a supported EntityType.
func (t EntityType) IsValid() bool {
	switch t {
	case EntityTypeProject, EntityTypeTicket, EntityTypeEpic, EntityTypeADR, EntityTypeDoc, EntityTypeArtifact:
		return true
	default:
		return false
	}
}

// ProjectStatus defines the lifecycle state of a project.
type ProjectStatus string

const (
	ProjectStatusActive   ProjectStatus = "active"
	ProjectStatusPaused   ProjectStatus = "paused"
	ProjectStatusArchived ProjectStatus = "archived"
)

// IsValid reports whether s is a valid ProjectStatus.
func (s ProjectStatus) IsValid() bool {
	switch s {
	case ProjectStatusActive, ProjectStatusPaused, ProjectStatusArchived:
		return true
	default:
		return false
	}
}

// TicketStatus defines the lifecycle state of a ticket.
type TicketStatus string

const (
	TicketStatusBacklog    TicketStatus = "backlog"
	TicketStatusReady      TicketStatus = "ready"
	TicketStatusInProgress TicketStatus = "in_progress"
	TicketStatusReview     TicketStatus = "review"
	TicketStatusBlocked    TicketStatus = "blocked"
	TicketStatusDone       TicketStatus = "done"
	TicketStatusCanceled   TicketStatus = "canceled"
)

// AllTicketStatuses returns all valid TicketStatus values in canonical order.
func AllTicketStatuses() []TicketStatus {
	return []TicketStatus{
		TicketStatusBacklog,
		TicketStatusReady,
		TicketStatusInProgress,
		TicketStatusBlocked,
		TicketStatusReview,
		TicketStatusDone,
		TicketStatusCanceled,
	}
}

// IsValid reports whether s is a valid TicketStatus.
func (s TicketStatus) IsValid() bool {
	switch s {
	case TicketStatusBacklog,
		TicketStatusReady,
		TicketStatusInProgress,
		TicketStatusReview,
		TicketStatusBlocked,
		TicketStatusDone,
		TicketStatusCanceled:
		return true
	default:
		return false
	}
}

// EpicStatus defines the lifecycle state of an epic.
type EpicStatus string

const (
	EpicStatusPlanned  EpicStatus = "planned"
	EpicStatusActive   EpicStatus = "active"
	EpicStatusDone     EpicStatus = "done"
	EpicStatusCanceled EpicStatus = "canceled"
)

func (s EpicStatus) IsValid() bool {
	switch s {
	case EpicStatusPlanned, EpicStatusActive, EpicStatusDone, EpicStatusCanceled:
		return true
	default:
		return false
	}
}

func (s EpicStatus) IsClosed() bool {
	return s == EpicStatusDone || s == EpicStatusCanceled
}

// TicketPriority defines the priority level of a ticket.
type TicketPriority string

const (
	TicketPriorityLow      TicketPriority = "low"
	TicketPriorityMedium   TicketPriority = "medium"
	TicketPriorityHigh     TicketPriority = "high"
	TicketPriorityCritical TicketPriority = "critical"
)

// IsValid reports whether p is a valid TicketPriority.
func (p TicketPriority) IsValid() bool {
	switch p {
	case TicketPriorityLow, TicketPriorityMedium, TicketPriorityHigh, TicketPriorityCritical:
		return true
	default:
		return false
	}
}

// ADRStatus defines the lifecycle state of an Architectural Decision Record.
type ADRStatus string

const (
	ADRStatusProposed   ADRStatus = "proposed"
	ADRStatusAccepted   ADRStatus = "accepted"
	ADRStatusRejected   ADRStatus = "rejected"
	ADRStatusSuperseded ADRStatus = "superseded"
)

// IsValid reports whether s is a valid ADRStatus.
func (s ADRStatus) IsValid() bool {
	switch s {
	case ADRStatusProposed, ADRStatusAccepted, ADRStatusRejected, ADRStatusSuperseded:
		return true
	default:
		return false
	}
}

// IsImmutable reports whether an ADR in status s is frozen against content edits.
func (s ADRStatus) IsImmutable() bool {
	switch s {
	case ADRStatusAccepted, ADRStatusRejected, ADRStatusSuperseded:
		return true
	default:
		return false
	}
}

// DocStatus defines the lifecycle state of a documentation page.
type DocStatus string

const (
	DocStatusDraft      DocStatus = "draft"
	DocStatusActive     DocStatus = "active"
	DocStatusDeprecated DocStatus = "deprecated"
)

// IsValid reports whether s is a valid DocStatus.
func (s DocStatus) IsValid() bool {
	switch s {
	case DocStatusDraft, DocStatusActive, DocStatusDeprecated:
		return true
	default:
		return false
	}
}

// ArtifactKind classifies an attached ticket artifact/evidence file.
type ArtifactKind string

const (
	ArtifactKindScreenshot ArtifactKind = "screenshot"
	ArtifactKindScript     ArtifactKind = "script"
	ArtifactKindLog        ArtifactKind = "log"
	ArtifactKindReport     ArtifactKind = "report"
	ArtifactKindArchive    ArtifactKind = "archive"
	ArtifactKindOther      ArtifactKind = "other"
)

// IsValid reports whether k is a valid ArtifactKind.
func (k ArtifactKind) IsValid() bool {
	switch k {
	case ArtifactKindScreenshot,
		ArtifactKindScript,
		ArtifactKindLog,
		ArtifactKindReport,
		ArtifactKindArchive,
		ArtifactKindOther:
		return true
	default:
		return false
	}
}

// LinkType classifies a directed edge in the entity knowledge graph.
type LinkType string

const (
	LinkTypeDependsOn     LinkType = "depends_on"
	LinkTypeBelongsToEpic LinkType = "belongs_to_epic"
	LinkTypeRelatedDoc    LinkType = "related_doc"
	LinkTypeRelatedADR    LinkType = "related_adr"
	LinkTypeSupersedes    LinkType = "supersedes"
	LinkTypeMentions      LinkType = "mentions"
)

// IsValid reports whether lt is a valid LinkType.
func (lt LinkType) IsValid() bool {
	switch lt {
	case LinkTypeDependsOn, LinkTypeBelongsToEpic, LinkTypeRelatedDoc, LinkTypeRelatedADR, LinkTypeSupersedes, LinkTypeMentions:
		return true
	default:
		return false
	}
}

// Project represents a tracked Scrolls project (project.md).
type Project struct {
	ID            string        `json:"id"`
	Prefix        string        `json:"prefix"`
	Title         string        `json:"title"`
	Status        ProjectStatus `json:"status"`
	WorkspaceRoot string        `json:"workspace_root"`
	Body          string        `json:"body"`
	Revision      string        `json:"revision"`
	CreatedAt     time.Time     `json:"created_at"`
	UpdatedAt     time.Time     `json:"updated_at"`
}

// UID returns the canonical EntityUID for the project.
func (p Project) UID() EntityUID {
	return EntityUID{
		Project: p.ID,
		Type:    EntityTypeProject,
		LocalID: p.ID,
	}
}

// Ticket represents an executable task/issue within a project (tickets/<PREFIX>-<SEQ>.md).
type Ticket struct {
	ID               string         `json:"id"`
	Project          string         `json:"project"`
	Title            string         `json:"title"`
	Status           TicketStatus   `json:"status"`
	Priority         TicketPriority `json:"priority"`
	Assignee         *string        `json:"assignee"`
	RequiresEvidence bool           `json:"requires_evidence"`
	Labels           []string       `json:"labels"`
	EpicID           *string        `json:"epic_id,omitempty"`
	DependsOn        []string       `json:"depends_on"`
	RelatedADRs      []string       `json:"related_adrs"`

	Commits       []TicketCommit       `json:"commits,omitempty"`
	Verifications []TicketVerification `json:"verifications,omitempty"`

	ExternalSource *string        `json:"external_source,omitempty"`
	ExternalID     *string        `json:"external_id,omitempty"`
	SourcePath     *string        `json:"source_path,omitempty"`
	Body           string         `json:"body"`
	Worklog        []WorklogEntry `json:"worklog"`
	Revision       string         `json:"revision"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

// UID returns the canonical EntityUID for the ticket.
func (t Ticket) UID() EntityUID {
	return EntityUID{
		Project: t.Project,
		Type:    EntityTypeTicket,
		LocalID: t.ID,
	}
}

// Epic groups tickets through Ticket.EpicID. Membership is never stored twice.
type Epic struct {
	ID             string     `json:"id"`
	Project        string     `json:"project"`
	Title          string     `json:"title"`
	Status         EpicStatus `json:"status"`
	DependsOn      []string   `json:"depends_on"`
	RelatedDocs    []string   `json:"related_docs"`
	RelatedADRs    []string   `json:"related_adrs"`
	ExternalSource *string    `json:"external_source,omitempty"`
	ExternalID     *string    `json:"external_id,omitempty"`
	SourcePath     *string    `json:"source_path,omitempty"`
	Body           string     `json:"body"`
	Revision       string     `json:"revision"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func (e Epic) UID() EntityUID {
	return EntityUID{Project: e.Project, Type: EntityTypeEpic, LocalID: e.ID}
}

// ADR represents an Architectural Decision Record (adr/ADR-<SEQ>.md).
type ADR struct {
	ID             string    `json:"id"`
	Project        string    `json:"project"`
	Title          string    `json:"title"`
	Status         ADRStatus `json:"status"`
	Supersedes     *string   `json:"supersedes"`
	SupersededBy   *string   `json:"superseded_by"`
	ExternalSource *string   `json:"external_source,omitempty"`
	ExternalID     *string   `json:"external_id,omitempty"`
	SourcePath     *string   `json:"source_path,omitempty"`
	Body           string    `json:"body"`
	Revision       string    `json:"revision"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// UID returns the canonical EntityUID for the ADR.
func (a ADR) UID() EntityUID {
	return EntityUID{
		Project: a.Project,
		Type:    EntityTypeADR,
		LocalID: a.ID,
	}
}

// Doc represents a Markdown documentation page (docs/<slug>.md).
type Doc struct {
	ID             string    `json:"id"`
	Project        string    `json:"project"`
	Title          string    `json:"title"`
	Status         DocStatus `json:"status"`
	Tags           []string  `json:"tags"`
	RelatedADRs    []string  `json:"related_adrs"`
	ExternalSource *string   `json:"external_source,omitempty"`
	ExternalID     *string   `json:"external_id,omitempty"`
	SourcePath     *string   `json:"source_path,omitempty"`
	Body           string    `json:"body"`
	Revision       string    `json:"revision"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// UID returns the canonical EntityUID for the document.
func (d Doc) UID() EntityUID {
	return EntityUID{
		Project: d.Project,
		Type:    EntityTypeDoc,
		LocalID: d.ID,
	}
}

// WorklogEntry represents a single append-only progress entry in a ticket's "## Worklog" section.
type WorklogEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	Actor       string    `json:"actor"`
	RunID       string    `json:"run_id"`
	Body        string    `json:"body"`
	ArtifactIDs []string  `json:"artifact_ids,omitempty"`
}

// ArtifactMeta holds metadata for a collected entity artifact stored under _artifacts/.
// For non-ticket entities (docs and ADRs), EntityUID and TicketUID both carry the owning
// canonical entity UID so existing callers and SQLite queries remain backward-compatible.
type ArtifactMeta struct {
	ArtifactID string       `json:"artifact_id"`
	EntityUID  string       `json:"entity_uid,omitempty"`
	TicketUID  string       `json:"ticket_uid"`
	ProjectID  string       `json:"project_id"`
	TicketID   string       `json:"ticket_id"`
	Filename   string       `json:"filename"`
	RelSource  string       `json:"rel_source"`
	Kind       ArtifactKind `json:"kind"`
	MimeType   string       `json:"mime_type"`
	SizeBytes  int64        `json:"size_bytes"`
	SHA256     string       `json:"sha256"`
	BlobPath   string       `json:"blob_path"`
	// Rebinding changes the manifest owner and leaves the blob in its original directory.
	BlobOwnerUID string    `json:"blob_owner_uid,omitempty"`
	Caption      string    `json:"caption"`
	Actor        string    `json:"actor"`
	RunID        string    `json:"run_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// UID identifies the artifact independently of its current owner.
func (a ArtifactMeta) UID() EntityUID {
	return EntityUID{Project: a.ProjectID, Type: EntityTypeArtifact, LocalID: a.ArtifactID}
}

// CanonicalEntityUID returns the owning entity's canonical UID, falling back to TicketUID
// for manifests written prior to generalized entity artifact support.
func (a ArtifactMeta) CanonicalEntityUID() string {
	if a.EntityUID != "" {
		return a.EntityUID
	}
	return a.TicketUID
}

// EntityLink represents a directed relation between two entities in the index graph.
type EntityLink struct {
	SourceUID string   `json:"source_uid"`
	TargetUID string   `json:"target_uid"`
	LinkType  LinkType `json:"link_type"`
}

// AuditEvent represents an append-only audit log entry persisted in _audit/events.jsonl and SQLite.
type AuditEvent struct {
	ID        int64          `json:"id"`
	Timestamp time.Time      `json:"timestamp"`
	Actor     string         `json:"actor"`
	Role      Role           `json:"role"`
	RunID     string         `json:"run_id"`
	Action    string         `json:"action"`
	EntityUID string         `json:"entity_uid"`
	PrevRev   string         `json:"prev_rev,omitempty"`
	NewRev    string         `json:"new_rev,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}
