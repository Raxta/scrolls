package app

import (
	"context"
	"fmt"
	"path"
	"strings"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
)

// CollectTicketArtifactsRequest defines the inputs for collecting evidence artifacts
// from a project's workspace_root into the ticket's isolated artifact vault.
type CollectTicketArtifactsRequest struct {
	Caller           Caller                  `json:"caller"`
	ProjectID        string                  `json:"project_id"`
	TicketID         string                  `json:"ticket_id"`
	ExpectedRevision string                  `json:"expected_revision"`
	Mode             artifacts.CollectMode   `json:"mode,omitempty"`
	Items            []artifacts.CollectItem `json:"items"`
	DryRun           bool                    `json:"dry_run,omitempty"`
}

// CollectTicketArtifactsResult returns the updated ticket (with new revision and Worklog entry)
// together with metadata for all newly collected artifacts.
type CollectTicketArtifactsResult struct {
	Ticket    *domain.Ticket        `json:"ticket"`
	Artifacts []domain.ArtifactMeta `json:"artifacts"`
	DryRun    bool                  `json:"dry_run,omitempty"`
}

// CollectEntityArtifactsRequest defines the inputs for attaching files from workspace_root
// to any supported entity (ticket, ADR, or documentation page) by canonical UID.
type CollectEntityArtifactsRequest struct {
	Caller           Caller                  `json:"caller"`
	EntityUID        string                  `json:"entity_uid"`
	ExpectedRevision string                  `json:"expected_revision,omitempty"`
	Mode             artifacts.CollectMode   `json:"mode,omitempty"`
	Items            []artifacts.CollectItem `json:"items"`
	DryRun           bool                    `json:"dry_run,omitempty"`
}

// CollectEntityArtifactsResult returns the target entity UID, its current/new revision,
// optional updated ticket (when target is a ticket), and all collected artifact metadata.
type CollectEntityArtifactsResult struct {
	EntityUID string                `json:"entity_uid"`
	Revision  string                `json:"revision"`
	Ticket    *domain.Ticket        `json:"ticket,omitempty"`
	Artifacts []domain.ArtifactMeta `json:"artifacts"`
	DryRun    bool                  `json:"dry_run,omitempty"`
}

// CollectTicketArtifacts verifies ticket revision and project policy, moves or copies evidence files
// through Vault, atomically appends an artifact summary entry to ## Worklog, persists both the
// updated ticket and artifact metadata in a single SQLite transaction (with dirty fallback),
// writes an audit event, and broadcasts SSE artifact.added + entity.updated events.
func (s *AppService) CollectTicketArtifacts(ctx context.Context, req CollectTicketArtifactsRequest) (*CollectTicketArtifactsResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCollectTicketArtifacts); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if len(req.Items) == 0 {
		return nil, domain.NewValidationError("items", "empty", "at least one artifact item is required")
	}
	mode := req.Mode
	if mode == "" {
		mode = artifacts.ModeMove
	}
	if !mode.IsValid() {
		return nil, domain.NewValidationError("mode", "invalid_mode", fmt.Sprintf("invalid collect mode %q: expected \"move\" or \"copy\"", mode))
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
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionCollectTicketArtifacts); err != nil {
		return nil, err
	}
	if strings.TrimSpace(proj.WorkspaceRoot) == "" {
		return nil, domain.NewPreconditionFailedError(
			"workspace_root_not_configured",
			map[string]any{
				"project_id": req.ProjectID,
			},
			fmt.Sprintf("project %q does not have workspace_root configured", req.ProjectID),
		)
	}

	ticket, _, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}

	collected, err := s.vault.Collect(ctx, artifacts.CollectRequest{
		EntityUID:     uid,
		ProjectID:     req.ProjectID,
		TicketID:      req.TicketID,
		WorkspaceRoot: proj.WorkspaceRoot,
		Mode:          mode,
		Actor:         req.Caller.Actor,
		RunID:         req.Caller.RunID,
		Items:         req.Items,
		DryRun:        req.DryRun,
	})
	if err != nil {
		return nil, err
	}

	prevRev := ticket.Revision
	now := s.now()
	entry := markdown.NewArtifactWorklogEntry(now, req.Caller.Actor, req.Caller.RunID, collected)
	ticket.Worklog = append(ticket.Worklog, entry)
	ticket.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatTicket(ticket)
		if err != nil {
			return nil, err
		}
		ticket.Revision = markdown.ComputeRevision(raw)
		return &CollectTicketArtifactsResult{
			Ticket:    ticket,
			Artifacts: collected,
			DryRun:    true,
		}, nil
	}

	newRev, writtenRel, err := s.repo.WriteTicket(ticket)
	if err != nil {
		return nil, err
	}

	manifestRel := path.Join(artifacts.DirArtifacts, req.ProjectID, req.TicketID, artifacts.FileManifest)
	dirtyPaths := []string{writtenRel, manifestRel}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		return &CollectTicketArtifactsResult{
			Ticket:    ticket,
			Artifacts: collected,
		}, domain.NewIndexDirtyError(newRev, fmt.Sprintf("artifacts and ticket saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntityWithArtifactsOrMarkDirty(ctx, rec, collected, dirtyPaths, newRev)

	artifactIDs := make([]string, 0, len(collected))
	for _, a := range collected {
		artifactIDs = append(artifactIDs, a.ArtifactID)
	}

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "ticket.collect_artifacts",
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"artifact_ids": artifactIDs,
			"count":        len(collected),
			"mode":         string(mode),
		},
	})

	s.publishEvent(audit.Event{
		Type:      audit.EventArtifactAdded,
		Timestamp: now,
		Project:   ticket.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"ticket_id":    ticket.ID,
			"artifact_ids": artifactIDs,
			"count":        len(collected),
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
			"action":      "ticket.collect_artifacts",
		},
	})

	result := &CollectTicketArtifactsResult{
		Ticket:    ticket,
		Artifacts: collected,
	}
	if indexErr != nil {
		return result, indexErr
	}
	return result, nil
}

// ListTicketArtifacts returns all indexed artifacts attached to the specified ticket.
func (s *AppService) ListTicketArtifacts(ctx context.Context, projectID, ticketID string) ([]domain.ArtifactMeta, error) {
	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeTicket, ticketID)
	if err != nil {
		return nil, err
	}
	rel, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return nil, err
	}
	exists, err := s.repo.Exists(rel)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, domain.NewNotFoundError(uid.String(), fmt.Sprintf("ticket %q not found", uid.String()))
	}

	return s.db.ListTicketArtifacts(ctx, uid.String())
}

// CollectEntityArtifacts attaches workspace files to a ticket, ADR, or documentation entity.
//   - For tickets: behaves identically to CollectTicketArtifacts (including ## Worklog summary).
//   - For ADRs and docs: stores blobs and manifest.jsonl in the entity's artifact vault directory
//     without mutating the entity's Markdown file. Agents may attach to proposed ADRs and
//     non-deprecated docs; harness may also attach historical artifacts to accepted/immutable ADRs
//     and deprecated docs.
func (s *AppService) CollectEntityArtifacts(ctx context.Context, req CollectEntityArtifactsRequest) (*CollectEntityArtifactsResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCollectEntityArtifacts); err != nil {
		return nil, err
	}
	if len(req.Items) == 0 {
		return nil, domain.NewValidationError("items", "empty", "at least one artifact item is required")
	}
	mode := req.Mode
	if mode == "" {
		mode = artifacts.ModeMove
	}
	if !mode.IsValid() {
		return nil, domain.NewValidationError("mode", "invalid_mode", fmt.Sprintf("invalid collect mode %q: expected \"move\" or \"copy\"", mode))
	}

	uid, err := domain.ParseEntityUID(strings.TrimSpace(req.EntityUID))
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	if uid.Type == domain.EntityTypeTicket {
		expectedRev := strings.TrimSpace(req.ExpectedRevision)
		if expectedRev == "" {
			t, _, readErr := s.repo.ReadTicket(uid.Project, uid.LocalID)
			if readErr != nil {
				return nil, readErr
			}
			expectedRev = t.Revision
		}
		res, err := s.CollectTicketArtifacts(ctx, CollectTicketArtifactsRequest{
			Caller:           req.Caller,
			ProjectID:        uid.Project,
			TicketID:         uid.LocalID,
			ExpectedRevision: expectedRev,
			Mode:             mode,
			Items:            req.Items,
			DryRun:           req.DryRun,
		})
		if res == nil {
			return nil, err
		}
		return &CollectEntityArtifactsResult{
			EntityUID: uidStr,
			Revision:  res.Ticket.Revision,
			Ticket:    res.Ticket,
			Artifacts: res.Artifacts,
			DryRun:    res.DryRun,
		}, err
	}

	if uid.Type != domain.EntityTypeADR && uid.Type != domain.EntityTypeDoc {
		return nil, domain.NewValidationError("entity_uid", "unsupported_artifact_target", fmt.Sprintf("artifacts can only be attached to ticket, adr, or doc entities, got %q", uid.Type))
	}

	unlock := s.locks.LockEntity(uidStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(uid.Project)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionCollectEntityArtifacts); err != nil {
		return nil, err
	}
	if strings.TrimSpace(proj.WorkspaceRoot) == "" {
		return nil, domain.NewPreconditionFailedError(
			"workspace_root_not_configured",
			map[string]any{
				"project_id": uid.Project,
			},
			fmt.Sprintf("project %q does not have workspace_root configured", uid.Project),
		)
	}

	var (
		currentStatus string
		currentRev    string
		auditAction   string
	)
	switch uid.Type {
	case domain.EntityTypeADR:
		adr, _, err := s.repo.ReadADR(uid.Project, uid.LocalID)
		if err != nil {
			return nil, err
		}
		currentStatus = string(adr.Status)
		currentRev = adr.Revision
		auditAction = "adr.collect_artifacts"
	case domain.EntityTypeDoc:
		doc, _, err := s.readDocForWrite(uid)
		if err != nil {
			return nil, err
		}
		currentStatus = string(doc.Status)
		currentRev = doc.Revision
		auditAction = "doc.collect_artifacts"
	}

	if err := domain.ValidateEntityArtifactAttach(req.Caller.Role, uid.Type, currentStatus, uidStr); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) != "" {
		if err := checkRevision(uidStr, req.ExpectedRevision, currentRev); err != nil {
			return nil, err
		}
	}

	collected, err := s.vault.Collect(ctx, artifacts.CollectRequest{
		EntityUID:     uid,
		WorkspaceRoot: proj.WorkspaceRoot,
		Mode:          mode,
		Actor:         req.Caller.Actor,
		RunID:         req.Caller.RunID,
		Items:         req.Items,
		DryRun:        req.DryRun,
	})
	if err != nil {
		return nil, err
	}

	if req.DryRun {
		return &CollectEntityArtifactsResult{
			EntityUID: uidStr,
			Revision:  currentRev,
			Artifacts: collected,
			DryRun:    true,
		}, nil
	}

	manifestRel, err := artifacts.EntityManifestRelPath(uid)
	if err != nil {
		return nil, err
	}
	indexErr := s.indexArtifactsOnlyOrMarkDirty(ctx, collected, manifestRel, currentRev)

	artifactIDs := make([]string, 0, len(collected))
	for _, a := range collected {
		artifactIDs = append(artifactIDs, a.ArtifactID)
	}

	now := s.now()
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    auditAction,
		EntityUID: uidStr,
		PrevRev:   currentRev,
		NewRev:    currentRev,
		Details: map[string]any{
			"artifact_ids": artifactIDs,
			"count":        len(collected),
			"mode":         string(mode),
		},
	})

	s.publishEvent(audit.Event{
		Type:      audit.EventArtifactAdded,
		Timestamp: now,
		Project:   uid.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type":  string(uid.Type),
			"local_id":     uid.LocalID,
			"artifact_ids": artifactIDs,
			"count":        len(collected),
		},
	})

	result := &CollectEntityArtifactsResult{
		EntityUID: uidStr,
		Revision:  currentRev,
		Artifacts: collected,
	}
	if indexErr != nil {
		return result, indexErr
	}
	return result, nil
}

// ListEntityArtifacts returns attachments for any canonical owner, including the project.
func (s *AppService) ListEntityArtifacts(ctx context.Context, rawUID string) ([]domain.ArtifactMeta, error) {
	uid, err := domain.ParseEntityUID(strings.TrimSpace(rawUID))
	if err != nil {
		return nil, err
	}
	rel, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return nil, err
	}
	exists, err := s.repo.Exists(rel)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, domain.NewNotFoundError(uid.String(), fmt.Sprintf("entity %q not found", uid.String()))
	}
	return s.db.ListTicketArtifacts(ctx, uid.String())
}
