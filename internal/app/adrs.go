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

// CreateADRRequest defines the inputs for creating a new ADR.
// Agents may only create ADRs in "proposed" status; harness may create ADRs in "proposed",
// "accepted", or "rejected", and may optionally set Supersedes to atomically supersede an existing accepted ADR.
type CreateADRRequest struct {
	Caller         Caller           `json:"caller"`
	ProjectID      string           `json:"project_id"`
	Title          string           `json:"title"`
	Status         domain.ADRStatus `json:"status,omitempty"`
	Supersedes     string           `json:"supersedes,omitempty"`
	ExternalSource *string          `json:"external_source,omitempty"`
	ExternalID     *string          `json:"external_id,omitempty"`
	Body           string           `json:"body,omitempty"`
	CreatedAt      *time.Time       `json:"created_at,omitempty"`
	UpdatedAt      *time.Time       `json:"updated_at,omitempty"`
	DryRun         bool             `json:"dry_run,omitempty"`
}

// UpdateProposedADRRequest defines the inputs for editing an ADR while it is still "proposed".
// Nil pointer fields are left unchanged.
type UpdateProposedADRRequest struct {
	Caller           Caller  `json:"caller"`
	ProjectID        string  `json:"project_id"`
	ADRID            string  `json:"adr_id"`
	ExpectedRevision string  `json:"expected_revision"`
	Title            *string `json:"title,omitempty"`
	Body             *string `json:"body,omitempty"`
	DryRun           bool    `json:"dry_run,omitempty"`
}

// AcceptADRRequest defines the inputs for accepting a proposed ADR (harness only).
type AcceptADRRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	ADRID            string `json:"adr_id"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// RejectADRRequest defines the inputs for rejecting a proposed ADR (harness only).
type RejectADRRequest struct {
	Caller           Caller `json:"caller"`
	ProjectID        string `json:"project_id"`
	ADRID            string `json:"adr_id"`
	ExpectedRevision string `json:"expected_revision"`
	DryRun           bool   `json:"dry_run,omitempty"`
}

// SupersedeADRRequest defines the inputs for replacing an accepted ADR with a new accepted ADR (harness only).
type SupersedeADRRequest struct {
	Caller           Caller     `json:"caller"`
	ProjectID        string     `json:"project_id"`
	OldADRID         string     `json:"old_adr_id"`
	ExpectedRevision string     `json:"expected_revision"`
	Title            string     `json:"title"`
	ExternalSource   *string    `json:"external_source,omitempty"`
	ExternalID       *string    `json:"external_id,omitempty"`
	Body             string     `json:"body,omitempty"`
	CreatedAt        *time.Time `json:"created_at,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
	DryRun           bool       `json:"dry_run,omitempty"`
}

// LinkADRSupersedeRequest defines the inputs for retroactively linking two already-created ADRs
// into a supersedes/superseded_by relationship (harness only).
type LinkADRSupersedeRequest struct {
	Caller              Caller `json:"caller"`
	ProjectID           string `json:"project_id"`
	OldADRID            string `json:"old_adr_id"`
	ExpectedOldRevision string `json:"expected_old_revision"`
	NewADRID            string `json:"new_adr_id"`
	ExpectedNewRevision string `json:"expected_new_revision"`
	DryRun              bool   `json:"dry_run,omitempty"`
}

// SupersedeADRResult contains both the superseded old ADR and the accepted successor ADR.
type SupersedeADRResult struct {
	OldADR *domain.ADR `json:"old_adr"`
	NewADR *domain.ADR `json:"new_adr"`
}

// CreateADR allocates the next ADR sequence number under the project lock, writes a new
// ADR atomically, updates SQLite (with dirty fallback), and emits audit + SSE.
func (s *AppService) CreateADR(ctx context.Context, req CreateADRRequest) (*domain.ADR, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionCreateADR); err != nil {
		return nil, err
	}
	if err := domain.ValidateProjectSlug(req.ProjectID); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "empty", "ADR title must not be empty")
	}

	supersedesRaw := strings.TrimSpace(req.Supersedes)
	var oldUID domain.EntityUID
	if supersedesRaw != "" {
		if req.Caller.Role != domain.RoleHarness {
			return nil, domain.NewForbiddenError(req.Caller.Role, string(domain.ActionSupersedeADR), "only harness may specify supersedes on create_adr")
		}
		var err error
		oldUID, err = normalizeLocalADRRef(req.ProjectID, supersedesRaw, "supersedes")
		if err != nil {
			return nil, err
		}
	}

	status := req.Status
	if status == "" {
		if supersedesRaw != "" {
			status = domain.ADRStatusAccepted
		} else {
			status = domain.ADRStatusProposed
		}
	}
	if err := domain.ValidateADRCreateStatus(req.Caller.Role, status); err != nil {
		return nil, err
	}
	if supersedesRaw != "" && status != domain.ADRStatusAccepted {
		return nil, domain.NewValidationError("status", "supersedes_requires_accepted", "an ADR that supersedes another ADR must have status \"accepted\"")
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

	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionCreateADR); err != nil {
		return nil, err
	}

	// Idempotent deduplication by (project, type=adr, external_source, external_id).
	if extSrc != nil && extID != nil {
		_, existingLocalID, err := s.db.FindEntityByExternalRef(ctx, req.ProjectID, domain.EntityTypeADR, *extSrc, *extID)
		if err != nil {
			return nil, err
		}
		if existingLocalID != "" {
			if existing, _, readErr := s.repo.ReadADR(req.ProjectID, existingLocalID); readErr == nil {
				return existing, nil
			}
		}
	}

	var (
		oldADR        *domain.ADR
		oldUIDStr     string
		supersedesPtr *string
	)
	if !oldUID.IsZero() {
		oldUIDStr = oldUID.String()
		unlockOld := s.locks.LockEntity(oldUIDStr)
		defer unlockOld()

		oldADR, _, err = s.repo.ReadADR(req.ProjectID, oldUID.LocalID)
		if err != nil {
			return nil, err
		}
		if err := domain.ValidateADRTransition(req.Caller.Role, oldADR.Status, domain.ADRStatusSuperseded, oldUIDStr); err != nil {
			return nil, err
		}
		ref := oldADR.ID
		supersedesPtr = &ref
	}

	if req.DryRun {
		previewID := fsrepo.FormatADRID(s.repo.CurrentADRSeq(req.ProjectID) + 1)
		previewADR := &domain.ADR{
			ID:             previewID,
			Project:        req.ProjectID,
			Title:          title,
			Status:         status,
			Supersedes:     supersedesPtr,
			SupersededBy:   nil,
			ExternalSource: extSrc,
			ExternalID:     extID,
			Body:           req.Body,
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
		}
		raw, err := markdown.FormatADR(previewADR)
		if err != nil {
			return nil, err
		}
		previewADR.Revision = markdown.ComputeRevision(raw)
		return previewADR, nil
	}

	adrID, err := s.repo.NextADRID(req.ProjectID)
	if err != nil {
		return nil, err
	}

	adr := &domain.ADR{
		ID:             adrID,
		Project:        req.ProjectID,
		Title:          title,
		Status:         status,
		Supersedes:     supersedesPtr,
		SupersededBy:   nil,
		ExternalSource: extSrc,
		ExternalID:     extID,
		Body:           req.Body,
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
	}

	newRev, writtenRel, err := s.repo.WriteADR(adr)
	if err != nil {
		return nil, err
	}

	dirtyPaths := []string{writtenRel}
	var records []sqlite.EntityRecord

	newRec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return adr, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ADR saved to disk, but record build failed: %v", err))
	}
	records = append(records, newRec)

	var (
		oldPrevRev string
		oldNewRev  string
	)
	if oldADR != nil {
		oldPrevRev = oldADR.Revision
		supBy := adr.ID
		oldADR.Status = domain.ADRStatusSuperseded
		oldADR.SupersededBy = &supBy
		if updatedAt.After(oldADR.UpdatedAt) {
			oldADR.UpdatedAt = updatedAt
		} else if req.UpdatedAt == nil && req.CreatedAt == nil {
			oldADR.UpdatedAt = auditNow
		}
		var oldRel string
		oldNewRev, oldRel, err = s.repo.WriteADR(oldADR)
		if err != nil {
			s.indexer.MarkDirty(writtenRel)
			return nil, err
		}
		dirtyPaths = append(dirtyPaths, oldRel)
		oldRec, recErr := s.buildEntityRecordFromDisk(oldRel, proj.Prefix)
		if recErr != nil {
			for _, p := range dirtyPaths {
				s.indexer.MarkDirty(p)
			}
			return adr, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ADRs saved to disk, but old ADR record build failed: %v", recErr))
		}
		records = append(records, oldRec)
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, records, dirtyPaths, newRev)

	auditDetails := map[string]any{
		"status": string(adr.Status),
	}
	if extSrc != nil && extID != nil {
		auditDetails["external_source"] = *extSrc
		auditDetails["external_id"] = *extID
	}
	if oldADR != nil {
		auditDetails["supersedes"] = oldADR.ID
	}

	uidStr := adr.UID().String()
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: auditNow,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.create",
		EntityUID: uidStr,
		NewRev:    newRev,
		Details:   auditDetails,
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityCreated,
		Timestamp: auditNow,
		Project:   adr.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeADR),
			"revision":    newRev,
			"action":      "adr.create",
			"status":      string(adr.Status),
		},
	})

	if oldADR != nil {
		s.recordAudit(ctx, domain.AuditEvent{
			Timestamp: auditNow,
			Actor:     req.Caller.Actor,
			Role:      req.Caller.Role,
			RunID:     req.Caller.RunID,
			Action:    "adr.supersede",
			EntityUID: oldUIDStr,
			PrevRev:   oldPrevRev,
			NewRev:    oldNewRev,
			Details: map[string]any{
				"from":          string(domain.ADRStatusAccepted),
				"to":            string(domain.ADRStatusSuperseded),
				"superseded_by": adr.ID,
				"new_adr_uid":   uidStr,
				"new_adr_rev":   newRev,
			},
		})
		s.publishEvent(audit.Event{
			Type:      audit.EventEntityUpdated,
			Timestamp: auditNow,
			Project:   oldADR.Project,
			EntityUID: oldUIDStr,
			Actor:     req.Caller.Actor,
			RunID:     req.Caller.RunID,
			Payload: map[string]any{
				"entity_type":   string(domain.EntityTypeADR),
				"revision":      oldNewRev,
				"action":        "adr.supersede",
				"from":          string(domain.ADRStatusAccepted),
				"status":        string(oldADR.Status),
				"superseded_by": adr.ID,
			},
		})
	}

	if indexErr != nil {
		return adr, indexErr
	}
	return adr, nil
}

// UpdateProposedADR updates the title and/or body of an ADR that is still in "proposed" status.
// Any attempt to edit an "accepted", "rejected", or "superseded" ADR returns IMMUTABLE_ENTITY.
func (s *AppService) UpdateProposedADR(ctx context.Context, req UpdateProposedADRRequest) (*domain.ADR, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionUpdateProposedADR); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	if req.Title == nil && req.Body == nil {
		return nil, domain.NewValidationError("fields", "empty", "at least one of title or body must be provided")
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		return nil, domain.NewValidationError("title", "empty", "ADR title must not be empty")
	}

	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeADR, req.ADRID)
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
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionUpdateProposedADR); err != nil {
		return nil, err
	}

	adr, _, err := s.repo.ReadADR(req.ProjectID, req.ADRID)
	if err != nil {
		return nil, err
	}
	if err := domain.ValidateADREdit(adr.Status, uidStr); err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, req.ExpectedRevision, adr.Revision); err != nil {
		return nil, err
	}

	prevRev := adr.Revision
	updatedFields := make([]string, 0, 2)
	if req.Title != nil {
		adr.Title = strings.TrimSpace(*req.Title)
		updatedFields = append(updatedFields, "title")
	}
	if req.Body != nil {
		adr.Body = *req.Body
		updatedFields = append(updatedFields, "body")
	}

	now := s.now()
	adr.UpdatedAt = now

	if req.DryRun {
		raw, err := markdown.FormatADR(adr)
		if err != nil {
			return nil, err
		}
		adr.Revision = markdown.ComputeRevision(raw)
		return adr, nil
	}

	newRev, writtenRel, err := s.repo.WriteADR(adr)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return adr, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ADR saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.update_proposed",
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"fields": updatedFields,
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   adr.Project,
		EntityUID: uidStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeADR),
			"revision":    newRev,
			"action":      "adr.update_proposed",
			"status":      string(adr.Status),
		},
	})

	if indexErr != nil {
		return adr, indexErr
	}
	return adr, nil
}

// AcceptADR transitions a "proposed" ADR to the immutable "accepted" status (harness only).
func (s *AppService) AcceptADR(ctx context.Context, req AcceptADRRequest) (*domain.ADR, error) {
	return s.transitionADRStatus(ctx, req.Caller, req.ProjectID, req.ADRID, req.ExpectedRevision, domain.ADRStatusAccepted, domain.ActionAcceptADR, "adr.accept", req.DryRun)
}

// RejectADR transitions a "proposed" ADR to the immutable "rejected" status (harness only).
func (s *AppService) RejectADR(ctx context.Context, req RejectADRRequest) (*domain.ADR, error) {
	return s.transitionADRStatus(ctx, req.Caller, req.ProjectID, req.ADRID, req.ExpectedRevision, domain.ADRStatusRejected, domain.ActionRejectADR, "adr.reject", req.DryRun)
}

func (s *AppService) transitionADRStatus(
	ctx context.Context,
	caller Caller,
	projectID string,
	adrID string,
	expectedRevision string,
	targetStatus domain.ADRStatus,
	action domain.Action,
	auditAction string,
	dryRun bool,
) (*domain.ADR, error) {
	if err := caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(caller.Role, action); err != nil {
		return nil, err
	}
	if strings.TrimSpace(expectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}

	uid, err := domain.NewEntityUID(projectID, domain.EntityTypeADR, adrID)
	if err != nil {
		return nil, err
	}
	uidStr := uid.String()

	unlock := s.locks.LockEntity(uidStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(projectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, caller.Role, action); err != nil {
		return nil, err
	}

	adr, _, err := s.repo.ReadADR(projectID, adrID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uidStr, expectedRevision, adr.Revision); err != nil {
		return nil, err
	}
	if err := domain.ValidateADRTransition(caller.Role, adr.Status, targetStatus, uidStr); err != nil {
		return nil, err
	}

	prevStatus := adr.Status
	prevRev := adr.Revision
	now := s.now()
	adr.Status = targetStatus
	adr.UpdatedAt = now

	if dryRun {
		raw, err := markdown.FormatADR(adr)
		if err != nil {
			return nil, err
		}
		adr.Revision = markdown.ComputeRevision(raw)
		return adr, nil
	}

	newRev, writtenRel, err := s.repo.WriteADR(adr)
	if err != nil {
		return nil, err
	}

	rec, err := s.buildEntityRecordFromDisk(writtenRel, proj.Prefix)
	if err != nil {
		s.indexer.MarkDirty(writtenRel)
		return adr, domain.NewIndexDirtyError(newRev, fmt.Sprintf("ADR saved to disk, but record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{writtenRel}, newRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     caller.Actor,
		Role:      caller.Role,
		RunID:     caller.RunID,
		Action:    auditAction,
		EntityUID: uidStr,
		PrevRev:   prevRev,
		NewRev:    newRev,
		Details: map[string]any{
			"from": string(prevStatus),
			"to":   string(targetStatus),
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   adr.Project,
		EntityUID: uidStr,
		Actor:     caller.Actor,
		RunID:     caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeADR),
			"revision":    newRev,
			"action":      auditAction,
			"from":        string(prevStatus),
			"status":      string(targetStatus),
		},
	})

	if indexErr != nil {
		return adr, indexErr
	}
	return adr, nil
}

// SupersedeADR creates a new "accepted" ADR that supersedes an existing "accepted" ADR
// and transitions the old ADR to "superseded" with reciprocal supersedes/superseded_by links.
//
// Lock order: projectMutex(projectID) -> entityMutex(oldADR_UID).
// Disk write order: ADR-NEW.md first, then ADR-OLD.md.
// SQLite update: both entities are committed in a single SQLite transaction.
func (s *AppService) SupersedeADR(ctx context.Context, req SupersedeADRRequest) (*SupersedeADRResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionSupersedeADR); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedRevision) == "" {
		return nil, domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, domain.NewValidationError("title", "empty", "new ADR title must not be empty")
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

	oldUID, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeADR, req.OldADRID)
	if err != nil {
		return nil, err
	}
	oldUIDStr := oldUID.String()

	// Canonical lock order: projectMutex -> oldADRMutex.
	unlock := s.locks.LockProjectAndEntity(req.ProjectID, oldUIDStr)
	defer unlock()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionSupersedeADR); err != nil {
		return nil, err
	}

	// Idempotent deduplication if the superseding ADR's external reference was already created.
	if extSrc != nil && extID != nil {
		_, existingLocalID, err := s.db.FindEntityByExternalRef(ctx, req.ProjectID, domain.EntityTypeADR, *extSrc, *extID)
		if err != nil {
			return nil, err
		}
		if existingLocalID != "" {
			if existingNew, _, readNewErr := s.repo.ReadADR(req.ProjectID, existingLocalID); readNewErr == nil {
				if existingOld, _, readOldErr := s.repo.ReadADR(req.ProjectID, req.OldADRID); readOldErr == nil {
					return &SupersedeADRResult{OldADR: existingOld, NewADR: existingNew}, nil
				}
			}
		}
	}

	oldADR, _, err := s.repo.ReadADR(req.ProjectID, req.OldADRID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(oldUIDStr, req.ExpectedRevision, oldADR.Revision); err != nil {
		return nil, err
	}
	if err := domain.ValidateADRTransition(req.Caller.Role, oldADR.Status, domain.ADRStatusSuperseded, oldUIDStr); err != nil {
		return nil, err
	}

	supersedesRef := oldADR.ID
	if req.DryRun {
		previewID := fsrepo.FormatADRID(s.repo.CurrentADRSeq(req.ProjectID) + 1)
		previewNew := &domain.ADR{
			ID:             previewID,
			Project:        req.ProjectID,
			Title:          title,
			Status:         domain.ADRStatusAccepted,
			Supersedes:     &supersedesRef,
			SupersededBy:   nil,
			ExternalSource: extSrc,
			ExternalID:     extID,
			Body:           req.Body,
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
		}
		rawNew, err := markdown.FormatADR(previewNew)
		if err != nil {
			return nil, err
		}
		previewNew.Revision = markdown.ComputeRevision(rawNew)

		supBy := previewID
		oldADR.Status = domain.ADRStatusSuperseded
		oldADR.SupersededBy = &supBy
		if req.CreatedAt == nil && req.UpdatedAt == nil {
			oldADR.UpdatedAt = auditNow
		} else if updatedAt.After(oldADR.UpdatedAt) {
			oldADR.UpdatedAt = updatedAt
		}
		rawOld, err := markdown.FormatADR(oldADR)
		if err != nil {
			return nil, err
		}
		oldADR.Revision = markdown.ComputeRevision(rawOld)
		return &SupersedeADRResult{OldADR: oldADR, NewADR: previewNew}, nil
	}

	newADRID, err := s.repo.NextADRID(req.ProjectID)
	if err != nil {
		return nil, err
	}

	now := auditNow
	newADR := &domain.ADR{
		ID:             newADRID,
		Project:        req.ProjectID,
		Title:          title,
		Status:         domain.ADRStatusAccepted,
		Supersedes:     &supersedesRef,
		SupersededBy:   nil,
		ExternalSource: extSrc,
		ExternalID:     extID,
		Body:           req.Body,
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
	}

	// Step 1: Write ADR-NEW.md atomically first.
	newADRRev, newADRRel, err := s.repo.WriteADR(newADR)
	if err != nil {
		return nil, err
	}

	// Step 2: Update and write ADR-OLD.md atomically second.
	oldPrevRev := oldADR.Revision
	supersededByRef := newADR.ID
	oldADR.Status = domain.ADRStatusSuperseded
	oldADR.SupersededBy = &supersededByRef
	if req.CreatedAt == nil && req.UpdatedAt == nil {
		oldADR.UpdatedAt = now
	} else if updatedAt.After(oldADR.UpdatedAt) {
		oldADR.UpdatedAt = updatedAt
	}

	oldADRRev, oldADRRel, err := s.repo.WriteADR(oldADR)
	if err != nil {
		s.indexer.MarkDirty(newADRRel)
		return nil, err
	}

	result := &SupersedeADRResult{
		OldADR: oldADR,
		NewADR: newADR,
	}

	dirtyPaths := []string{newADRRel, oldADRRel}
	newRec, err := s.buildEntityRecordFromDisk(newADRRel, proj.Prefix)
	if err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		return result, domain.NewIndexDirtyError(newADRRev, fmt.Sprintf("ADRs saved to disk, but new ADR record build failed: %v", err))
	}
	oldRec, err := s.buildEntityRecordFromDisk(oldADRRel, proj.Prefix)
	if err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		return result, domain.NewIndexDirtyError(newADRRev, fmt.Sprintf("ADRs saved to disk, but old ADR record build failed: %v", err))
	}

	// Step 3: Commit both ADRs into SQLite in a single transaction.
	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{newRec, oldRec}, dirtyPaths, newADRRev)

	newUIDStr := newADR.UID().String()
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.create",
		EntityUID: newUIDStr,
		NewRev:    newADRRev,
		Details: map[string]any{
			"status":     string(newADR.Status),
			"supersedes": oldADR.ID,
		},
	})
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.supersede",
		EntityUID: oldUIDStr,
		PrevRev:   oldPrevRev,
		NewRev:    oldADRRev,
		Details: map[string]any{
			"from":          string(domain.ADRStatusAccepted),
			"to":            string(domain.ADRStatusSuperseded),
			"superseded_by": newADR.ID,
			"new_adr_uid":   newUIDStr,
			"new_adr_rev":   newADRRev,
		},
	})

	s.publishEvent(audit.Event{
		Type:      audit.EventEntityCreated,
		Timestamp: now,
		Project:   newADR.Project,
		EntityUID: newUIDStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeADR),
			"revision":    newADRRev,
			"action":      "adr.supersede",
			"status":      string(newADR.Status),
			"supersedes":  oldADR.ID,
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   oldADR.Project,
		EntityUID: oldUIDStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type":   string(domain.EntityTypeADR),
			"revision":      oldADRRev,
			"action":        "adr.supersede",
			"from":          string(domain.ADRStatusAccepted),
			"status":        string(oldADR.Status),
			"superseded_by": newADR.ID,
		},
	})

	if indexErr != nil {
		return result, indexErr
	}
	return result, nil
}

// LinkADRSupersede retroactively connects two already-created ADRs in the same project so that
// NewADRID supersedes OldADRID (harness only). OldADRID must be "accepted" without an existing
// superseded_by link; NewADRID must be "proposed" or "accepted" without an existing supersedes link.
func (s *AppService) LinkADRSupersede(ctx context.Context, req LinkADRSupersedeRequest) (*SupersedeADRResult, error) {
	if err := req.Caller.Validate(); err != nil {
		return nil, err
	}
	if err := domain.CheckRolePermission(req.Caller.Role, domain.ActionLinkADRSupersede); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ExpectedOldRevision) == "" {
		return nil, domain.NewValidationError("expected_old_revision", "empty", "expected_old_revision must not be empty")
	}
	if strings.TrimSpace(req.ExpectedNewRevision) == "" {
		return nil, domain.NewValidationError("expected_new_revision", "empty", "expected_new_revision must not be empty")
	}

	oldUID, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeADR, req.OldADRID)
	if err != nil {
		return nil, err
	}
	newUID, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeADR, req.NewADRID)
	if err != nil {
		return nil, err
	}
	if oldUID.LocalID == newUID.LocalID {
		return nil, domain.NewValidationError("new_adr_id", "self_supersede", "an ADR cannot supersede itself")
	}

	oldUIDStr := oldUID.String()
	newUIDStr := newUID.String()

	// Canonical lock order: projectMutex -> lexicographically ordered entity mutexes.
	unlockProj := s.locks.LockProject(req.ProjectID)
	defer unlockProj()

	firstUID, secondUID := oldUIDStr, newUIDStr
	if firstUID > secondUID {
		firstUID, secondUID = secondUID, firstUID
	}
	unlockFirst := s.locks.LockEntity(firstUID)
	defer unlockFirst()
	unlockSecond := s.locks.LockEntity(secondUID)
	defer unlockSecond()

	proj, _, err := s.repo.ReadProject(req.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckProjectMutationAllowed(proj.Status, req.Caller.Role, domain.ActionLinkADRSupersede); err != nil {
		return nil, err
	}

	oldADR, _, err := s.repo.ReadADR(req.ProjectID, oldUID.LocalID)
	if err != nil {
		return nil, err
	}
	newADR, _, err := s.repo.ReadADR(req.ProjectID, newUID.LocalID)
	if err != nil {
		return nil, err
	}

	if err := checkRevision(oldUIDStr, req.ExpectedOldRevision, oldADR.Revision); err != nil {
		return nil, err
	}
	if err := checkRevision(newUIDStr, req.ExpectedNewRevision, newADR.Revision); err != nil {
		return nil, err
	}

	// Idempotent check if already linked in this exact pair.
	if oldADR.Status == domain.ADRStatusSuperseded && oldADR.SupersededBy != nil && *oldADR.SupersededBy == newADR.ID &&
		newADR.Supersedes != nil && *newADR.Supersedes == oldADR.ID {
		return &SupersedeADRResult{OldADR: oldADR, NewADR: newADR}, nil
	}

	if err := domain.ValidateADRTransition(req.Caller.Role, oldADR.Status, domain.ADRStatusSuperseded, oldUIDStr); err != nil {
		return nil, err
	}
	if oldADR.SupersededBy != nil && strings.TrimSpace(*oldADR.SupersededBy) != "" {
		return nil, domain.NewPreconditionFailedError(
			"already_superseded",
			map[string]any{"old_adr_id": oldADR.ID, "superseded_by": *oldADR.SupersededBy},
			fmt.Sprintf("ADR %s is already superseded by %s", oldADR.ID, *oldADR.SupersededBy),
		)
	}
	if newADR.Status != domain.ADRStatusProposed && newADR.Status != domain.ADRStatusAccepted {
		return nil, domain.NewInvalidTransitionError(
			string(newADR.Status),
			string(domain.ADRStatusAccepted),
			[]string{string(domain.ADRStatusProposed), string(domain.ADRStatusAccepted)},
			fmt.Sprintf("superseding ADR %s must be in proposed or accepted status, got %q", newADR.ID, newADR.Status),
		)
	}
	if newADR.Supersedes != nil && strings.TrimSpace(*newADR.Supersedes) != "" {
		return nil, domain.NewPreconditionFailedError(
			"already_supersedes",
			map[string]any{"new_adr_id": newADR.ID, "supersedes": *newADR.Supersedes},
			fmt.Sprintf("ADR %s already supersedes %s", newADR.ID, *newADR.Supersedes),
		)
	}

	// Prevent supersede cycles (e.g. ADR-001 supersedes ADR-002 and caller links ADR-002 supersedes ADR-001).
	visited := map[string]bool{newADR.ID: true}
	cur := oldADR
	for cur != nil && cur.Supersedes != nil && strings.TrimSpace(*cur.Supersedes) != "" {
		ancUID, ancErr := normalizeLocalADRRef(req.ProjectID, *cur.Supersedes, "supersedes")
		if ancErr != nil {
			break
		}
		if visited[ancUID.LocalID] {
			return nil, domain.NewValidationError("supersedes", "supersede_cycle", fmt.Sprintf("linking %s -> %s would create a supersede cycle", newADR.ID, oldADR.ID))
		}
		visited[ancUID.LocalID] = true
		anc, _, readErr := s.repo.ReadADR(req.ProjectID, ancUID.LocalID)
		if readErr != nil {
			break
		}
		cur = anc
	}

	now := s.now()
	oldPrevRev := oldADR.Revision
	newPrevRev := newADR.Revision
	newPrevStatus := newADR.Status

	supersedesRef := oldADR.ID
	supersededByRef := newADR.ID
	newADR.Status = domain.ADRStatusAccepted
	newADR.Supersedes = &supersedesRef
	newADR.UpdatedAt = now

	oldADR.Status = domain.ADRStatusSuperseded
	oldADR.SupersededBy = &supersededByRef
	oldADR.UpdatedAt = now

	if req.DryRun {
		rawNew, err := markdown.FormatADR(newADR)
		if err != nil {
			return nil, err
		}
		newADR.Revision = markdown.ComputeRevision(rawNew)

		rawOld, err := markdown.FormatADR(oldADR)
		if err != nil {
			return nil, err
		}
		oldADR.Revision = markdown.ComputeRevision(rawOld)
		return &SupersedeADRResult{OldADR: oldADR, NewADR: newADR}, nil
	}

	newADRRev, newADRRel, err := s.repo.WriteADR(newADR)
	if err != nil {
		return nil, err
	}
	oldADRRev, oldADRRel, err := s.repo.WriteADR(oldADR)
	if err != nil {
		s.indexer.MarkDirty(newADRRel)
		return nil, err
	}

	result := &SupersedeADRResult{OldADR: oldADR, NewADR: newADR}
	dirtyPaths := []string{newADRRel, oldADRRel}

	newRec, err := s.buildEntityRecordFromDisk(newADRRel, proj.Prefix)
	if err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		return result, domain.NewIndexDirtyError(newADRRev, fmt.Sprintf("ADRs saved to disk, but new ADR record build failed: %v", err))
	}
	oldRec, err := s.buildEntityRecordFromDisk(oldADRRel, proj.Prefix)
	if err != nil {
		for _, p := range dirtyPaths {
			s.indexer.MarkDirty(p)
		}
		return result, domain.NewIndexDirtyError(newADRRev, fmt.Sprintf("ADRs saved to disk, but old ADR record build failed: %v", err))
	}

	indexErr := s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{newRec, oldRec}, dirtyPaths, newADRRev)

	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.link_supersede",
		EntityUID: newUIDStr,
		PrevRev:   newPrevRev,
		NewRev:    newADRRev,
		Details: map[string]any{
			"from":       string(newPrevStatus),
			"to":         string(newADR.Status),
			"supersedes": oldADR.ID,
		},
	})
	s.recordAudit(ctx, domain.AuditEvent{
		Timestamp: now,
		Actor:     req.Caller.Actor,
		Role:      req.Caller.Role,
		RunID:     req.Caller.RunID,
		Action:    "adr.supersede",
		EntityUID: oldUIDStr,
		PrevRev:   oldPrevRev,
		NewRev:    oldADRRev,
		Details: map[string]any{
			"from":          string(domain.ADRStatusAccepted),
			"to":            string(domain.ADRStatusSuperseded),
			"superseded_by": newADR.ID,
			"new_adr_uid":   newUIDStr,
			"new_adr_rev":   newADRRev,
		},
	})

	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   newADR.Project,
		EntityUID: newUIDStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type": string(domain.EntityTypeADR),
			"revision":    newADRRev,
			"action":      "adr.link_supersede",
			"status":      string(newADR.Status),
			"supersedes":  oldADR.ID,
		},
	})
	s.publishEvent(audit.Event{
		Type:      audit.EventEntityUpdated,
		Timestamp: now,
		Project:   oldADR.Project,
		EntityUID: oldUIDStr,
		Actor:     req.Caller.Actor,
		RunID:     req.Caller.RunID,
		Payload: map[string]any{
			"entity_type":   string(domain.EntityTypeADR),
			"revision":      oldADRRev,
			"action":        "adr.supersede",
			"from":          string(domain.ADRStatusAccepted),
			"status":        string(oldADR.Status),
			"superseded_by": newADR.ID,
		},
	})

	if indexErr != nil {
		return result, indexErr
	}
	return result, nil
}

func normalizeLocalADRRef(projectID, rawRef, field string) (domain.EntityUID, error) {
	ref := strings.TrimSpace(rawRef)
	if strings.Contains(ref, ":") {
		uid, err := domain.ParseEntityUID(ref)
		if err != nil {
			return domain.EntityUID{}, err
		}
		if uid.Type != domain.EntityTypeADR {
			return domain.EntityUID{}, domain.NewValidationError(field, "invalid_target_type", fmt.Sprintf("%s %q must reference an ADR", field, rawRef))
		}
		if uid.Project != projectID {
			return domain.EntityUID{}, domain.NewValidationError(field, "cross_project_supersede", fmt.Sprintf("%s %q must belong to project %q", field, rawRef, projectID))
		}
		return uid, nil
	}
	return domain.NewEntityUID(projectID, domain.EntityTypeADR, ref)
}
