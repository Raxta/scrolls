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

// CreateProjectRequest defines the inputs for creating a new project.
type CreateProjectRequest struct {
	Caller        Caller     `json:"caller"`
	ID            string     `json:"id"`
	Prefix        string     `json:"prefix"`
	Title         string     `json:"title"`
	WorkspaceRoot string     `json:"workspace_root"`
	Body          string     `json:"body"`
	CreatedAt     *time.Time `json:"created_at,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
	DryRun        bool       `json:"dry_run,omitempty"`
}

// UpdateProjectRequest defines the inputs for updating a project's metadata or description.
type UpdateProjectRequest struct {
	Caller           Caller  `json:"caller"`
	ProjectID        string  `json:"project_id"`
	ExpectedRevision string  `json:"expected_revision"`
	Title            *string `json:"title,omitempty"`
	WorkspaceRoot    *string `json:"workspace_root,omitempty"`
	Body             *string `json:"body,omitempty"`
	DryRun           bool    `json:"dry_run,omitempty"`
}

// SetProjectStatusRequest defines the inputs for transitioning a project's lifecycle status.
type SetProjectStatusRequest struct {
	Caller           Caller               `json:"caller"`
	ProjectID        string               `json:"project_id"`
	Status           domain.ProjectStatus `json:"status"`
	ExpectedRevision string               `json:"expected_revision"`
	DryRun           bool                 `json:"dry_run,omitempty"`
}

// CreateProject creates a new project directory structure, writes project.md atomically,
// indexes it in SQLite (with dirty fallback), logs an audit event, and emits entity.created.
func (s *AppService) CreateProject(ctx context.Context, req CreateProjectRequest) (*domain.Project, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCreateProject); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ID); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectPrefix(req.Prefix); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "empty", "project title must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ID, domain.EntityTypeProject, req.ID)
	if err != nil {
		return nil, err
	}
	relPath, err := fsrepo.EntityRelPath(uid)
	if err != nil {
		return nil, err
	}

	unlock := s.locks.LockProject(req.ID)
	defer unlock()

	exists, err := s.repo.Exists(relPath)
	if err != nil {
		return nil, err
	}
	if exists {
		var curRev string
		if existing, _, readErr := s.repo.ReadProject(req.ID); readErr == nil {
			curRev = existing.Revision
		}
		return nil, domain.NewConflictError(uid.String(), curRev, fmt.Sprintf("project %q already exists", req.ID))
	}

	now := s.now()
	createdAt, updatedAt, err := resolveCreateTimestamps(req.Caller.Role, now, req.CreatedAt, req.UpdatedAt)
	if err != nil {
		return nil, err
	}

	proj := &domain.Project{
		ID:            req.ID,
		Prefix:        req.Prefix,
		Title:         title,
		Status:        domain.ProjectStatusActive,
		WorkspaceRoot: strings.TrimSpace(req.WorkspaceRoot),
		Body:          req.Body,
		CreatedAt:     createdAt,
		UpdatedAt:     updatedAt,
	}

	if req.DryRun {
		raw, err := markdown.FormatProject(proj)
		if err != nil {
			return nil, err
		}
		proj.Revision = markdown.ComputeRevision(raw)
		return proj, nil
	}

	newRev, writtenRel, err := s.repo.WriteProject(proj)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return proj, domain.NewIndexDirtyError(newRev, fmt.Sprintf("project saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "project.create",
		EntityUID: uid.String(),
		NewRev:    newRev,
		Details: map[string]any{
			"prefix":         proj.Prefix,
			"workspace_root": proj.WorkspaceRoot,
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityCreated,
		Timestamp: now,
		Project:   proj.ID,
		EntityUID: uid.String(),
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeProject),
			"revision":    newRev,
			"action":      "project.create",
		},
	})

	if indexErr != nil {
		return proj, indexErr
	}
	return proj, nil
}

// UpdateProject updates a project's title, workspace_root, and/or Markdown description.
func (s *AppService) UpdateProject(ctx context.Context, req UpdateProjectRequest) (*domain.Project, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateProject); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if req.Title == nil && req.WorkspaceRoot == nil && req.Body == nil {
		return nil, domain.NewValidationError("fields", "empty", "at least one of title, workspace_root, or body must be provided")
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "project title must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeProject, req.ProjectID)
	if err != nil {
		return nil, err
	}

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uid.String())
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionUpdateProject); err != nil {
		return nil, err
	}
	if err := checkRevision(uid.String(), req.ExpectedRevision, proj.Revision); err != nil {
		return nil, err
	}

	prevRev := proj.Revision
	updatedFields := make([]string, 0, 3)
	if req.Title != nil {
		proj.Title = strings.TrimSpace(*req.Title)
		updatedFields = append(updatedFields, "title")
	}
	if req.WorkspaceRoot != nil {
		proj.WorkspaceRoot = strings.TrimSpace(*req.WorkspaceRoot)
		updatedFields = append(updatedFields, "workspace_root")
	}
	if req.Body != nil {
		proj.Body = *req.Body
		updatedFields = append(updatedFields, "body")
	}

	now := s.now()
	proj.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatProject(proj)
		if err != nil {
			return nil, err
		}
		proj.Revision = markdown.ComputeRevision(raw)
		return proj, nil
	}

	newRev, writtenRel, err := s.repo.WriteProject(proj)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return proj, domain.NewIndexDirtyError(newRev, fmt.Sprintf("project saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "project.update",
		EntityUID: uid.String(),
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"fields": updatedFields,
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   proj.ID,
		EntityUID: uid.String(),
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeProject),
			"revision":    newRev,
			"action":      "project.update",
		},
	})

	if indexErr != nil {
		return proj, indexErr
	}
	return proj, nil
}

// SetProjectStatus transitions a project's status between active, paused, and archived.
func (s *AppService) SetProjectStatus(ctx context.Context, req SetProjectStatusRequest) (*domain.Project, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionSetProjectStatus); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	if !req.Status.IsValid() {
		return nil, domain.NewValidationError("status", "invalid_status", fmt.Sprintf("invalid project status %q", req.Status))
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeProject, req.ProjectID)
	if err != nil {
		return nil, err
	}

	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uid.String())
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionSetProjectStatus); err != nil {
		return nil, err
	}
	if err := checkRevision(uid.String(), req.ExpectedRevision, proj.Revision); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectStatusTransition(req.Caller.Role, proj.Status, req.Status); err != nil {
		return nil, err
	}

	prevStatus := proj.Status
	prevRev := proj.Revision
	now := s.now()
	proj.Status = req.Status
	proj.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatProject(proj)
		if err != nil {
			return nil, err
		}
		proj.Revision = markdown.ComputeRevision(raw)
		return proj, nil
	}

	newRev, writtenRel, err := s.repo.WriteProject(proj)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return proj, domain.NewIndexDirtyError(newRev, fmt.Sprintf("project saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "project.set_status",
		EntityUID: uid.String(),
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
		Project:   proj.ID,
		EntityUID: uid.String(),
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeProject),
			"revision":    newRev,
			"action":      "project.set_status",
			"status":      string(req.Status),
		},
	})

	if indexErr != nil {
		return proj, indexErr
	}
	return proj, nil
}
