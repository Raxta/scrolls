package domain

import (
	"reflect"
	"testing"
)

func TestTicketTransitionMatrixAgentVsHarness(t *testing.T) {
	agentAllowed := map[[2]TicketStatus]bool{
		{TicketStatusReady, TicketStatusInProgress}:   true,
		{TicketStatusInProgress, TicketStatusBlocked}: true,
		{TicketStatusBlocked, TicketStatusInProgress}: true,
		{TicketStatusInProgress, TicketStatusReview}:  true,
	}

	statuses := AllTicketStatuses()

	for _, from := range statuses {
		for _, to := range statuses {
			// Harness: all distinct transitions are allowed without preconditions.
			harnessErr := ValidateTicketTransition(TicketTransitionContext{
				Role:             RoleHarness,
				From:             from,
				To:               to,
				RequiresEvidence: true,
				WorklogCount:     0,
				ArtifactCount:    0,
				DependsOn:        []string{"scrolls:ticket:SCROLLS-001"},
				DependencyStatuses: map[string]TicketStatus{
					"scrolls:ticket:SCROLLS-001": TicketStatusInProgress,
				},
			})
			if from == to {
				assertErrorCode(t, harnessErr, ErrCodeInvalidTransition, "harness %s->%s", from, to)
			} else if harnessErr != nil {
				t.Errorf("harness %s->%s unexpected error: %v", from, to, harnessErr)
			}

			// Agent: only the 4 explicit transitions are allowed (when preconditions are met).
			agentErr := ValidateTicketTransition(TicketTransitionContext{
				Role:             RoleAgent,
				From:             from,
				To:               to,
				RequiresEvidence: false,
				WorklogCount:     1,
				ArtifactCount:    0,
			})
			switch {
			case from == to:
				assertErrorCode(t, agentErr, ErrCodeInvalidTransition, "agent %s->%s", from, to)
			case agentAllowed[[2]TicketStatus{from, to}]:
				if agentErr != nil {
					t.Errorf("agent %s->%s unexpected error: %v", from, to, agentErr)
				}
			default:
				assertErrorCode(t, agentErr, ErrCodeForbidden, "agent %s->%s", from, to)
			}
		}
	}
}

func TestTicketReadyToInProgressDependencies(t *testing.T) {
	deps := []string{
		"scrolls:ticket:SCROLLS-003",
		"scrolls:ticket:SCROLLS-001",
		"scrolls:ticket:SCROLLS-002",
	}

	t.Run("agent blocked when dependencies are not done or missing", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:      RoleAgent,
			From:      TicketStatusReady,
			To:        TicketStatusInProgress,
			DependsOn: deps,
			DependencyStatuses: map[string]TicketStatus{
				"scrolls:ticket:SCROLLS-001": TicketStatusDone,
				"scrolls:ticket:SCROLLS-002": TicketStatusInProgress,
				// SCROLLS-003 missing from map -> also blocking
			},
		})
		assertErrorCode(t, err, ErrCodePreconditionFailed, "agent unmet deps")

		de, _ := AsDomainError(err)
		gotBlocking, ok := de.Details["blocking_uids"].([]string)
		if !ok {
			t.Fatalf("expected details.blocking_uids as []string, got %T (%v)", de.Details["blocking_uids"], de.Details)
		}
		wantBlocking := []string{"scrolls:ticket:SCROLLS-002", "scrolls:ticket:SCROLLS-003"}
		if !reflect.DeepEqual(gotBlocking, wantBlocking) {
			t.Errorf("blocking_uids = %v, want %v", gotBlocking, wantBlocking)
		}
	})

	t.Run("agent allowed when all dependencies are done", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:      RoleAgent,
			From:      TicketStatusReady,
			To:        TicketStatusInProgress,
			DependsOn: deps,
			DependencyStatuses: map[string]TicketStatus{
				"scrolls:ticket:SCROLLS-001": TicketStatusDone,
				"scrolls:ticket:SCROLLS-002": TicketStatusDone,
				"scrolls:ticket:SCROLLS-003": TicketStatusDone,
			},
		})
		if err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})

	t.Run("harness bypasses unmet dependencies", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:      RoleHarness,
			From:      TicketStatusReady,
			To:        TicketStatusInProgress,
			DependsOn: deps,
			DependencyStatuses: map[string]TicketStatus{
				"scrolls:ticket:SCROLLS-001": TicketStatusBacklog,
			},
		})
		if err != nil {
			t.Fatalf("expected harness to bypass unmet dependencies, got %v", err)
		}
	})
}

func TestTicketInProgressToReviewPreconditions(t *testing.T) {
	t.Run("agent requires at least 1 worklog entry", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:             RoleAgent,
			From:             TicketStatusInProgress,
			To:               TicketStatusReview,
			RequiresEvidence: false,
			WorklogCount:     0,
			ArtifactCount:    2,
		})
		assertErrorCode(t, err, ErrCodePreconditionFailed, "missing worklog")
	})

	t.Run("agent succeeds with worklog when requires_evidence is false", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:             RoleAgent,
			From:             TicketStatusInProgress,
			To:               TicketStatusReview,
			RequiresEvidence: false,
			WorklogCount:     1,
			ArtifactCount:    0,
		})
		if err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})

	t.Run("agent requires at least 1 artifact when requires_evidence is true", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:             RoleAgent,
			From:             TicketStatusInProgress,
			To:               TicketStatusReview,
			RequiresEvidence: true,
			WorklogCount:     1,
			ArtifactCount:    0,
		})
		assertErrorCode(t, err, ErrCodePreconditionFailed, "missing evidence artifact")
	})

	t.Run("agent succeeds when requires_evidence is true with worklog and artifact", func(t *testing.T) {
		err := ValidateTicketTransition(TicketTransitionContext{
			Role:             RoleAgent,
			From:             TicketStatusInProgress,
			To:               TicketStatusReview,
			RequiresEvidence: true,
			WorklogCount:     1,
			ArtifactCount:    1,
		})
		if err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
	})
}

func TestADRImmutabilityAndTransitions(t *testing.T) {
	uid := "scrolls:adr:ADR-001"

	if err := ValidateADREdit(ADRStatusProposed, uid); err != nil {
		t.Errorf("proposed ADR should be editable, got %v", err)
	}
	for _, st := range []ADRStatus{ADRStatusAccepted, ADRStatusRejected, ADRStatusSuperseded} {
		err := ValidateADREdit(st, uid)
		assertErrorCode(t, err, ErrCodeImmutableEntity, "edit ADR in status %s", st)
	}

	// Harness valid transitions.
	for _, pair := range [][2]ADRStatus{
		{ADRStatusProposed, ADRStatusAccepted},
		{ADRStatusProposed, ADRStatusRejected},
		{ADRStatusAccepted, ADRStatusSuperseded},
	} {
		if err := ValidateADRTransition(RoleHarness, pair[0], pair[1], uid); err != nil {
			t.Errorf("harness ADR %s->%s unexpected error: %v", pair[0], pair[1], err)
		}
		// Agent is forbidden from all ADR transitions.
		err := ValidateADRTransition(RoleAgent, pair[0], pair[1], uid)
		assertErrorCode(t, err, ErrCodeForbidden, "agent ADR %s->%s", pair[0], pair[1])
	}

	// Invalid transitions even for harness.
	for _, pair := range [][2]ADRStatus{
		{ADRStatusAccepted, ADRStatusProposed},
		{ADRStatusAccepted, ADRStatusRejected},
		{ADRStatusRejected, ADRStatusAccepted},
		{ADRStatusSuperseded, ADRStatusAccepted},
		{ADRStatusProposed, ADRStatusSuperseded},
		{ADRStatusProposed, ADRStatusProposed},
	} {
		err := ValidateADRTransition(RoleHarness, pair[0], pair[1], uid)
		assertErrorCode(t, err, ErrCodeInvalidTransition, "harness invalid ADR %s->%s", pair[0], pair[1])
	}
}

func TestEpicAndLinkPermissions(t *testing.T) {
	for _, action := range []Action{
		ActionGetEpicContext, ActionGetEntity, ActionListEntities, ActionSearch,
		ActionListDocVersions, ActionGetDocVersion, ActionDiffDocVersions,
		ActionListAliases, ActionResolveLinks, ActionListBrokenLinks, ActionValidateProject,
	} {
		for _, role := range []Role{RoleAgent, RoleHarness} {
			if err := CheckRolePermission(role, action); err != nil {
				t.Errorf("%s reading %s: %v", role, action, err)
			}
		}
	}
	for _, action := range []Action{
		ActionCreateEpic, ActionUpdateEpic, ActionUpdateEpicStatus, ActionAssignTicketsEpic,
		ActionStageDocBatch, ActionStageDocRestore, ActionGetDocBatch, ActionCancelDocBatch,
		ActionRegisterAliases, ActionReindexLinks, ActionRebindArtifacts, ActionRetireDocs,
		ActionGetRetiredDoc, ActionRollbackRetiredDocs, ActionImportBatch, ActionCollectArtifactsBatch,
	} {
		if err := CheckRolePermission(RoleHarness, action); err != nil {
			t.Errorf("harness %s: %v", action, err)
		}
		err := CheckRolePermission(RoleAgent, action)
		de, ok := AsDomainError(err)
		if !ok || de.Code != ErrCodeForbidden || de.Details["reason"] != "role_not_allowed" || de.Details["action"] != string(action) {
			t.Errorf("agent %s: expected structured FORBIDDEN, got %#v", action, err)
		}
	}
	assertErrorCode(t, CheckRolePermission(RoleSystem, ActionGetEpicContext), ErrCodeForbidden, "non-actor role")
	assertErrorCode(t, CheckRolePermission(RoleHarness, "unknown"), ErrCodeValidationError, "unknown action")
}

func TestProjectMaintenance(t *testing.T) {
	project := Project{ID: "demo", Status: ProjectStatusArchived, Revision: "rev-2"}
	opts := ProjectMaintenanceOptions{Maintenance: true, Reason: "import historical data", ExpectedProjectRevision: "rev-2"}
	ordinary := ProjectMaintenanceOptions{}
	assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleHarness, ActionSetProjectStatus, ordinary), ErrCodePreconditionFailed, "no unarchive through migration")
	for _, action := range []Action{ActionImportBatch, ActionCollectArtifactsBatch, ActionRegisterAliases, ActionRebindArtifacts, ActionRetireDocs, ActionRollbackRetiredDocs} {
		if err := CheckProjectMaintenanceAllowed(project, RoleHarness, action, opts); err != nil {
			t.Errorf("maintenance %s: %v", action, err)
		}
		assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleAgent, action, opts), ErrCodeForbidden, "agent %s", action)
		assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleHarness, action, ordinary), ErrCodePreconditionFailed, "ordinary %s", action)
	}
	for _, role := range []Role{RoleHarness, RoleAgent} {
		assertErrorCode(t, CheckProjectMaintenanceAllowed(project, role, ActionCreateTicket, ordinary), ErrCodePreconditionFailed, "ordinary %s", role)
		for _, action := range []Action{ActionSetProjectStatus, ActionUpdateTicketStatus, ActionUpdateEpicStatus, ActionCreateTicket} {
			assertErrorCode(t, CheckProjectMaintenanceAllowed(project, role, action, opts), ErrCodeForbidden, "%s %s", role, action)
		}
	}
	bad := opts
	bad.Reason = " \t"
	assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleHarness, ActionImportBatch, bad), ErrCodeValidationError, "blank reason")
	bad = opts
	bad.ExpectedProjectRevision = ""
	assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleHarness, ActionImportBatch, bad), ErrCodeValidationError, "missing revision")
	bad.ExpectedProjectRevision = "rev-1"
	err := CheckProjectMaintenanceAllowed(project, RoleHarness, ActionImportBatch, bad)
	de, ok := AsDomainError(err)
	if !ok || de.Code != ErrCodeConflict || de.Details["current_revision"] != project.Revision || de.Details["entity_uid"] != "demo:project:demo" {
		t.Errorf("stale project revision: %#v", err)
	}
	if project.Status != ProjectStatusArchived {
		t.Fatalf("project status changed to %s", project.Status)
	}
	assertErrorCode(t, CheckProjectMutationAllowed(project.Status, RoleAgent, ActionAppendTicketWorklog), ErrCodePreconditionFailed, "archive still locked")
	project.Status = ProjectStatusActive
	if err := CheckProjectMaintenanceAllowed(project, RoleAgent, ActionCreateTicket, ordinary); err != nil {
		t.Fatalf("ordinary active project operation: %v", err)
	}
	assertErrorCode(t, CheckProjectMaintenanceAllowed(project, RoleHarness, ActionImportBatch, opts), ErrCodePreconditionFailed, "maintenance outside archive")
}

func TestProjectStatusMutationLocks(t *testing.T) {
	// Active project: role matrix applies normally.
	if err := CheckProjectMutationAllowed(ProjectStatusActive, RoleAgent, ActionAppendTicketWorklog); err != nil {
		t.Errorf("active project should allow agent worklog, got %v", err)
	}
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusActive, RoleAgent, ActionAcceptADR), ErrCodeForbidden, "agent accept_adr on active project")
	if err := CheckProjectMutationAllowed(ProjectStatusActive, RoleHarness, ActionAcceptADR); err != nil {
		t.Errorf("active project should allow harness accept_adr, got %v", err)
	}

	// Paused project: blocks mutations from agent, allows harness.
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusPaused, RoleAgent, ActionAppendTicketWorklog), ErrCodePreconditionFailed, "paused project blocks agent")
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusPaused, RoleAgent, ActionUpdateTicketStatus), ErrCodePreconditionFailed, "paused project blocks agent status update")
	if err := CheckProjectMutationAllowed(ProjectStatusPaused, RoleHarness, ActionUpdateTicketStatus); err != nil {
		t.Errorf("paused project should allow harness ticket update, got %v", err)
	}
	if err := CheckProjectMutationAllowed(ProjectStatusPaused, RoleHarness, ActionSetProjectStatus); err != nil {
		t.Errorf("paused project should allow harness set_project_status, got %v", err)
	}

	// Archived project: blocks all mutations for everyone EXCEPT harness changing project status.
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusArchived, RoleAgent, ActionAppendTicketWorklog), ErrCodePreconditionFailed, "archived blocks agent")
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusArchived, RoleHarness, ActionUpdateTicketStatus), ErrCodePreconditionFailed, "archived blocks harness ticket update")
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusArchived, RoleHarness, ActionUpdateProject), ErrCodePreconditionFailed, "archived blocks harness update_project")
	assertErrorCode(t, CheckProjectMutationAllowed(ProjectStatusArchived, RoleAgent, ActionSetProjectStatus), ErrCodeForbidden, "archived agent cannot set_project_status")
	if err := CheckProjectMutationAllowed(ProjectStatusArchived, RoleHarness, ActionSetProjectStatus); err != nil {
		t.Errorf("archived project should allow harness set_project_status, got %v", err)
	}
}

func TestDocAndCreatePolicies(t *testing.T) {
	uid := "scrolls:doc:docs/architecture"

	// Ticket creation status
	if err := ValidateTicketCreateStatus(RoleAgent, TicketStatusBacklog); err != nil {
		t.Errorf("agent should create backlog ticket: %v", err)
	}
	assertErrorCode(t, ValidateTicketCreateStatus(RoleAgent, TicketStatusReady), ErrCodeForbidden, "agent cannot create ready ticket")
	if err := ValidateTicketCreateStatus(RoleHarness, TicketStatusReady); err != nil {
		t.Errorf("harness should create ready ticket: %v", err)
	}

	// Doc creation status
	if err := ValidateDocCreateStatus(RoleAgent, DocStatusDraft); err != nil {
		t.Errorf("agent should create draft doc: %v", err)
	}
	assertErrorCode(t, ValidateDocCreateStatus(RoleAgent, DocStatusActive), ErrCodeForbidden, "agent cannot create active doc")
	assertErrorCode(t, ValidateDocCreateStatus(RoleAgent, DocStatusDeprecated), ErrCodeForbidden, "agent cannot create deprecated doc")
	if err := ValidateDocCreateStatus(RoleHarness, DocStatusActive); err != nil {
		t.Errorf("harness should create active doc: %v", err)
	}
	if err := ValidateDocCreateStatus(RoleHarness, DocStatusDeprecated); err != nil {
		t.Errorf("harness should create deprecated doc for historical import: %v", err)
	}

	// ADR creation status
	if err := ValidateADRCreateStatus(RoleAgent, ADRStatusProposed); err != nil {
		t.Errorf("agent should create proposed ADR: %v", err)
	}
	assertErrorCode(t, ValidateADRCreateStatus(RoleAgent, ADRStatusAccepted), ErrCodeForbidden, "agent cannot create accepted ADR")
	if err := ValidateADRCreateStatus(RoleHarness, ADRStatusAccepted); err != nil {
		t.Errorf("harness should create accepted ADR: %v", err)
	}
	if err := ValidateADRCreateStatus(RoleHarness, ADRStatusRejected); err != nil {
		t.Errorf("harness should create rejected ADR: %v", err)
	}
	assertErrorCode(t, ValidateADRCreateStatus(RoleHarness, ADRStatusSuperseded), ErrCodeInvalidTransition, "cannot create superseded ADR directly")

	// Entity artifact attachment policies
	if err := ValidateEntityArtifactAttach(RoleAgent, EntityTypeADR, string(ADRStatusProposed), "scrolls:adr:ADR-001"); err != nil {
		t.Errorf("agent should attach artifact to proposed ADR: %v", err)
	}
	assertErrorCode(t, ValidateEntityArtifactAttach(RoleAgent, EntityTypeADR, string(ADRStatusAccepted), "scrolls:adr:ADR-001"), ErrCodeImmutableEntity, "agent blocked on accepted ADR")
	if err := ValidateEntityArtifactAttach(RoleHarness, EntityTypeADR, string(ADRStatusAccepted), "scrolls:adr:ADR-001"); err != nil {
		t.Errorf("harness should attach historical artifact to accepted ADR: %v", err)
	}
	assertErrorCode(t, ValidateEntityArtifactAttach(RoleAgent, EntityTypeDoc, string(DocStatusDeprecated), uid), ErrCodeImmutableEntity, "agent blocked on deprecated doc")
	if err := ValidateEntityArtifactAttach(RoleHarness, EntityTypeDoc, string(DocStatusDeprecated), uid); err != nil {
		t.Errorf("harness should attach artifact to deprecated doc: %v", err)
	}
	assertErrorCode(t, ValidateEntityArtifactAttach(RoleHarness, EntityTypeProject, string(ProjectStatusActive), "scrolls:project:scrolls"), ErrCodeValidationError, "project cannot take artifacts")

	// Doc edits
	if err := ValidateDocEdit(RoleAgent, DocStatusDraft, ActionReplaceDocBody, uid); err != nil {
		t.Errorf("agent replace_doc_body on draft should succeed: %v", err)
	}
	assertErrorCode(t, ValidateDocEdit(RoleAgent, DocStatusActive, ActionReplaceDocBody, uid), ErrCodeForbidden, "agent replace_doc_body on active")
	if err := ValidateDocEdit(RoleHarness, DocStatusActive, ActionReplaceDocBody, uid); err != nil {
		t.Errorf("harness replace_doc_body on active should succeed: %v", err)
	}
	if err := ValidateDocEdit(RoleAgent, DocStatusActive, ActionUpdateDocSection, uid); err != nil {
		t.Errorf("agent update_doc_section on active should succeed: %v", err)
	}
	assertErrorCode(t, ValidateDocEdit(RoleAgent, DocStatusDeprecated, ActionUpdateDocSection, uid), ErrCodeImmutableEntity, "deprecated doc edit agent")
	assertErrorCode(t, ValidateDocEdit(RoleHarness, DocStatusDeprecated, ActionAppendDoc, uid), ErrCodeImmutableEntity, "deprecated doc edit harness")

	// Doc and Project status transitions
	assertErrorCode(t, ValidateDocStatusTransition(RoleAgent, DocStatusDraft, DocStatusActive), ErrCodeForbidden, "agent set_doc_status")
	if err := ValidateDocStatusTransition(RoleHarness, DocStatusDraft, DocStatusActive); err != nil {
		t.Errorf("harness set_doc_status failed: %v", err)
	}
	assertErrorCode(t, ValidateDocStatusTransition(RoleHarness, DocStatusActive, DocStatusActive), ErrCodeInvalidTransition, "same doc status")

	assertErrorCode(t, ValidateProjectStatusTransition(RoleAgent, ProjectStatusActive, ProjectStatusPaused), ErrCodeForbidden, "agent set_project_status")
	if err := ValidateProjectStatusTransition(RoleHarness, ProjectStatusArchived, ProjectStatusActive); err != nil {
		t.Errorf("harness unarchive project failed: %v", err)
	}
	assertErrorCode(t, ValidateProjectStatusTransition(RoleHarness, ProjectStatusActive, ProjectStatusActive), ErrCodeInvalidTransition, "same project status")
}

func assertErrorCode(t *testing.T, err error, want ErrorCode, format string, args ...any) {
	t.Helper()
	if err == nil {
		t.Errorf(format+": expected error %q, got nil", append(args, want)...)
		return
	}
	got, ok := ErrorCodeOf(err)
	if !ok || got != want {
		t.Errorf(format+": error code = (%q, %v), want %q (err=%v)", append(args, got, ok, want, err)...)
	}
}
