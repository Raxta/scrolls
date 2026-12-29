package domain

import (
	"fmt"
	"slices"
	"strings"
)

// ValidateEpicCreate checks a new epic against the project loaded by the caller.
func ValidateEpicCreate(role Role, project *Project, epic Epic) error {
	if err := CheckRolePermission(role, ActionCreateEpic); err != nil {
		return err
	}
	if err := ValidateProjectSlug(epic.Project); err != nil {
		return err
	}
	if project == nil || project.ID != epic.Project {
		return NewNotFoundError(epic.Project, "epic project not found")
	}
	if strings.TrimSpace(epic.Title) == "" {
		return NewValidationError("title", "empty", "epic title must not be empty")
	}
	if !epic.Status.IsValid() {
		return NewValidationError("status", "invalid_status", "invalid epic status")
	}
	if epic.Status != EpicStatusPlanned {
		return NewInvalidTransitionError("", string(epic.Status), []string{string(EpicStatusPlanned)}, "new epics must be planned")
	}
	return nil
}

// EpicTransitionContext uses local IDs from the same project for all status maps.
// The caller extracts the goal and completion criteria from the Markdown body.
type EpicTransitionContext struct {
	Role               Role
	Epic               Epic
	To                 EpicStatus
	Reason             string
	Goal               string
	CompletionCriteria string
	DependencyStatuses map[string]EpicStatus
	DependentStatuses  map[string]EpicStatus
	TicketStatuses     map[string]TicketStatus
}

func allowedEpicTransitions(from EpicStatus) []string {
	switch from {
	case EpicStatusPlanned:
		return []string{string(EpicStatusActive), string(EpicStatusCanceled)}
	case EpicStatusActive:
		return []string{string(EpicStatusDone), string(EpicStatusCanceled)}
	case EpicStatusDone, EpicStatusCanceled:
		return []string{string(EpicStatusActive)}
	default:
		return nil
	}
}

// ValidateEpicTransition checks the requested transition without changing any tickets.
func ValidateEpicTransition(ctx EpicTransitionContext) error {
	if err := CheckRolePermission(ctx.Role, ActionUpdateEpicStatus); err != nil {
		return err
	}
	from := ctx.Epic.Status
	if !from.IsValid() {
		return NewValidationError("from", "invalid_status", "invalid current epic status")
	}
	if !ctx.To.IsValid() {
		return NewValidationError("to", "invalid_status", "invalid target epic status")
	}
	allowed := allowedEpicTransitions(from)
	if !slices.Contains(allowed, string(ctx.To)) {
		return NewInvalidTransitionError(string(from), string(ctx.To), allowed, "")
	}
	if (ctx.To == EpicStatusCanceled || from.IsClosed()) && strings.TrimSpace(ctx.Reason) == "" {
		return NewValidationError("reason", "empty", "canceling or reopening an epic requires a reason")
	}
	if ctx.To == EpicStatusCanceled {
		return nil
	}

	blocking := ctx.Epic.blockingDependencies(ctx.DependencyStatuses)
	switch from {
	case EpicStatusPlanned:
		return validateEpicActivation(ctx.Epic, ctx.Goal, ctx.CompletionCriteria, blocking)
	case EpicStatusDone, EpicStatusCanceled:
		for id, status := range ctx.DependentStatuses {
			if status == EpicStatusDone {
				blocking = append(blocking, Epic{Project: ctx.Epic.Project, ID: id}.UID().String())
			}
		}
		if len(blocking) > 0 {
			return epicPrecondition("epic_reopen_blocked", blocking, "reopening would violate epic dependencies")
		}
	case EpicStatusActive:
		return validateEpicCompletion(ctx.Epic, ctx.TicketStatuses, blocking)
	}
	return nil
}

// ValidateImportedEpic checks the final snapshot without inventing transitions.
func ValidateImportedEpic(epic Epic, goal, criteria string, statuses map[string]EpicStatus, tickets map[string]TicketStatus) error {
	if !epic.Status.IsValid() {
		return NewValidationError("status", "invalid_status", "invalid epic status")
	}
	blocking := epic.blockingDependencies(statuses)
	switch epic.Status {
	case EpicStatusActive:
		return validateEpicActivation(epic, goal, criteria, blocking)
	case EpicStatusDone:
		return validateEpicCompletion(epic, tickets, blocking)
	}
	return nil
}

func validateEpicActivation(epic Epic, goal, criteria string, blocking []string) error {
	if strings.TrimSpace(epic.Body) == "" || strings.TrimSpace(goal) == "" || strings.TrimSpace(criteria) == "" {
		return epicPrecondition("epic_description_required", blocking, "activation requires a goal and completion criteria")
	}
	if len(blocking) > 0 {
		return epicPrecondition("unmet_dependencies", blocking, "epic dependencies must be done")
	}
	return nil
}

func validateEpicCompletion(epic Epic, tickets map[string]TicketStatus, blocking []string) error {
	hasDone := false
	for id, status := range tickets {
		switch status {
		case TicketStatusDone:
			hasDone = true
		case TicketStatusCanceled:
		default:
			blocking = append(blocking, Ticket{Project: epic.Project, ID: id}.UID().String())
		}
	}
	if !hasDone {
		return epicPrecondition("done_ticket_required", blocking, "completion requires at least one done ticket")
	}
	if len(blocking) > 0 {
		return epicPrecondition("epic_completion_blocked", blocking, "open tickets or unfinished dependencies prevent completion")
	}
	return nil
}

func (e Epic) blockingDependencies(statuses map[string]EpicStatus) []string {
	blocking := []string{}
	for _, id := range e.DependsOn {
		if statuses[id] != EpicStatusDone {
			blocking = append(blocking, Epic{Project: e.Project, ID: id}.UID().String())
		}
	}
	return blocking
}

func epicPrecondition(reason string, blocking []string, message string) *DomainError {
	slices.Sort(blocking)
	return NewPreconditionFailedError(reason, map[string]any{"blocking_uids": slices.Compact(blocking)}, message)
}

// ValidateEpicDependencyUpdate checks proposed local IDs against the graph and
// the current status of each referenced epic in this project.
func ValidateEpicDependencyUpdate(epic Epic, graph map[string][]string, statuses map[string]EpicStatus) error {
	seen := make(map[string]bool, len(epic.DependsOn))
	for _, id := range epic.DependsOn {
		if err := ValidateEpicID(id); err != nil {
			return err
		}
		if seen[id] {
			return NewValidationError("depends_on", "duplicate_dependency", fmt.Sprintf("duplicate epic dependency %q", id))
		}
		seen[id] = true
	}
	if err := ValidateDependencyUpdate(graph, epic.ID, epic.DependsOn); err != nil {
		return err
	}
	if epic.Status == EpicStatusActive || epic.Status == EpicStatusDone {
		if blocking := epic.blockingDependencies(statuses); len(blocking) > 0 {
			return epicPrecondition("unmet_dependencies", blocking, "epic dependencies must be done")
		}
	} else {
		for _, id := range epic.DependsOn {
			if _, ok := statuses[id]; !ok {
				return NewNotFoundError(Epic{Project: epic.Project, ID: id}.UID().String(), "")
			}
		}
	}
	return nil
}
