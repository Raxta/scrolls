package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

// A nil *string alone cannot distinguish an omitted field from JSON null.
func (r *CreateTicketRequest) UnmarshalJSON(data []byte) error {
	type plain CreateTicketRequest
	var v struct {
		*plain
		EpicID json.RawMessage `json:"epic_id"`
	}
	v.plain = (*plain)(r)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	r.EpicIDSet = v.EpicID != nil
	if r.EpicIDSet {
		return json.Unmarshal(v.EpicID, &r.EpicID)
	}
	return nil
}

func (r *UpdateTicketFieldsRequest) UnmarshalJSON(data []byte) error {
	type plain UpdateTicketFieldsRequest
	var v struct {
		*plain
		EpicID json.RawMessage `json:"epic_id"`
	}
	v.plain = (*plain)(r)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	r.EpicIDSet = v.EpicID != nil
	if r.EpicIDSet {
		return json.Unmarshal(v.EpicID, &r.EpicID)
	}
	return nil
}

// ticketEpicChange runs under the project lock. A batch shares the status cache.
func (s *AppService) ticketEpicChange(caller Caller, project string, from, to *string, statuses map[string]domain.EpicStatus) (*string, error) {
	if to != nil {
		id := strings.TrimPrefix(*to, project+":epic:")
		to = &id
	}
	for _, id := range []*string{from, to} {
		if id == nil {
			continue
		}
		if _, ok := statuses[*id]; ok {
			continue
		}
		epic, _, err := s.repo.ReadEpic(project, *id)
		if err != nil {
			return nil, err
		}
		statuses[*id] = epic.Status
	}
	return to, domain.ValidateTicketEpicChange(caller.Role, project, from, to, statuses)
}

type TicketEpicAssignment struct {
	TicketUID        string  `json:"ticket_uid"`
	ExpectedRevision string  `json:"expected_revision"`
	EpicID           *string `json:"epic_id"`
}

func (a *TicketEpicAssignment) UnmarshalJSON(data []byte) error {
	type plain TicketEpicAssignment
	var v struct {
		*plain
		EpicID json.RawMessage `json:"epic_id"`
	}
	v.plain = (*plain)(a)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v.EpicID == nil {
		return domain.NewValidationError("epic_id", "missing", "each assignment requires an epic ID or null")
	}
	return json.Unmarshal(v.EpicID, &a.EpicID)
}

type AssignTicketsEpicRequest struct {
	Caller      Caller                 `json:"caller"`
	ProjectID   string                 `json:"project_id"`
	Assignments []TicketEpicAssignment `json:"assignments"`
	DryRun      bool                   `json:"dry_run,omitempty"`
}

type TicketEpicResult struct {
	TicketUID string  `json:"ticket_uid"`
	Revision  string  `json:"revision"`
	EpicID    *string `json:"epic_id"`
}

func (s *AppService) AssignTicketsEpic(ctx context.Context, req AssignTicketsEpicRequest) ([]TicketEpicResult, error) {
	unlock := s.locks.LockProject(req.ProjectID)
	defer unlock()
	if _, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionAssignTicketsEpic); err != nil {
		return nil, err
	}
	if len(req.Assignments) == 0 {
		return nil, domain.NewValidationError("assignments", "empty", "at least one assignment is required")
	}

	seen := make(map[string]bool)
	uids := make([]string, len(req.Assignments))
	ids := make([]string, len(req.Assignments))
	for i, a := range req.Assignments {
		uid, err := domain.ParseEntityUID(a.TicketUID)
		if err != nil {
			return nil, err
		}
		if uid.Type != domain.EntityTypeTicket || uid.Project != req.ProjectID {
			return nil, domain.NewValidationError("ticket_uid", "invalid_target", "expected a ticket UID from this project")
		}
		if seen[a.TicketUID] {
			return nil, domain.NewValidationError("ticket_uid", "duplicate_ticket", "a ticket can only be assigned once")
		}
		seen[a.TicketUID] = true
		uids[i], ids[i] = a.TicketUID, uid.LocalID
	}
	unlockTickets := s.locks.LockEntities(uids...)
	defer unlockTickets()

	statuses := make(map[string]domain.EpicStatus)
	now := s.now()
	changes := make([]ticketFieldChange, 0, len(uids))
	results := make([]TicketEpicResult, len(uids))
	for i, a := range req.Assignments {
		ticket, original, err := s.repo.ReadTicket(req.ProjectID, ids[i])
		if err != nil {
			return nil, err
		}
		if err := checkRevision(a.TicketUID, a.ExpectedRevision, ticket.Revision); err != nil {
			return nil, err
		}
		from := ticket.EpicID
		ticket.EpicID, err = s.ticketEpicChange(req.Caller, req.ProjectID, from, a.EpicID, statuses)
		if err != nil {
			return nil, err
		}
		if !sameEpic(from, ticket.EpicID) {
			change, err := prepareTicketFields(ticket, original, from, now)
			if err != nil {
				return nil, err
			}
			changes = append(changes, change)
		}
		results[i] = TicketEpicResult{TicketUID: a.TicketUID, Revision: ticket.Revision, EpicID: ticket.EpicID}
	}
	if req.DryRun || len(changes) == 0 {
		return results, nil
	}
	err := s.saveTicketFields(ctx, req.Caller, changes, []string{"epic_id"}, "ticket.assign_epic")
	if err != nil {
		de, ok := domain.AsDomainError(err)
		if !ok || de.Code != domain.ErrCodeIndexDirty {
			return nil, err
		}
		de.Details["tickets"] = results
	}
	return results, err
}

func sameEpic(a, b *string) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

type ticketFieldChange struct {
	ticket         *domain.Ticket
	linkedCommits  []domain.TicketCommit
	path, prevRev  string
	prevEpicID     *string
	original, data []byte
}

func prepareTicketFields(ticket *domain.Ticket, original []byte, from *string, now time.Time) (ticketFieldChange, error) {
	ticket.UpdatedAt = now
	data, err := markdown.FormatTicketFields(ticket, original)
	if err != nil {
		return ticketFieldChange{}, err
	}
	return ticketChange(ticket, original, data, from)
}

func ticketChange(ticket *domain.Ticket, original, data []byte, from *string) (ticketFieldChange, error) {
	rel, err := fsrepo.EntityRelPath(ticket.UID())
	if err != nil {
		return ticketFieldChange{}, err
	}
	change := ticketFieldChange{ticket: ticket, path: rel, prevRev: ticket.Revision, prevEpicID: from, original: original, data: data}
	ticket.Revision = markdown.ComputeRevision(data)
	return change, nil
}

// All revisions, membership rules and serialized files have been checked before
// the first rename. Publish only after the whole batch has reached disk.
func (s *AppService) saveTicketFields(ctx context.Context, caller Caller, changes []ticketFieldChange, fields []string, action string) error {
	paths := make([]string, len(changes))
	for i, c := range changes {
		paths[i] = c.path
		if err := s.repo.WriteFileAtomic(c.path, c.data); err != nil {
			for _, prev := range changes[:i] {
				if restoreErr := s.repo.WriteFileAtomic(prev.path, prev.original); restoreErr != nil {
					s.indexer.MarkDirty(prev.path)
					err = errors.Join(err, fmt.Errorf("restore %s: %w", prev.path, restoreErr))
				}
			}
			return err
		}
	}
	records := make([]sqlite.EntityRecord, len(changes))
	var indexErr error
	for i, path := range paths {
		rec, err := s.buildEntityRecordFromDisk(path, "")
		if err != nil {
			for _, p := range paths {
				s.indexer.MarkDirty(p)
			}
			indexErr = domain.NewIndexDirtyError(changes[i].ticket.Revision, fmt.Sprintf("tickets saved to disk, but record build failed: %v", err))
			break
		}
		records[i] = rec
	}
	if indexErr == nil {
		indexErr = s.indexEntitiesOrMarkDirty(ctx, records, paths, changes[0].ticket.Revision)
	}
	for _, c := range changes {
		t := c.ticket
		uid := t.UID().String()
		details := map[string]any{"fields": fields}
		if len(c.linkedCommits) > 0 {
			details["commits"] = c.linkedCommits
		}
		if c.prevEpicID != nil || t.EpicID != nil {
			details["previous_epic_id"], details["epic_id"] = c.prevEpicID, t.EpicID
		}
		s.recordAudit(ctx, domain.AuditEvent{Timestamp: t.UpdatedAt, Actor: caller.Actor, Role: caller.Role, RunID: caller.RunID,
			Action: action, EntityUID: uid, PrevRev: c.prevRev, NewRev: t.Revision, Details: details})
		s.publishEvent(audit.Event{Type: audit.EventEntityUpdated, Timestamp: t.UpdatedAt, Project: t.Project, EntityUID: uid, Actor: caller.Actor, RunID: caller.RunID,
			Payload: map[string]any{"entity_type": "ticket", "revision": t.Revision, "action": action}})
	}
	return indexErr
}
