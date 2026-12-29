package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// WorklogEntryInput defines a historical or initial worklog entry supplied during ticket creation or batch import.
type WorklogEntryInput struct {
	Timestamp *time.Time `json:"timestamp,omitempty"`
	Actor     string     `json:"actor,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	Body      string     `json:"body"`
}

// CreateTicketRequest defines the inputs for creating a new ticket in a project.
type CreateTicketRequest struct {
	Caller           Caller                `json:"caller"`
	ProjectID        string                `json:"project_id"`
	Title            string                `json:"title"`
	Status           domain.TicketStatus   `json:"status,omitempty"`
	Priority         domain.TicketPriority `json:"priority,omitempty"`
	Assignee         *string               `json:"assignee,omitempty"`
	RequiresEvidence bool                  `json:"requires_evidence,omitempty"`
	Labels           []string              `json:"labels,omitempty"`
	EpicID           *string               `json:"epic_id,omitempty"`
	EpicIDSet        bool                  `json:"-"` // Also true for an explicit JSON null.
	DependsOn        []string              `json:"depends_on,omitempty"`
	RelatedADRs      []string              `json:"related_adrs,omitempty"`
	ExternalSource   *string               `json:"external_source,omitempty"`
	ExternalID       *string               `json:"external_id,omitempty"`
	Body             string                `json:"body,omitempty"`
	Worklog          []WorklogEntryInput   `json:"worklog,omitempty"`
	CreatedAt        *time.Time            `json:"created_at,omitempty"`
	UpdatedAt        *time.Time            `json:"updated_at,omitempty"`
	DryRun           bool                  `json:"dry_run,omitempty"`
}

// UpdateTicketStatusRequest defines the inputs for transitioning a ticket's status.
type UpdateTicketStatusRequest struct {
	Caller           Caller              `json:"caller"`
	ProjectID        string              `json:"project_id"`
	TicketID         string              `json:"ticket_id"`
	Status           domain.TicketStatus `json:"status"`
	ExpectedRevision string              `json:"expected_revision"`
	DryRun           bool                `json:"dry_run,omitempty"`
}

// AppendTicketWorklogRequest defines the inputs for appending a progress entry to ## Worklog.
type AppendTicketWorklogRequest struct {
	Caller           Caller     `json:"caller"`
	ProjectID        string     `json:"project_id"`
	TicketID         string     `json:"ticket_id"`
	Body             string     `json:"body"`
	ExpectedRevision string     `json:"expected_revision"`
	Timestamp        *time.Time `json:"timestamp,omitempty"`
	EntryActor       string     `json:"entry_actor,omitempty"`
	DryRun           bool       `json:"dry_run,omitempty"`
}

// UpdateTicketFieldsRequest defines the inputs for patching a ticket's metadata fields (harness only).
// Nil pointer fields are left unchanged; an empty string Assignee clears the assignee to null,
// and passing empty strings for both ExternalSource and ExternalID clears the external reference.
type UpdateTicketFieldsRequest struct {
	Caller           Caller                 `json:"caller"`
	ProjectID        string                 `json:"project_id"`
	TicketID         string                 `json:"ticket_id"`
	ExpectedRevision string                 `json:"expected_revision"`
	Title            *string                `json:"title,omitempty"`
	Priority         *domain.TicketPriority `json:"priority,omitempty"`
	Assignee         *string                `json:"assignee,omitempty"`
	RequiresEvidence *bool                  `json:"requires_evidence,omitempty"`
	Labels           *[]string              `json:"labels,omitempty"`
	EpicID           *string                `json:"epic_id,omitempty"`
	EpicIDSet        bool                   `json:"-"` // Set with nil EpicID to remove membership.
	DependsOn        *[]string              `json:"depends_on,omitempty"`
	RelatedADRs      *[]string              `json:"related_adrs,omitempty"`
	ExternalSource   *string                `json:"external_source,omitempty"`
	ExternalID       *string                `json:"external_id,omitempty"`
	DryRun           bool                   `json:"dry_run,omitempty"`
}

// UpdateTicketBodyRequest defines the inputs for replacing a ticket's description body
// while preserving its ## Worklog section intact (harness only).
type UpdateTicketBodyRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	TicketID         string `json:"ticket_id"`
	Body             string `json:"body"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// CreateTicket allocates the next ticket SEQ under the project mutex, validates policies and
// references, writes the ticket atomically, updates SQLite (with dirty fallback), and emits audit + SSE.
func (s *AppService) CreateTicket(ctx context.Context, req CreateTicketRequest) (*domain.Ticket, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCreateTicket); err != nil {
		return nil, err
	}
	if req.EpicID != nil || req.EpicIDSet {
		if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionAssignTicketsEpic); err != nil {
			return nil, err
		}
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "empty", "ticket title must not be empty")
	}

	status := req.Status
	if status == "" {
		status = domain.TicketStatusBacklog
	}
	if err := domain.ValidateTicketCreateStatus(req.Caller.Role, status); err != nil {
		return nil, err
	}

	priority := req.Priority
	if priority == "" {
		priority = domain.TicketPriorityMedium
	}
	if !priority.IsValid() {
		return nil, domain.NewValidationError("priority", "invalid_priority", fmt.Sprintf("invalid ticket priority %q", priority))
	}

	extSrc, extID, err := domain.NormalizeExternalRef(req.ExternalSource, req.ExternalID)
	if err != nil {
		return nil, err
	}

	auditNow := s.now()
	createdAt, updatedAt, err := resolveCreateTimestamps(req.Caller.Role, auditNow, req.CreatedAt, req.UpdatedAt)
	if err != nil {
		return nil, err
	}

	initialWorklog, err := buildInitialWorklog(req.Caller, createdAt, req.Worklog)
	if err != nil {
		return nil, err
	}

	// Validate description body early so we do not consume a SEQ number on invalid body.
	if _, err := markdown.AssembleTicketBody(req.Body, initialWorklog); err != nil {
		return nil, err
	}

	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionCreateTicket); err != nil {
		return nil, err
	}

	// Idempotent deduplication by (project, type=ticket, external_source, external_id).
	if extSrc != nil && extID != nil {
		_, existingLocalID, err := s.db.FindEntityByExternalRef(ctx, req.ProjectID, domain.EntityTypeTicket, *extSrc, *extID)
		if err != nil {
			return nil, err
		}
		if existingLocalID != "" {
			if existing, _, readErr := s.repo.ReadTicket(req.ProjectID, existingLocalID); readErr == nil {
				return existing, nil
			}
		}
	}

	if req.EpicID != nil {
		req.EpicID, err = s.ticketEpicChange(req.Caller, req.ProjectID, nil, req.EpicID, make(map[string]domain.EpicStatus))
		if err != nil {
			return nil, err
		}
	}
	dependsOn, _, err := s.validateTicketRefs(req.ProjectID, req.DependsOn)
	if err != nil {
		return nil, err
	}
	relatedADRs, err := s.validateADRRefs(req.ProjectID, req.RelatedADRs)
	if err != nil {
		return nil, err
	}

	var assignee *string
	if req.Assignee != nil {
		trimmed := strings.TrimSpace(*req.Assignee)
		if trimmed != "" {
			assignee = &trimmed
		}
	}

	if req.DryRun {
		previewID := fsrepo.FormatTicketID(proj.Prefix, s.repo.CurrentTicketSeq(req.ProjectID)+1)
		previewTicket := &domain.Ticket{
			ID:               previewID,
			Project:          req.ProjectID,
			Title:            title,
			Status:           status,
			Priority:         priority,
			Assignee:         assignee,
			RequiresEvidence: req.RequiresEvidence,
			Labels:           dedupStrings(req.Labels),
			EpicID:           req.EpicID,
			DependsOn:        dependsOn,
			RelatedADRs:      relatedADRs,
			ExternalSource:   extSrc,
			ExternalID:       extID,
			Body:             req.Body,
			Worklog:          initialWorklog,
			CreatedAt:        createdAt,
			UpdatedAt:        updatedAt,
		}
		raw, err := markdown.FormatTicket(previewTicket)
		if err != nil {
			return nil, err
		}
		previewTicket.Revision = markdown.ComputeRevision(raw)
		return previewTicket, nil
	}

	ticketID, err := s.repo.NextTicketID(req.ProjectID, proj.Prefix)
	if err != nil {
		return nil, err
	}

	ticket := &domain.Ticket{
		ID:               ticketID,
		Project:          req.ProjectID,
		Title:            title,
		Status:           status,
		Priority:         priority,
		Assignee:         assignee,
		RequiresEvidence: req.RequiresEvidence,
		Labels:           dedupStrings(req.Labels),
		EpicID:           req.EpicID,
		DependsOn:        dependsOn,
		RelatedADRs:      relatedADRs,
		ExternalSource:   extSrc,
		ExternalID:       extID,
		Body:             req.Body,
		Worklog:          initialWorklog,
		CreatedAt:        createdAt,
		UpdatedAt:        updatedAt,
	}

	newRev, writtenRel, err := s.repo.WriteTicket(ticket)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return ticket, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ticket saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	auditDetails := map[string]any{
		"status":            string(ticket.Status),
		"priority":          string(ticket.Priority),
		"requires_evidence": ticket.RequiresEvidence,
	}
	if extSrc != nil && extID != nil {
		auditDetails["external_source"] = *extSrc
		auditDetails["external_id"] = *extID
	}
	if ticket.EpicID != nil {
		auditDetails["epic_id"] = *ticket.EpicID
	}

	uidStr := ticket.UID().String()
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: auditNow,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "ticket.create",
		EntityUID: uidStr,
		NewRev:    newRev,
		Details:   auditDetails,
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityCreated,
		Timestamp: auditNow,
		Project:   ticket.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeTicket),
			"revision":    newRev,
			"action":      "ticket.create",
			"status":      string(ticket.Status),
		},
	})

	if indexErr != nil {
		return ticket, indexErr
	}
	return ticket, nil
}

// UpdateTicketStatus validates revision, project lock, FSM transitions, dependency completion,
// worklog presence, and requires_evidence artifacts before updating the ticket's status.
func (s *AppService) UpdateTicketStatus(ctx context.Context, req UpdateTicketStatusRequest) (*domain.Ticket, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateTicketStatus); err != nil {
		return nil, err
	}
	if !req.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ticket status %q", req.Status))
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	// Closing the epic must see either the old ticket status or the new one.
	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionUpdateTicketStatus); err != nil {
		return nil, err
	}

	ticket, _, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}

	tctx := domain.TicketTransitionContext{
		Role:             req.Caller.Role,
		From:             ticket.Status,
		To:               req.Status,
		RequiresEvidence: ticket.RequiresEvidence,
		WorklogCount:     len(ticket.Worklog),
		DependsOn:        ticket.DependsOn,
	}
	if ticket.EpicID != nil {
		tctx.Epic, _, err = s.repo.ReadEpic(req.ProjectID, *ticket.EpicID)
		if err != nil {
			return nil, err
		}
	}

	if req.Caller.Role == domain.RoleAgent && ticket.Status == domain.TicketStatusReady && req.Status == domain.TicketStatusInProgress && len(ticket.DependsOn) > 0 {
		tctx.DependencyStatuses = s.loadDependencyStatuses(req.ProjectID, ticket.DependsOn)
	}

	if req.Caller.Role == domain.RoleAgent && ticket.Status == domain.TicketStatusInProgress && req.Status == domain.TicketStatusReview && ticket.RequiresEvidence {
		arts, err := s.vault.ReadTicketManifest(req.ProjectID, req.TicketID)
		if err != nil {
			return nil, fmt.Errorf("read ticket artifact manifest: %w", err)
		}
		tctx.ArtifactCount = len(arts)
	}

	if err := domain.ValidateTicketTransition(tctx); err != nil {
		return nil, err
	}

	prevStatus := ticket.Status
	prevRev := ticket.Revision
	now := s.now()
	ticket.Status = req.Status
	ticket.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatTicket(ticket)
		if err != nil {
			return nil, err
		}
		ticket.Revision = markdown.ComputeRevision(raw)
		return ticket, nil
	}

	newRev, writtenRel, err := s.repo.WriteTicket(ticket)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return ticket, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ticket saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "ticket.set_status",
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"from": string(prevStatus),
			"to":   string(req.Status),
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   ticket.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeTicket),
			"revision":    newRev,
			"action":      "ticket.set_status",
			"from":        string(prevStatus),
			"status":      string(req.Status),
		},
	})

	if indexErr != nil {
		return ticket, indexErr
	}
	return ticket, nil
}

// AppendTicketWorklog appends a structured entry to the ticket's ## Worklog section.
func (s *AppService) AppendTicketWorklog(ctx context.Context, req AppendTicketWorklogRequest) (*domain.Ticket, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionAppendTicketWorklog); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if strings.TrimSpace(req.Body) == "" {
		return nil, domain.NewValidationError("body", "empty", "worklog entry body must not be empty")
	}
	if req.Timestamp != nil {
		if req.Caller.Role != domain.RoleHarness {
			return nil, domain.NewForbiddenError(req.Caller.Role, string(domain.ActionAppendTicketWorklog), "only harness may specify a custom worklog timestamp")
		}
		if req.Timestamp.IsZero() {
			return nil, domain.NewValidationError("timestamp", "empty", "worklog timestamp must not be zero")
		}
	}
	entryActor := strings.TrimSpace(req.EntryActor)
	if entryActor != "" && entryActor != req.Caller.Actor && req.Caller.Role != domain.RoleHarness {
		return nil, domain.NewForbiddenError(req.Caller.Role, string(domain.ActionAppendTicketWorklog), "only harness may specify a custom worklog entry_actor")
	}
	if entryActor == "" {
		entryActor = req.Caller.Actor
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockEntity(uidStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionAppendTicketWorklog); err != nil {
		return nil, err
	}

	ticket, _, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}

	auditNow := s.now()
	entryTime := auditNow
	if req.Timestamp != nil {
		entryTime = req.Timestamp.UTC()
	}

	entry := domain.WorklogEntry{
		Timestamp: entryTime,
		Actor:     entryActor,
		RunID:     req.Caller.RunID,
		Body:      req.Body,
	}
	if _, err := markdown.FormatWorklogEntry(entry); err != nil {
		return nil, err
	}

	prevRev := ticket.Revision
	ticket.Worklog = append(ticket.Worklog, entry)
	if req.Timestamp != nil {
		if entryTime.After(ticket.UpdatedAt) {
			ticket.UpdatedAt = entryTime
		}
	} else {
		ticket.UpdatedAt = auditNow
	}

	if req.DryRun {
		raw, err := markdown.FormatTicket(ticket)
		if err != nil {
			return nil, err
		}
		ticket.Revision = markdown.ComputeRevision(raw)
		return ticket, nil
	}

	newRev, writtenRel, err := s.repo.WriteTicket(ticket)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return ticket, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ticket saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: auditNow,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "ticket.append_worklog",
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"worklog_count": len(ticket.Worklog),
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: auditNow,
		Project:   ticket.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeTicket),
			"revision":    newRev,
			"action":      "ticket.append_worklog",
		},
	})

	if indexErr != nil {
		return ticket, indexErr
	}
	return ticket, nil
}

// UpdateTicketFields updates ticket metadata. The project lock serializes changes
// to epic membership, dependencies and external keys with other project writes.
func (s *AppService) UpdateTicketFields(ctx context.Context, req UpdateTicketFieldsRequest) (*domain.Ticket, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateTicketFields); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	setEpic := req.EpicID != nil || req.EpicIDSet
	if !setEpic && req.Title == nil && req.Priority == nil && req.Assignee == nil &&
		req.RequiresEvidence == nil && req.Labels == nil && req.DependsOn == nil && req.RelatedADRs == nil &&
		req.ExternalSource == nil && req.ExternalID == nil {
		return nil, domain.NewValidationError("fields", "empty", "at least one ticket field must be provided")
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ticket title must not be empty")
	}
	if req.Priority != nil && !req.Priority.IsValid() {
		return nil, domain.NewValidationError("priority", "invalid_priority", fmt.Sprintf("invalid ticket priority %q", *req.Priority))
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	var unlock func()
	if setEpic || req.DependsOn != nil || req.ExternalSource != nil || req.ExternalID != nil {
		unlock = s.locks.LockProjectAndEntity(req.ProjectID, uidStr)
	} else {
		unlock = s.locks.LockEntity(uidStr)
	}
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionUpdateTicketFields); err != nil {
		return nil, err
	}

	ticket, original, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}

	var (
		validatedDeps []string
		validatedADRs []string
		nextExtSrc    = ticket.ExternalSource
		nextExtID     = ticket.ExternalID
	)
	if req.ExternalSource != nil || req.ExternalID != nil {
		candSrc := ticket.ExternalSource
		candID := ticket.ExternalID
		if req.ExternalSource != nil {
			candSrc = req.ExternalSource
		}
		if req.ExternalID != nil {
			candID = req.ExternalID
		}
		nextExtSrc, nextExtID, err = domain.NormalizeExternalRef(candSrc, candID)
		if err != nil {
			return nil, err
		}
		if nextExtSrc != nil && nextExtID != nil {
			existingUID, _, err := s.db.FindEntityByExternalRef(ctx, req.ProjectID, domain.EntityTypeTicket, *nextExtSrc, *nextExtID)
			if err != nil {
				return nil, err
			}
			if existingUID != "" && existingUID != uidStr {
				return nil, domain.NewConflictError(existingUID, "", fmt.Sprintf("external reference %s:%s is already assigned to %s", *nextExtSrc, *nextExtID, existingUID))
			}
		}
	}
	if req.DependsOn != nil {
		var depUIDs []string
		validatedDeps, depUIDs, err = s.validateTicketRefs(req.ProjectID, *req.DependsOn)
		if err != nil {
			return nil, err
		}
		graph, err := s.loadProjectDependsOnGraph(ctx, req.ProjectID)
		if err != nil {
			return nil, err
		}
		if err := domain.ValidateDependencyUpdate(graph, uidStr, depUIDs); err != nil {
			return nil, err
		}
	}
	if req.RelatedADRs != nil {
		validatedADRs, err = s.validateADRRefs(req.ProjectID, *req.RelatedADRs)
		if err != nil {
			return nil, err
		}
	}

	prevEpicID := ticket.EpicID
	updatedFields := make([]string, 0, 7)
	if setEpic {
		ticket.EpicID, err = s.ticketEpicChange(req.Caller, req.ProjectID, ticket.EpicID, req.EpicID, make(map[string]domain.EpicStatus))
		if err != nil {
			return nil, err
		}
		updatedFields = append(updatedFields, "epic_id")
	}
	if req.Title != nil {
		ticket.Title = strings.TrimSpace(*req.Title)
		updatedFields = append(updatedFields, "title")
	}
	if req.Priority != nil {
		ticket.Priority = *req.Priority
		updatedFields = append(updatedFields, "priority")
	}
	if req.Assignee != nil {
		trimmed := strings.TrimSpace(*req.Assignee)
		if trimmed == "" {
			ticket.Assignee = nil
		} else {
			ticket.Assignee = &trimmed
		}
		updatedFields = append(updatedFields, "assignee")
	}
	if req.RequiresEvidence != nil {
		ticket.RequiresEvidence = *req.RequiresEvidence
		updatedFields = append(updatedFields, "requires_evidence")
	}
	if req.Labels != nil {
		ticket.Labels = dedupStrings(*req.Labels)
		updatedFields = append(updatedFields, "labels")
	}
	if req.DependsOn != nil {
		ticket.DependsOn = validatedDeps
		updatedFields = append(updatedFields, "depends_on")
	}
	if req.RelatedADRs != nil {
		ticket.RelatedADRs = validatedADRs
		updatedFields = append(updatedFields, "related_adrs")
	}
	if req.ExternalSource != nil || req.ExternalID != nil {
		ticket.ExternalSource = nextExtSrc
		ticket.ExternalID = nextExtID
		updatedFields = append(updatedFields, "external_source", "external_id")
	}

	change, err := prepareTicketFields(ticket, original, prevEpicID, s.now())
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		return ticket, nil
	}
	if err := s.saveTicketFields(ctx, req.Caller, []ticketFieldChange{change}, updatedFields, "ticket.update_fields"); err != nil {
		if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeIndexDirty {
			return ticket, err
		}
		return nil, err
	}
	return ticket, nil
}

// UpdateTicketBody replaces a ticket's Markdown description while structurally preserving
// all existing ## Worklog entries untouched (harness only).
func (s *AppService) UpdateTicketBody(ctx context.Context, req UpdateTicketBodyRequest) (*domain.Ticket, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateTicketBody); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockEntity(uidStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionUpdateTicketBody); err != nil {
		return nil, err
	}

	ticket, _, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}

	// Validate that the new description does not contain a forbidden "## Worklog" heading.
	if _, err := markdown.AssembleTicketBody(req.Body, ticket.Worklog); err != nil {
		return nil, err
	}

	prevRev := ticket.Revision
	now := s.now()
	ticket.Body = req.Body
	ticket.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatTicket(ticket)
		if err != nil {
			return nil, err
		}
		ticket.Revision = markdown.ComputeRevision(raw)
		return ticket, nil
	}

	newRev, writtenRel, err := s.repo.WriteTicket(ticket)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return ticket, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ticket saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "ticket.update_body",
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   ticket.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeTicket),
			"revision":    newRev,
			"action":      "ticket.update_body",
		},
	})

	if indexErr != nil {
		return ticket, indexErr
	}
	return ticket, nil
}

func buildInitialWorklog(caller Caller, defaultTS time.Time, items []WorklogEntryInput) ([]domain.WorklogEntry, error) {
	if len(items) == 0 {
		return []domain.WorklogEntry{}, nil
	}
	if caller.Role != domain.RoleHarness {
		return nil, domain.NewForbiddenError(caller.Role, string(domain.ActionCreateTicket), "only harness may specify initial historical worklog entries on ticket creation")
	}
	entries := make([]domain.WorklogEntry, 0, len(items))
	for i, item := range items {
		if strings.TrimSpace(item.Body) == "" {
			return nil, domain.NewValidationError("worklog", "empty_body", fmt.Sprintf("worklog[%d].body must not be empty", i))
		}
		ts := defaultTS
		if item.Timestamp != nil {
			if item.Timestamp.IsZero() {
				return nil, domain.NewValidationError("worklog", "empty_timestamp", fmt.Sprintf("worklog[%d].timestamp must not be zero", i))
			}
			ts = item.Timestamp.UTC()
		}
		actor := strings.TrimSpace(item.Actor)
		if actor == "" {
			actor = caller.Actor
		}
		runID := strings.TrimSpace(item.RunID)
		if runID == "" {
			runID = caller.RunID
		}
		entry := domain.WorklogEntry{
			Timestamp: ts,
			Actor:     actor,
			RunID:     runID,
			Body:      item.Body,
		}
		if _, err := markdown.FormatWorklogEntry(entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (s *AppService) validateTicketRefs(projectID string, refs []string) (normalized []string, fullUIDs []string, err error) {
	if len(refs) == 0 {
		return []string{}, []string{}, nil
	}

	seen := make(map[string]struct{}, len(refs))
	normalized = make([]string, 0, len(refs))
	fullUIDs = make([]string, 0, len(refs))

	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			return nil, nil, domain.NewValidationError("depends_on", "empty_ref", "dependency reference must not be empty")
		}

		var (
			uid     domain.EntityUID
			normRef string
		)
		if strings.Contains(ref, ":") {
			uid, err = domain.ParseEntityUID(ref)
			if err != nil {
				return nil, nil, err
			}
			if uid.Type != domain.EntityTypeTicket {
				return nil, nil, domain.NewValidationError("depends_on", "invalid_target_type", fmt.Sprintf("dependency %q must reference a ticket", ref))
			}
			normRef = uid.String()
			if uid.Project == projectID {
				normRef = uid.LocalID
			}
		} else {
			uid, err = domain.NewEntityUID(projectID, domain.EntityTypeTicket, ref)
			if err != nil {
				return nil, nil, err
			}
			normRef = ref
		}

		uidStr := uid.String()
		if _, dup := seen[uidStr]; dup {
			continue
		}
		seen[uidStr] = struct{}{}

		rel, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return nil, nil, err
		}
		exists, err := s.repo.Exists(rel)
		if err != nil {
			return nil, nil, err
		}
		if !exists {
			return nil, nil, domain.NewNotFoundError(uidStr, fmt.Sprintf("dependent ticket %q not found", ref))
		}

		normalized = append(normalized, normRef)
		fullUIDs = append(fullUIDs, uidStr)
	}
	return normalized, fullUIDs, nil
}

func (s *AppService) validateADRRefs(projectID string, refs []string) ([]string, error) {
	return s.validateMaterialRefs(projectID, refs, domain.EntityTypeADR, "related_adrs")
}

func (s *AppService) validateMaterialRefs(projectID string, refs []string, typ domain.EntityType, field string) ([]string, error) {
	if len(refs) == 0 {
		return []string{}, nil
	}

	seen := make(map[string]struct{}, len(refs))
	normalized := make([]string, 0, len(refs))

	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			return nil, domain.NewValidationError(field, "empty_ref", fmt.Sprintf("%s reference must not be empty", typ))
		}

		var (
			uid     domain.EntityUID
			normRef string
			err     error
		)
		if strings.Contains(ref, ":") {
			uid, err = domain.ParseEntityUID(ref)
			if err != nil {
				return nil, err
			}
			if uid.Type != typ {
				return nil, domain.NewValidationError(field, "invalid_target_type", fmt.Sprintf("reference %q must point to %s", ref, typ))
			}
			normRef = uid.String()
			if uid.Project == projectID {
				normRef = uid.LocalID
			}
		} else {
			uid, err = domain.NewEntityUID(projectID, typ, ref)
			if err != nil {
				return nil, err
			}
			normRef = ref
		}

		uidStr := uid.String()
		if _, dup := seen[uidStr]; dup {
			continue
		}
		seen[uidStr] = struct{}{}

		rel, err := fsrepo.EntityRelPath(uid)
		if err != nil {
			return nil, err
		}
		exists, err := s.repo.Exists(rel)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, domain.NewNotFoundError(uidStr, fmt.Sprintf("related %s %q not found", typ, ref))
		}

		normalized = append(normalized, normRef)
	}
	return normalized, nil
}

func (s *AppService) loadDependencyStatuses(projectID string, deps []string) map[string]domain.TicketStatus {
	statuses := make(map[string]domain.TicketStatus, len(deps))
	for _, dep := range deps {
		targetProject := projectID
		targetID := dep
		if strings.Contains(dep, ":") {
			uid, err := domain.ParseEntityUID(dep)
			if err != nil || uid.Type != domain.EntityTypeTicket {
				continue
			}
			targetProject = uid.Project
			targetID = uid.LocalID
		}
		depTicket, _, err := s.repo.ReadTicket(targetProject, targetID)
		if err != nil {
			continue
		}
		statuses[dep] = depTicket.Status
	}
	return statuses
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}
