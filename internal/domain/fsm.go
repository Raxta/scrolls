package domain

import (
	"fmt"
	"sort"
	"strings"
)

// Action identifies an operation in the role matrix.
type Action string

const (
	ActionCreateProject    Action = "create_project"
	ActionUpdateProject    Action = "update_project"
	ActionSetProjectStatus Action = "set_project_status"

	ActionCreateTicket           Action = "create_ticket"
	ActionUpdateTicketStatus     Action = "update_ticket_status"
	ActionAppendTicketWorklog    Action = "append_ticket_worklog"
	ActionLinkTicketCommits      Action = "link_ticket_commits"
	ActionRecordVerification     Action = "record_ticket_verification"
	ActionListTicketCommits      Action = "list_ticket_commits"
	ActionUpdateTicketFields     Action = "update_ticket_fields"
	ActionUpdateTicketBody       Action = "update_ticket_body"
	ActionCollectTicketArtifacts Action = "collect_ticket_artifacts"
	ActionCollectEntityArtifacts Action = "collect_entity_artifacts"
	ActionCollectArtifactsBatch  Action = "collect_artifacts_batch"
	ActionRebindArtifacts        Action = "rebind_artifacts"

	ActionGetEpicContext    Action = "get_epic_context"
	ActionCreateEpic        Action = "create_epic"
	ActionUpdateEpic        Action = "update_epic"
	ActionUpdateEpicStatus  Action = "update_epic_status"
	ActionAssignTicketsEpic Action = "assign_tickets_epic"

	ActionCreateADR         Action = "create_adr"
	ActionUpdateProposedADR Action = "update_proposed_adr"
	ActionAcceptADR         Action = "accept_adr"
	ActionRejectADR         Action = "reject_adr"
	ActionSupersedeADR      Action = "supersede_adr"
	ActionLinkADRSupersede  Action = "link_adr_supersede"

	ActionCreateDoc           Action = "create_doc"
	ActionUpdateDocSection    Action = "update_doc_section"
	ActionAppendDoc           Action = "append_doc"
	ActionReplaceDocBody      Action = "replace_doc_body"
	ActionSetDocStatus        Action = "set_doc_status"
	ActionListDocVersions     Action = "list_doc_versions"
	ActionGetDocVersion       Action = "get_doc_version"
	ActionDiffDocVersions     Action = "diff_doc_versions"
	ActionStageDocBatch       Action = "stage_doc_batch"
	ActionStageDocRestore     Action = "stage_doc_restore"
	ActionGetDocBatch         Action = "get_doc_batch"
	ActionPreviewDocBatch     Action = "preview_doc_batch"
	ActionDiffDocBatch        Action = "diff_doc_batch"
	ActionPublishDocBatch     Action = "publish_doc_batch"
	ActionGetDocPublication   Action = "get_doc_publication"
	ActionCancelDocBatch      Action = "cancel_doc_batch"
	ActionRetireDocs          Action = "retire_docs"
	ActionGetRetiredDoc       Action = "get_retired_doc"
	ActionRollbackRetiredDocs Action = "rollback_retired_docs"

	ActionGetEntity       Action = "get_entity"
	ActionListEntities    Action = "list_entities"
	ActionSearch          Action = "search"
	ActionListAliases     Action = "list_aliases"
	ActionResolveLinks    Action = "resolve_links"
	ActionListBrokenLinks Action = "list_broken_links"
	ActionValidateProject Action = "validate_project"
	ActionRegisterAliases Action = "register_aliases"
	ActionReindexLinks    Action = "reindex_links"

	ActionImportBatch Action = "import_batch"
)

// Harness can perform every listed action. A false entry restricts it to Harness.
var agentAllowedActions = map[Action]bool{
	ActionCreateProject:          false,
	ActionUpdateProject:          false,
	ActionSetProjectStatus:       false,
	ActionCreateTicket:           true,
	ActionUpdateTicketStatus:     true,
	ActionAppendTicketWorklog:    true,
	ActionLinkTicketCommits:      true,
	ActionRecordVerification:     true,
	ActionListTicketCommits:      true,
	ActionUpdateTicketFields:     false,
	ActionUpdateTicketBody:       false,
	ActionCollectTicketArtifacts: true,
	ActionCollectEntityArtifacts: true,
	ActionCollectArtifactsBatch:  false,
	ActionRebindArtifacts:        false,
	ActionGetEpicContext:         true,
	ActionCreateEpic:             false,
	ActionUpdateEpic:             false,
	ActionUpdateEpicStatus:       false,
	ActionAssignTicketsEpic:      false,
	ActionCreateADR:              true,
	ActionUpdateProposedADR:      true,
	ActionAcceptADR:              false,
	ActionRejectADR:              false,
	ActionSupersedeADR:           false,
	ActionLinkADRSupersede:       false,
	ActionCreateDoc:              true,
	ActionUpdateDocSection:       true,
	ActionAppendDoc:              true,
	ActionReplaceDocBody:         true,
	ActionSetDocStatus:           false,
	ActionListDocVersions:        true,
	ActionGetDocVersion:          true,
	ActionDiffDocVersions:        true,
	ActionStageDocBatch:          false,
	ActionStageDocRestore:        false,
	ActionGetDocBatch:            false,
	ActionPreviewDocBatch:        false,
	ActionDiffDocBatch:           false,
	ActionPublishDocBatch:        false,
	ActionGetDocPublication:      false,
	ActionCancelDocBatch:         false,
	ActionRetireDocs:             false,
	ActionGetRetiredDoc:          false,
	ActionRollbackRetiredDocs:    false,
	ActionGetEntity:              true,
	ActionListEntities:           true,
	ActionSearch:                 true,
	ActionListAliases:            true,
	ActionResolveLinks:           true,
	ActionListBrokenLinks:        true,
	ActionValidateProject:        true,
	ActionRegisterAliases:        false,
	ActionReindexLinks:           false,
	ActionImportBatch:            false,
}

// CheckRolePermission verifies whether role is allowed to execute action according to the role matrix.
func CheckRolePermission(role Role, action Action) error {
	agentAllowed, known := agentAllowedActions[action]
	if !known {
		return NewValidationError("action", "unknown_action", fmt.Sprintf("unknown action %q", action))
	}
	if role == RoleHarness || role == RoleAgent && agentAllowed {
		return nil
	}
	return NewForbiddenError(role, string(action), fmt.Sprintf("role %q is not permitted to execute %s", role, action))
}

// CheckProjectMutationAllowed enforces project-level mutation locks:
//   - active: mutations allowed (subject to role permissions).
//   - paused: mutations from agent are blocked (PRECONDITION_FAILED); harness is allowed.
//   - archived: all mutations are blocked (PRECONDITION_FAILED) except harness changing project status.
func CheckProjectMutationAllowed(projectStatus ProjectStatus, role Role, action Action) error {
	// Only the dedicated project status operation can unarchive a project.
	if projectStatus == ProjectStatusArchived && role == RoleHarness && action == ActionSetProjectStatus {
		return nil
	}
	return checkProjectWriteAllowed(projectStatus, role, action)
}

func checkProjectWriteAllowed(projectStatus ProjectStatus, role Role, action Action) error {
	if !projectStatus.IsValid() {
		return NewValidationError("project_status", "invalid_status", fmt.Sprintf("invalid project status %q", projectStatus))
	}
	if err := CheckRolePermission(role, action); err != nil {
		return err
	}

	switch projectStatus {
	case ProjectStatusActive:
		return nil
	case ProjectStatusPaused:
		if role == RoleAgent {
			return NewPreconditionFailedError(
				"project_paused",
				map[string]any{
					"project_status": string(projectStatus),
					"role":           string(role),
					"action":         string(action),
				},
				fmt.Sprintf("project is paused; role %q cannot perform %s", role, action),
			)
		}
		return nil
	case ProjectStatusArchived:
		return NewPreconditionFailedError(
			"project_archived",
			map[string]any{
				"project_status": string(projectStatus),
				"role":           string(role),
				"action":         string(action),
			},
			fmt.Sprintf("project is archived; %s is not allowed", action),
		)
	default:
		return NewValidationError("project_status", "invalid_status", fmt.Sprintf("invalid project status %q", projectStatus))
	}
}

// ProjectMaintenanceOptions apply to a single migration request.
type ProjectMaintenanceOptions struct {
	Maintenance             bool   `json:"maintenance,omitempty" jsonschema:"Allow this call in an archived project only. Requires maintenance_reason and expected_project_revision."`
	Reason                  string `json:"maintenance_reason,omitempty" jsonschema:"Provide the reason for this maintenance call for the audit log."`
	ExpectedProjectRevision string `json:"expected_project_revision,omitempty" jsonschema:"Current revision of the archived project. Other revision checks still apply."`
}

// CheckProjectMaintenanceAllowed checks the project lock for a migration.
// The caller binds the request to the objects in its verified plan.
func CheckProjectMaintenanceAllowed(project Project, role Role, action Action, opts ProjectMaintenanceOptions) error {
	if !opts.Maintenance {
		return checkProjectWriteAllowed(project.Status, role, action)
	}
	if err := CheckRolePermission(role, action); err != nil {
		return err
	}
	if role != RoleHarness || !isMaintenanceAction(action) {
		err := NewForbiddenError(role, string(action), "maintenance is restricted to harness migrations")
		err.Details["reason"] = "maintenance_not_allowed"
		return err
	}
	if project.Status != ProjectStatusArchived {
		return NewPreconditionFailedError("project_not_archived", nil, "maintenance requires an archived project")
	}
	if strings.TrimSpace(opts.Reason) == "" {
		return NewValidationError("maintenance_reason", "empty", "maintenance requires a reason")
	}
	if strings.TrimSpace(opts.ExpectedProjectRevision) == "" {
		return NewValidationError("expected_project_revision", "empty", "maintenance requires a project revision")
	}
	if opts.ExpectedProjectRevision != project.Revision {
		err := NewConflictError(project.UID().String(), project.Revision, "")
		err.Details["reason"] = "project_revision_mismatch"
		return err
	}
	return nil
}

func isMaintenanceAction(action Action) bool {
	switch action {
	case ActionImportBatch, ActionCollectArtifactsBatch, ActionRegisterAliases, ActionRebindArtifacts, ActionRetireDocs, ActionRollbackRetiredDocs:
		return true
	}
	return false
}

// ValidateProjectStatusTransition validates a project status change.
func ValidateProjectStatusTransition(role Role, from, to ProjectStatus) error {
	if !from.IsValid() {
		return NewValidationError("from", "invalid_status", fmt.Sprintf("invalid project status %q", from))
	}
	if !to.IsValid() {
		return NewValidationError("to", "invalid_status", fmt.Sprintf("invalid project status %q", to))
	}
	if role != RoleHarness {
		return NewForbiddenError(role, string(ActionSetProjectStatus), "only harness can change project status")
	}
	if from == to {
		return NewInvalidTransitionError(string(from), string(to), allowedProjectTransitions(from), "project is already in target status")
	}
	return nil
}

func allowedProjectTransitions(from ProjectStatus) []string {
	all := []ProjectStatus{ProjectStatusActive, ProjectStatusPaused, ProjectStatusArchived}
	allowed := make([]string, 0, len(all)-1)
	for _, s := range all {
		if s != from {
			allowed = append(allowed, string(s))
		}
	}
	return allowed
}

// TicketTransitionContext supplies all inputs needed to validate a ticket status transition.
type TicketTransitionContext struct {
	Role               Role
	From               TicketStatus
	To                 TicketStatus
	Epic               *Epic
	RequiresEvidence   bool
	WorklogCount       int
	ArtifactCount      int
	DependsOn          []string
	DependencyStatuses map[string]TicketStatus
}

// ValidateTicketCreate checks both the initial status and an optional epic assignment.
func ValidateTicketCreate(role Role, ticket Ticket, epicStatuses map[string]EpicStatus) error {
	if ticket.EpicID != nil {
		if err := ValidateTicketEpicChange(role, ticket.Project, nil, ticket.EpicID, epicStatuses); err != nil {
			return err
		}
	}
	return ValidateTicketCreateStatus(role, ticket.Status)
}

// ValidateTicketEpicChange checks an explicit epic_id field, including null.
// Both IDs and the status map are local to the ticket's project.
func ValidateTicketEpicChange(role Role, project string, from, to *string, statuses map[string]EpicStatus) error {
	if err := CheckRolePermission(role, ActionAssignTicketsEpic); err != nil {
		return err
	}
	var blocking []string
	for _, id := range []*string{from, to} {
		if id == nil {
			continue
		}
		uid, err := NewEntityUID(project, EntityTypeEpic, *id)
		if err != nil {
			return err
		}
		status, ok := statuses[*id]
		if !ok {
			return NewNotFoundError(uid.String(), "")
		}
		if !status.IsValid() {
			return NewValidationError("epic_id", "invalid_status", "invalid epic status")
		}
		if from != nil && to != nil && *from == *to {
			return nil
		}
		if status.IsClosed() {
			blocking = append(blocking, uid.String())
		}
	}
	if len(blocking) > 0 {
		return epicPrecondition("epic_closed", blocking, "reopen closed epics before changing membership")
	}
	return nil
}

// ValidateTicketCreateStatus validates the initial status of a newly created ticket for the given role.
// Agents may only create tickets in "backlog"; harness may create tickets in any valid status.
func ValidateTicketCreateStatus(role Role, status TicketStatus) error {
	if !status.IsValid() {
		return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ticket status %q", status))
	}
	switch role {
	case RoleHarness:
		return nil
	case RoleAgent:
		if status != TicketStatusBacklog {
			return NewForbiddenError(role, string(ActionCreateTicket), fmt.Sprintf("agent may only create tickets in %q status, got %q", TicketStatusBacklog, status))
		}
		return nil
	default:
		return NewForbiddenError(role, string(ActionCreateTicket), fmt.Sprintf("role %q cannot create tickets", role))
	}
}

// AllowedAgentTicketTransitions returns the target ticket statuses an agent is permitted to transition to from `from`.
func AllowedAgentTicketTransitions(from TicketStatus) []TicketStatus {
	switch from {
	case TicketStatusReady:
		return []TicketStatus{TicketStatusInProgress}
	case TicketStatusInProgress:
		return []TicketStatus{TicketStatusBlocked, TicketStatusReview}
	case TicketStatusBlocked:
		return []TicketStatus{TicketStatusInProgress}
	default:
		return nil
	}
}

// ValidateTicketTransition enforces the ticket status FSM, role permissions, dependency preconditions,
// worklog requirement, and requires_evidence artifact requirement.
func ValidateTicketTransition(ctx TicketTransitionContext) error {
	if !ctx.From.IsValid() {
		return NewValidationError("from", "invalid_status", fmt.Sprintf("invalid ticket status %q", ctx.From))
	}
	if !ctx.To.IsValid() {
		return NewValidationError("to", "invalid_status", fmt.Sprintf("invalid ticket status %q", ctx.To))
	}
	if !ctx.Role.IsActorRole() {
		return NewForbiddenError(ctx.Role, string(ActionUpdateTicketStatus), fmt.Sprintf("role %q cannot transition tickets", ctx.Role))
	}
	if ctx.From == ctx.To {
		return NewInvalidTransitionError(
			string(ctx.From),
			string(ctx.To),
			allowedTicketTransitionStrings(ctx.Role, ctx.From),
			fmt.Sprintf("ticket is already in status %q", ctx.From),
		)
	}

	// Harness can bypass ticket workflow checks but must preserve a closed epic's invariants.
	if ctx.Role == RoleHarness {
		if epic := ctx.Epic; epic != nil && epic.Status.IsClosed() {
			reopensTicket := ctx.From == TicketStatusDone && ctx.To != TicketStatusCanceled
			if reopensTicket || (epic.Status == EpicStatusDone && ctx.To != TicketStatusDone) {
				return epicPrecondition("epic_closed", []string{epic.UID().String()}, "reopen the epic before reopening the ticket")
			}
		}
		return nil
	}

	// Agent transition rules.
	if !isAgentTicketTransitionAllowed(ctx.From, ctx.To) {
		err := NewForbiddenError(
			ctx.Role,
			string(ActionUpdateTicketStatus),
			fmt.Sprintf("role %q is not allowed to transition ticket from %q to %q", ctx.Role, ctx.From, ctx.To),
		)
		err.Details["from"] = string(ctx.From)
		err.Details["to"] = string(ctx.To)
		err.Details["allowed"] = allowedTicketTransitionStrings(ctx.Role, ctx.From)
		return err
	}

	// Precondition: ready -> in_progress requires all depends_on tickets to be done.
	if ctx.From == TicketStatusReady && ctx.To == TicketStatusInProgress {
		blocking := findBlockingDependencies(ctx.DependsOn, ctx.DependencyStatuses)
		if len(blocking) > 0 {
			return NewPreconditionFailedError(
				"unmet_dependencies",
				map[string]any{
					"blocking_uids":  blocking,
					"blocking_items": blocking,
				},
				fmt.Sprintf("cannot start ticket: %d blocking dependencies are not done", len(blocking)),
			)
		}
	}

	// Precondition: in_progress -> review requires >= 1 Worklog entry and, when requires_evidence is true, >= 1 artifact.
	if ctx.From == TicketStatusInProgress && ctx.To == TicketStatusReview {
		if ctx.WorklogCount < 1 {
			return NewPreconditionFailedError(
				"worklog_required",
				map[string]any{
					"worklog_count": ctx.WorklogCount,
				},
				"cannot move ticket to review: at least 1 worklog entry is required",
			)
		}
		if ctx.RequiresEvidence && ctx.ArtifactCount < 1 {
			return NewPreconditionFailedError(
				"evidence_required",
				map[string]any{
					"requires_evidence": true,
					"artifact_count":    ctx.ArtifactCount,
				},
				"cannot move ticket to review: requires_evidence is true and at least 1 artifact is required",
			)
		}
	}

	return nil
}

func isAgentTicketTransitionAllowed(from, to TicketStatus) bool {
	for _, candidate := range AllowedAgentTicketTransitions(from) {
		if candidate == to {
			return true
		}
	}
	return false
}

func allowedTicketTransitionStrings(role Role, from TicketStatus) []string {
	if role == RoleAgent {
		targets := AllowedAgentTicketTransitions(from)
		out := make([]string, 0, len(targets))
		for _, t := range targets {
			out = append(out, string(t))
		}
		return out
	}
	all := AllTicketStatuses()
	out := make([]string, 0, len(all)-1)
	for _, s := range all {
		if s != from {
			out = append(out, string(s))
		}
	}
	return out
}

func findBlockingDependencies(dependsOn []string, statuses map[string]TicketStatus) []string {
	if len(dependsOn) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(dependsOn))
	var blocking []string
	for _, dep := range dependsOn {
		if _, dup := seen[dep]; dup {
			continue
		}
		seen[dep] = struct{}{}
		st, ok := statuses[dep]
		if !ok || st != TicketStatusDone {
			blocking = append(blocking, dep)
		}
	}
	sort.Strings(blocking)
	return blocking
}

// ValidateADRCreateStatus validates the initial status of a newly created ADR for the given role.
// Agents may only create ADRs in "proposed"; harness may create ADRs in "proposed", "accepted", or "rejected".
// Creating directly in "superseded" is disallowed because superseding requires a reciprocal successor ADR.
func ValidateADRCreateStatus(role Role, status ADRStatus) error {
	if !status.IsValid() {
		return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ADR status %q", status))
	}
	switch role {
	case RoleHarness:
		if status == ADRStatusSuperseded {
			return NewInvalidTransitionError(
				"",
				string(status),
				[]string{string(ADRStatusProposed), string(ADRStatusAccepted), string(ADRStatusRejected)},
				"cannot create ADR directly in superseded status without a superseding ADR",
			)
		}
		return nil
	case RoleAgent:
		if status != ADRStatusProposed {
			return NewForbiddenError(role, string(ActionCreateADR), fmt.Sprintf("agent may only create ADRs in %q status, got %q", ADRStatusProposed, status))
		}
		return nil
	default:
		return NewForbiddenError(role, string(ActionCreateADR), fmt.Sprintf("role %q cannot create ADRs", role))
	}
}

// ValidateADREdit checks whether an ADR in the given status can be edited.
// Only "proposed" ADRs are mutable; "accepted", "rejected", and "superseded" return IMMUTABLE_ENTITY.
func ValidateADREdit(status ADRStatus, entityUID string) error {
	if !status.IsValid() {
		return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ADR status %q", status))
	}
	if status.IsImmutable() {
		return NewImmutableEntityError(entityUID, string(status), fmt.Sprintf("ADR %s in status %q cannot be edited", entityUID, status))
	}
	return nil
}

// ValidateADRTransition enforces the ADR status FSM and role permissions.
// Only harness may transition ADR statuses:
//   - proposed -> accepted | rejected
//   - accepted -> superseded
func ValidateADRTransition(role Role, from, to ADRStatus, entityUID string) error {
	if !from.IsValid() {
		return NewValidationError("from", "invalid_status", fmt.Sprintf("invalid ADR status %q", from))
	}
	if !to.IsValid() {
		return NewValidationError("to", "invalid_status", fmt.Sprintf("invalid ADR status %q", to))
	}

	action := adrTransitionAction(to)
	if role != RoleHarness {
		return NewForbiddenError(role, string(action), fmt.Sprintf("role %q is not allowed to transition ADR %s to %q", role, entityUID, to))
	}

	allowed := allowedADRTransitions(from)
	for _, candidate := range allowed {
		if candidate == string(to) {
			return nil
		}
	}

	return NewInvalidTransitionError(
		string(from),
		string(to),
		allowed,
		fmt.Sprintf("ADR %s cannot transition from %q to %q", entityUID, from, to),
	)
}

func adrTransitionAction(to ADRStatus) Action {
	switch to {
	case ADRStatusAccepted:
		return ActionAcceptADR
	case ADRStatusRejected:
		return ActionRejectADR
	case ADRStatusSuperseded:
		return ActionSupersedeADR
	default:
		return ActionUpdateProposedADR
	}
}

func allowedADRTransitions(from ADRStatus) []string {
	switch from {
	case ADRStatusProposed:
		return []string{string(ADRStatusAccepted), string(ADRStatusRejected)}
	case ADRStatusAccepted:
		return []string{string(ADRStatusSuperseded)}
	default:
		return []string{}
	}
}

// ValidateDocCreateStatus validates the initial status of a newly created document for the given role.
// Agents may only create documents in "draft"; harness may create documents in any valid status
// ("draft", "active", or "deprecated", e.g. during historical migration).
func ValidateDocCreateStatus(role Role, status DocStatus) error {
	if !status.IsValid() {
		return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", status))
	}
	switch role {
	case RoleHarness:
		return nil
	case RoleAgent:
		if status != DocStatusDraft {
			return NewForbiddenError(role, string(ActionCreateDoc), fmt.Sprintf("agent may only create documents in %q status, got %q", DocStatusDraft, status))
		}
		return nil
	default:
		return NewForbiddenError(role, string(ActionCreateDoc), fmt.Sprintf("role %q cannot create documents", role))
	}
}

// ValidateEntityArtifactAttach verifies whether role is allowed to attach artifacts to an entity
// of the given type and status. Agents may attach artifacts to tickets, non-deprecated docs, and
// proposed ADRs; harness may also attach historical artifacts to immutable ADRs and deprecated docs.
func ValidateEntityArtifactAttach(role Role, entityType EntityType, status string, entityUID string) error {
	if !role.IsActorRole() {
		return NewForbiddenError(role, string(ActionCollectEntityArtifacts), fmt.Sprintf("role %q cannot attach artifacts", role))
	}
	switch entityType {
	case EntityTypeTicket:
		if !TicketStatus(status).IsValid() {
			return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ticket status %q", status))
		}
		return nil
	case EntityTypeADR:
		st := ADRStatus(status)
		if !st.IsValid() {
			return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid ADR status %q", status))
		}
		if st.IsImmutable() && role != RoleHarness {
			return NewImmutableEntityError(entityUID, status, fmt.Sprintf("ADR %s in status %q is immutable; only harness may attach historical artifacts", entityUID, status))
		}
		return nil
	case EntityTypeDoc:
		st := DocStatus(status)
		if !st.IsValid() {
			return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", status))
		}
		if st == DocStatusDeprecated && role != RoleHarness {
			return NewImmutableEntityError(entityUID, status, fmt.Sprintf("document %s in status %q is immutable; only harness may attach historical artifacts", entityUID, status))
		}
		return nil
	default:
		return NewValidationError("entity_type", "unsupported_artifact_target", fmt.Sprintf("artifacts cannot be attached to entity type %q", entityType))
	}
}

// ValidateDocEdit enforces document editability rules by role, status, and edit action.
// Deprecated documents are immutable (IMMUTABLE_ENTITY).
// Agents may only use replace_doc_body on draft documents (active requires harness).
func ValidateDocEdit(role Role, status DocStatus, action Action, entityUID string) error {
	if !status.IsValid() {
		return NewValidationError("status", "invalid_status", fmt.Sprintf("invalid doc status %q", status))
	}
	if err := CheckRolePermission(role, action); err != nil {
		return err
	}
	if status == DocStatusDeprecated {
		return NewImmutableEntityError(entityUID, string(status), fmt.Sprintf("document %s in status %q cannot be edited", entityUID, status))
	}
	if action == ActionReplaceDocBody && role == RoleAgent && status != DocStatusDraft {
		return NewForbiddenError(role, string(action), fmt.Sprintf("agent may only replace body of draft documents, got status %q", status))
	}
	return nil
}

// ValidateDocStatusTransition enforces document status transitions (harness only).
func ValidateDocStatusTransition(role Role, from, to DocStatus) error {
	if !from.IsValid() {
		return NewValidationError("from", "invalid_status", fmt.Sprintf("invalid doc status %q", from))
	}
	if !to.IsValid() {
		return NewValidationError("to", "invalid_status", fmt.Sprintf("invalid doc status %q", to))
	}
	if role != RoleHarness {
		return NewForbiddenError(role, string(ActionSetDocStatus), "only harness can change document status")
	}
	if from == to {
		return NewInvalidTransitionError(string(from), string(to), allowedDocTransitions(from), "document is already in target status")
	}
	return nil
}

func allowedDocTransitions(from DocStatus) []string {
	all := []DocStatus{DocStatusDraft, DocStatusActive, DocStatusDeprecated}
	allowed := make([]string, 0, len(all)-1)
	for _, s := range all {
		if s != from {
			allowed = append(allowed, string(s))
		}
	}
	return allowed
}
