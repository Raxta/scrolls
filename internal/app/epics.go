package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

type CreateEpicRequest struct {
	Caller         Caller            `json:"caller"`
	ProjectID      string            `json:"project_id"`
	Title          string            `json:"title"`
	Body           string            `json:"body,omitempty"`
	Status         domain.EpicStatus `json:"status,omitempty"`
	DependsOn      []string          `json:"depends_on,omitempty"`
	RelatedDocs    []string          `json:"related_docs,omitempty"`
	RelatedADRs    []string          `json:"related_adrs,omitempty"`
	ExternalSource *string           `json:"external_source,omitempty"`
	ExternalID     *string           `json:"external_id,omitempty"`
	SourcePath     *string           `json:"source_path,omitempty"`
	CreatedAt      *time.Time        `json:"created_at,omitempty"`
	UpdatedAt      *time.Time        `json:"updated_at,omitempty"`
	DryRun         bool              `json:"dry_run,omitempty"`
}

type UpdateEpicRequest struct {
	Caller           Caller    `json:"caller"`
	ProjectID        string    `json:"project_id"`
	EpicID           string    `json:"epic_id"`
	ExpectedRevision string    `json:"expected_revision"`
	Title            *string   `json:"title,omitempty"`
	Body             *string   `json:"body,omitempty"`
	DependsOn        *[]string `json:"depends_on,omitempty"`
	RelatedDocs      *[]string `json:"related_docs,omitempty"`
	RelatedADRs      *[]string `json:"related_adrs,omitempty"`
	DryRun           bool      `json:"dry_run,omitempty"`
}

type UpdateEpicStatusRequest struct {
	Caller           Caller            `json:"caller"`
	ProjectID        string            `json:"project_id"`
	EpicID           string            `json:"epic_id"`
	ExpectedRevision string            `json:"expected_revision"`
	Status           domain.EpicStatus `json:"status"`
	Reason           string            `json:"reason,omitempty"`
	DryRun           bool              `json:"dry_run,omitempty"`
}

type UpdateEpicStatusResult struct {
	*domain.Epic
	OpenTicketUIDs    []string `json:"open_ticket_uids"`
	DependentEpicUIDs []string `json:"dependent_epic_uids"`
}

func (s *AppService) CreateEpic(ctx context.Context, req CreateEpicRequest) (*domain.Epic, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	project, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionCreateEpic)
	if err != nil {
		return nil, err
	}

	epic := &domain.Epic{
		Project: req.ProjectID, Title: strings.TrimSpace(req.Title), Body: req.Body, Status: req.Status,
		ID:         fsrepo.FormatEpicID(s.repo.CurrentEpicSeq(req.ProjectID) + 1),
		SourcePath: req.SourcePath,
	}
	if epic.Status == "" {
		epic.Status = domain.EpicStatusPlanned
	}
	if err := domain.ValidateEpicCreate(req.Caller.Role, project, *epic); err != nil {
		return nil, err
	}
	now := s.now()
	epic.CreatedAt, epic.UpdatedAt, err = resolveCreateTimestamps(req.Caller.Role, now, req.CreatedAt, req.UpdatedAt)
	if err != nil {
		return nil, err
	}
	epic.ExternalSource, epic.ExternalID, err = domain.NormalizeExternalRef(req.ExternalSource, req.ExternalID)
	if err != nil {
		return nil, err
	}
	if epic.ExternalID != nil {
		if err := s.indexer.CheckEpicIndex(epic.Project); err != nil {
			return nil, err
		}
		_, id, err := s.db.FindEntityByExternalRef(ctx, epic.Project, domain.EntityTypeEpic, *epic.ExternalSource, *epic.ExternalID)
		if err != nil {
			return nil, err
		}
		if id != "" {
			existing, _, err := s.repo.ReadEpic(epic.Project, id)
			return existing, err
		}
	}
	// WriteEpic observes the ID only after a successful write. Check the path
	// in case a file appeared outside the service since the last counter scan.
	rel, err := fsrepo.EntityRelPath(epic.UID())
	if err != nil {
		return nil, err
	}
	if exists, err := s.repo.Exists(rel); err != nil {
		return nil, err
	} else if exists {
		return nil, domain.NewConflictError(epic.UID().String(), "", "epic file already exists")
	}
	if err := s.setEpicLinks(ctx, epic, &req.DependsOn, &req.RelatedDocs, &req.RelatedADRs); err != nil {
		return nil, err
	}
	return s.saveEpic(ctx, req.Caller, epic, req.DryRun, now, "epic.create", map[string]any{"status": epic.Status})
}

func localEpicDependencies(project string, refs []string) []string {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = strings.TrimPrefix(ref, project+":epic:")
	}
	return ids
}

func (s *AppService) setEpicLinks(ctx context.Context, epic *domain.Epic, deps, docs, adrs *[]string) error {
	var err error
	if deps != nil {
		epic.DependsOn = localEpicDependencies(epic.Project, *deps)
		if len(epic.DependsOn) > 0 {
			if err := s.indexer.CheckEpicIndex(epic.Project); err != nil {
				return err
			}
			graph, err := s.db.LoadEpicGraph(ctx, epic.Project)
			if err != nil {
				return err
			}
			if err := domain.ValidateEpicDependencyUpdate(*epic, graph.Dependencies, graph.Statuses); err != nil {
				return err
			}
		}
	}
	if docs != nil {
		epic.RelatedDocs, err = s.validateMaterialRefs(epic.Project, *docs, domain.EntityTypeDoc, "related_docs")
		if err != nil {
			return err
		}
	}
	if adrs != nil {
		epic.RelatedADRs, err = s.validateADRRefs(epic.Project, *adrs)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *AppService) readEpicForUpdate(caller Caller, action domain.Action, project, id, revision string) (*domain.Epic, error) {
	if _, err := s.projectForMutation(caller, project, action); err != nil {
		return nil, err
	}
	epic, _, err := s.repo.ReadEpic(project, id)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(epic.UID().String(), revision, epic.Revision); err != nil {
		return nil, err
	}
	return epic, nil
}

func (s *AppService) UpdateEpic(ctx context.Context, req UpdateEpicRequest) (*domain.Epic, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	epic, err := s.readEpicForUpdate(req.Caller, domain.ActionUpdateEpic, req.ProjectID, req.EpicID, req.ExpectedRevision)
	if err != nil {
		return nil, err
	}
	if req.Title == nil && req.Body == nil && req.DependsOn == nil && req.RelatedDocs == nil && req.RelatedADRs == nil {
		return nil, domain.NewValidationError("fields", "empty", "at least one epic field must be provided")
	}
	if req.Title != nil {
		epic.Title = strings.TrimSpace(*req.Title)
	}
	if req.Body != nil {
		epic.Body = *req.Body
	}
	if err := s.setEpicLinks(ctx, epic, req.DependsOn, req.RelatedDocs, req.RelatedADRs); err != nil {
		return nil, err
	}
	epic.UpdatedAt = s.now()
	return s.saveEpic(ctx, req.Caller, epic, req.DryRun, epic.UpdatedAt, "epic.update", map[string]any{"status": epic.Status})
}

func (s *AppService) UpdateEpicStatus(ctx context.Context, req UpdateEpicStatusRequest) (*UpdateEpicStatusResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	epic, err := s.readEpicForUpdate(req.Caller, domain.ActionUpdateEpicStatus, req.ProjectID, req.EpicID, req.ExpectedRevision)
	if err != nil {
		return nil, err
	}
	if err := s.indexer.CheckEpicIndex(epic.Project); err != nil {
		return nil, err
	}
	graph, err := s.db.LoadEpicGraph(ctx, epic.Project)
	if err != nil {
		return nil, err
	}
	tickets, err := s.db.EpicTicketStatuses(ctx, epic.UID())
	if err != nil {
		return nil, err
	}

	result := &UpdateEpicStatusResult{Epic: epic, OpenTicketUIDs: []string{}, DependentEpicUIDs: []string{}}
	dependents := make(map[string]domain.EpicStatus)
	for id, deps := range graph.Dependencies {
		if slices.Contains(deps, epic.ID) {
			dependents[id] = graph.Statuses[id]
			result.DependentEpicUIDs = append(result.DependentEpicUIDs, domain.Epic{Project: epic.Project, ID: id}.UID().String())
		}
	}
	for id, status := range tickets {
		if status != domain.TicketStatusDone && status != domain.TicketStatusCanceled {
			result.OpenTicketUIDs = append(result.OpenTicketUIDs, domain.Ticket{Project: epic.Project, ID: id}.UID().String())
		}
	}
	slices.Sort(result.OpenTicketUIDs)
	slices.Sort(result.DependentEpicUIDs)
	goal, criteria := markdown.EpicDescription(epic.Body)
	transition := domain.EpicTransitionContext{
		Role: req.Caller.Role, Epic: *epic, To: req.Status, Reason: req.Reason, Goal: goal, CompletionCriteria: criteria,
		DependencyStatuses: graph.Statuses, DependentStatuses: dependents, TicketStatuses: tickets,
	}
	transition.Epic.DependsOn = localEpicDependencies(epic.Project, epic.DependsOn)
	if err := domain.ValidateEpicTransition(transition); err != nil {
		if de, ok := domain.AsDomainError(err); ok {
			de.Details["open_ticket_uids"] = result.OpenTicketUIDs
			de.Details["dependent_epic_uids"] = result.DependentEpicUIDs
		}
		return nil, err
	}
	details := map[string]any{"from": epic.Status, "to": req.Status, "reason": strings.TrimSpace(req.Reason)}
	epic.Status = req.Status
	epic.UpdatedAt = s.now()
	result.Epic, err = s.saveEpic(ctx, req.Caller, epic, req.DryRun, epic.UpdatedAt, "epic.set_status", details)
	if result.Epic == nil {
		return nil, err
	}
	return result, err
}

func (s *AppService) saveEpic(ctx context.Context, caller Caller, epic *domain.Epic, dryRun bool, now time.Time, action string, details map[string]any) (*domain.Epic, error) {
	if dryRun {
		data, err := markdown.FormatEpic(epic)
		if err != nil {
			return nil, err
		}
		epic.Revision = markdown.ComputeRevision(data)
		return epic, nil
	}
	prev := epic.Revision
	rev, rel, err := s.repo.WriteEpic(epic)
	if err != nil {
		return nil, err
	}
	rec, err := s.buildEntityRecordFromDisk(rel, "")
	if err != nil {
		s.indexer.MarkDirty(rel)
		err = domain.NewIndexDirtyError(rev, fmt.Sprintf("epic saved to disk, but record build failed: %v", err))
	} else {
		err = s.indexEntitiesOrMarkDirty(ctx, []sqlite.EntityRecord{rec}, []string{rel}, rev)
	}
	uid := epic.UID().String()
	s.recordAudit(ctx, domain.AuditEvent{Timestamp: now, Actor: caller.Actor, Role: caller.Role, RunID: caller.RunID,
		Action: action, EntityUID: uid, PrevRev: prev, NewRev: rev, Details: details})
	eventType := audit.EventEntityUpdated
	if prev == "" {
		eventType = audit.EventEntityCreated
	}
	s.publishEvent(audit.Event{Type: eventType, Timestamp: now, Project: epic.Project, EntityUID: uid, Actor: caller.Actor, RunID: caller.RunID,
		Payload: map[string]any{"entity_type": "epic", "action": action, "revision": rev, "status": string(epic.Status)}})
	return epic, err
}
