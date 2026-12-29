package mcp

import (
	"context"
	"encoding/json"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
	"scrolls/internal/storage/artifacts"
)

type createProjectInput struct {
	Actor         string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID         string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	ID            string `json:"id" jsonschema:"Lowercase hyphen-separated project slug"`
	Prefix        string `json:"prefix" jsonschema:"Uppercase ticket ID prefix (e.g. SCROLLS)"`
	Title         string `json:"title" jsonschema:"Human-readable project title"`
	WorkspaceRoot string `json:"workspace_root,omitempty" jsonschema:"Absolute path to the project source workspace"`
	Body          string `json:"body,omitempty" jsonschema:"Markdown overview of the project"`
	CreatedAt     string `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp (harness only)"`
	UpdatedAt     string `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp (harness only)"`
	DryRun        bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk, SQLite, or audit; returns {dry_run: true, persisted: false, result: ...}"`
}

type updateProjectInput struct {
	Actor            string  `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string  `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string  `json:"project" jsonschema:"Project slug identifier"`
	ExpectedRevision string  `json:"expected_revision" jsonschema:"Current SHA-256 revision of project.md for optimistic locking"`
	Title            *string `json:"title,omitempty" jsonschema:"Updated project title"`
	WorkspaceRoot    *string `json:"workspace_root,omitempty" jsonschema:"Updated workspace_root path"`
	Body             *string `json:"body,omitempty" jsonschema:"Updated Markdown description"`
	DryRun           bool    `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk, SQLite, or audit; returns {dry_run: true, persisted: false, result: ...}"`
}

type setProjectStatusInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	Status           string `json:"status" jsonschema:"Target project status: active, paused, or archived"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of project.md for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk, SQLite, or audit; returns {dry_run: true, persisted: false, result: ...}"`
}

type worklogEntryInput struct {
	Timestamp string `json:"timestamp,omitempty" jsonschema:"Optional RFC3339 timestamp for the historical worklog entry"`
	Actor     string `json:"actor,omitempty" jsonschema:"Optional original author of the historical worklog entry"`
	RunID     string `json:"run_id,omitempty" jsonschema:"Optional run identifier of the historical worklog entry"`
	Body      string `json:"body" jsonschema:"Markdown progress note body"`
}

type createTicketInput struct {
	Actor            string              `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string              `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string              `json:"project" jsonschema:"Project slug identifier"`
	Title            string              `json:"title" jsonschema:"Ticket title"`
	Status           string              `json:"status,omitempty" jsonschema:"Initial ticket status: backlog, ready, in_progress, blocked, review, done, or canceled (agent: backlog only; harness: any status including done or canceled without worklog/evidence preconditions)"`
	Priority         string              `json:"priority,omitempty" jsonschema:"Ticket priority: low, medium, high, or critical"`
	Assignee         *string             `json:"assignee,omitempty" jsonschema:"Optional assignee identifier"`
	RequiresEvidence bool                `json:"requires_evidence,omitempty" jsonschema:"Whether at least one artifact is required before review"`
	Labels           []string            `json:"labels,omitempty" jsonschema:"Optional list of labels"`
	DependsOn        []string            `json:"depends_on,omitempty" jsonschema:"Optional list of blocking ticket IDs or UIDs"`
	RelatedADRs      []string            `json:"related_adrs,omitempty" jsonschema:"Optional list of related ADR IDs or UIDs"`
	ExternalSource   *string             `json:"external_source,omitempty" jsonschema:"Optional external system/source key for idempotent deduplication (requires external_id)"`
	ExternalID       *string             `json:"external_id,omitempty" jsonschema:"Optional external ticket ID (e.g. EXT-001); returns existing ticket if (external_source, external_id) already exists"`
	Body             string              `json:"body,omitempty" jsonschema:"Markdown ticket description (must not contain ## Worklog)"`
	Worklog          []worklogEntryInput `json:"worklog,omitempty" jsonschema:"Optional initial historical worklog entries (harness only)"`
	CreatedAt        string              `json:"created_at,omitempty" jsonschema:"Optional historical RFC3339 created_at timestamp (harness only)"`
	UpdatedAt        string              `json:"updated_at,omitempty" jsonschema:"Optional historical RFC3339 updated_at timestamp (harness only)"`
	DryRun           bool                `json:"dry_run,omitempty" jsonschema:"Validate and preview without allocating SEQ or writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

// An explicit null removes the assignment. An omitted field leaves it unchanged.
type optionalString struct {
	value *string
	set   bool
}

func (s *optionalString) UnmarshalJSON(raw []byte) error {
	s.set = true
	return json.Unmarshal(raw, &s.value)
}

type harnessCreateTicketInput struct {
	createTicketInput
	EpicID optionalString `json:"epic_id,omitempty" jsonschema:"Epic ID or UID in this project, or null for no epic."`
}

type updateTicketStatusInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	TicketID         string `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
	Status           string `json:"status" jsonschema:"Target ticket status"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ticket for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate transition and preconditions without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type appendTicketWorklogInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	TicketID         string `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
	Body             string `json:"body" jsonschema:"Markdown progress note to append to ## Worklog"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ticket for optimistic locking"`
	Timestamp        string `json:"timestamp,omitempty" jsonschema:"Optional historical RFC3339 timestamp for the worklog entry (harness only)"`
	EntryActor       string `json:"entry_actor,omitempty" jsonschema:"Optional original author name for historical worklog migration (harness only)"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type updateTicketFieldsInput struct {
	EpicID           optionalString `json:"epic_id,omitempty" jsonschema:"Assign by epic ID or UID. Use null to remove the assignment or omit to keep it."`
	Actor            string         `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string         `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string         `json:"project" jsonschema:"Project slug identifier"`
	TicketID         string         `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
	ExpectedRevision string         `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ticket for optimistic locking"`
	Title            *string        `json:"title,omitempty" jsonschema:"Updated ticket title"`
	Priority         *string        `json:"priority,omitempty" jsonschema:"Updated priority: low, medium, high, or critical"`
	Assignee         *string        `json:"assignee,omitempty" jsonschema:"Updated assignee (empty string clears assignee)"`
	RequiresEvidence *bool          `json:"requires_evidence,omitempty" jsonschema:"Updated requires_evidence flag"`
	Labels           *[]string      `json:"labels,omitempty" jsonschema:"Replacement labels list"`
	DependsOn        *[]string      `json:"depends_on,omitempty" jsonschema:"Replacement depends_on list (validated for cycles)"`
	RelatedADRs      *[]string      `json:"related_adrs,omitempty" jsonschema:"Replacement related_adrs list"`
	ExternalSource   *string        `json:"external_source,omitempty" jsonschema:"Updated external_source (empty string with empty external_id clears reference)"`
	ExternalID       *string        `json:"external_id,omitempty" jsonschema:"Updated external_id (checked for uniqueness within project)"`
	DryRun           bool           `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type updateTicketBodyInput struct {
	Actor            string `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string `json:"project" jsonschema:"Project slug identifier"`
	TicketID         string `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
	Body             string `json:"body" jsonschema:"Replacement Markdown description above ## Worklog"`
	ExpectedRevision string `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ticket for optimistic locking"`
	DryRun           bool   `json:"dry_run,omitempty" jsonschema:"Validate and preview without writing to disk; returns {dry_run: true, persisted: false, result: ...}"`
}

type collectArtifactItemInput struct {
	Path    string `json:"path" jsonschema:"Relative path inside project workspace_root"`
	Caption string `json:"caption,omitempty" jsonschema:"Human-readable description of the artifact"`
	Kind    string `json:"kind,omitempty" jsonschema:"Artifact kind: screenshot, script, log, report, archive, or other"`
}

type collectTicketArtifactsInput struct {
	Actor            string                     `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string                     `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	Project          string                     `json:"project" jsonschema:"Project slug identifier"`
	TicketID         string                     `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
	ExpectedRevision string                     `json:"expected_revision" jsonschema:"Current SHA-256 revision of the ticket for optimistic locking"`
	Mode             string                     `json:"mode,omitempty" jsonschema:"Collection mode: move (default, untracked only) or copy"`
	Items            []collectArtifactItemInput `json:"items" jsonschema:"List of workspace files to collect into the ticket artifact vault"`
	DryRun           bool                       `json:"dry_run,omitempty" jsonschema:"Run preflight, Git tracking, and size/hash checks without copying or removing files; returns {dry_run: true, persisted: false, result: ...}"`
}

type collectEntityArtifactsInput struct {
	Actor            string                     `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string                     `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	EntityUID        string                     `json:"entity_uid" jsonschema:"Canonical target entity UID (<project>:<type>:<local_id>) for ticket, adr, or doc"`
	ExpectedRevision string                     `json:"expected_revision,omitempty" jsonschema:"Optional expected SHA-256 revision of the target entity"`
	Mode             string                     `json:"mode,omitempty" jsonschema:"Collection mode: move (default, untracked only) or copy"`
	Items            []collectArtifactItemInput `json:"items" jsonschema:"List of workspace files to attach to the target entity"`
	DryRun           bool                       `json:"dry_run,omitempty" jsonschema:"Run preflight, Git tracking, and size/hash checks without copying or removing files; returns {dry_run: true, persisted: false, result: ...}"`
}

type ticketReferenceInput struct {
	Project  string `json:"project" jsonschema:"Project slug identifier"`
	TicketID string `json:"ticket_id" jsonschema:"Ticket local ID (e.g. SCROLLS-001)"`
}

type linkTicketCommitsInput struct {
	ticketReferenceInput
	Actor            string                  `json:"actor" jsonschema:"Identifier of the actor performing the operation"`
	RunID            string                  `json:"run_id" jsonschema:"Execution run identifier for audit correlation"`
	ExpectedRevision string                  `json:"expected_revision" jsonschema:"Current ticket Markdown revision for optimistic locking"`
	Commits          []app.TicketCommitInput `json:"commits" jsonschema:"One or more explicit local commits. No automatic HEAD selection."`
	DryRun           bool                    `json:"dry_run,omitempty" jsonschema:"Check local objects and preview the ticket without saving."`
}

type recordTicketVerificationInput struct {
	ticketReferenceInput
	Actor            string   `json:"actor" jsonschema:"Person or agent reporting the run."`
	RunID            string   `json:"run_id" jsonschema:"Execution identifier for audit correlation."`
	ExpectedRevision string   `json:"expected_revision" jsonschema:"Current ticket Markdown revision for optimistic locking."`
	TestedCommit     string   `json:"tested_commit" jsonschema:"Full local Git commit ID checked out at test time."`
	CoveredCommits   []string `json:"covered_commits" jsonschema:"Explicit ticket commit IDs covered by this run. Each must equal or be an ancestor of tested_commit."`
	Scope            string   `json:"scope" jsonschema:"Command or test suite, stored as text only."`
	Outcome          string   `json:"outcome" jsonschema:"passed (full declared scope), failed, partial or skipped."`
	Worktree         string   `json:"worktree" jsonschema:"clean or dirty at test time. A dirty run cannot verify the committed changes."`
	ArtifactID       string   `json:"artifact_id,omitempty" jsonschema:"Optional evidence already attached to this ticket."`
	DryRun           bool     `json:"dry_run,omitempty" jsonschema:"Validate and preview the report without saving it."`
}

func registerProjectTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	if role != domain.RoleHarness {
		return
	}

	registerTool(s, "create_project", "Create a new Scrolls project directory structure and project.md (harness only).", func(ctx context.Context, in createProjectInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
		if err != nil {
			return nil, err
		}
		out, err := svc.CreateProject(ctx, app.CreateProjectRequest{
			Caller:        caller,
			ID:            strings.TrimSpace(in.ID),
			Prefix:        strings.TrimSpace(in.Prefix),
			Title:         in.Title,
			WorkspaceRoot: in.WorkspaceRoot,
			Body:          in.Body,
			CreatedAt:     createdAt,
			UpdatedAt:     updatedAt,
			DryRun:        in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "update_project", "Update a project's title, workspace_root, or Markdown overview (harness only).", func(ctx context.Context, in updateProjectInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.UpdateProject(ctx, app.UpdateProjectRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			ExpectedRevision: rev,
			Title:            in.Title,
			WorkspaceRoot:    in.WorkspaceRoot,
			Body:             in.Body,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "set_project_status", "Transition a project status between active, paused, and archived (harness only).", func(ctx context.Context, in setProjectStatusInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.SetProjectStatus(ctx, app.SetProjectStatusRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			Status:           domain.ProjectStatus(strings.TrimSpace(in.Status)),
			ExpectedRevision: rev,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})
}

func convertWorklogInputs(items []worklogEntryInput) ([]app.WorklogEntryInput, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]app.WorklogEntryInput, 0, len(items))
	for _, item := range items {
		ts, err := parseOptionalRFC3339("worklog.timestamp", item.Timestamp)
		if err != nil {
			return nil, err
		}
		out = append(out, app.WorklogEntryInput{
			Timestamp: ts,
			Actor:     item.Actor,
			RunID:     item.RunID,
			Body:      item.Body,
		})
	}
	return out, nil
}

func registerTicketTools(s *sdkmcp.Server, svc *app.AppService, role domain.Role) {
	const createDescription = "Create a new ticket in a project with validated dependencies, related ADRs, optional external_id deduplication, and dry_run support."
	createTicket := func(ctx context.Context, in harnessCreateTicketInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		createdAt, err := parseOptionalRFC3339("created_at", in.CreatedAt)
		if err != nil {
			return nil, err
		}
		updatedAt, err := parseOptionalRFC3339("updated_at", in.UpdatedAt)
		if err != nil {
			return nil, err
		}
		worklogEntries, err := convertWorklogInputs(in.Worklog)
		if err != nil {
			return nil, err
		}
		out, err := svc.CreateTicket(ctx, app.CreateTicketRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			EpicID:           in.EpicID.value,
			EpicIDSet:        in.EpicID.set,
			Title:            in.Title,
			Status:           domain.TicketStatus(strings.TrimSpace(in.Status)),
			Priority:         domain.TicketPriority(strings.TrimSpace(in.Priority)),
			Assignee:         in.Assignee,
			RequiresEvidence: in.RequiresEvidence,
			Labels:           in.Labels,
			DependsOn:        in.DependsOn,
			RelatedADRs:      in.RelatedADRs,
			ExternalSource:   in.ExternalSource,
			ExternalID:       in.ExternalID,
			Body:             in.Body,
			Worklog:          worklogEntries,
			CreatedAt:        createdAt,
			UpdatedAt:        updatedAt,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	}
	if role == domain.RoleHarness {
		registerTool(s, "create_ticket", createDescription, createTicket)
	} else {
		registerTool(s, "create_ticket", createDescription, func(ctx context.Context, in createTicketInput) (any, error) {
			return createTicket(ctx, harnessCreateTicketInput{createTicketInput: in})
		})
	}

	registerTool(s, "update_ticket_status", "Transition a ticket status subject to role FSM, depends_on, Worklog, and evidence rules. This preserves assignee. To assign an existing ticket, Harness must call update_ticket_fields with assignee.", func(ctx context.Context, in updateTicketStatusInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.UpdateTicketStatus(ctx, app.UpdateTicketStatusRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			TicketID:         strings.TrimSpace(in.TicketID),
			Status:           domain.TicketStatus(strings.TrimSpace(in.Status)),
			ExpectedRevision: rev,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "list_ticket_commits", "List ticket links, local commit dates, subjects, changed paths, diff commands, verification summary and run history. Missing objects retain their links with an error.", func(ctx context.Context, in ticketReferenceInput) (any, error) {
		if err := domain.CheckRolePermission(role, domain.ActionListTicketCommits); err != nil {
			return nil, err
		}
		return svc.ListTicketCommits(ctx, strings.TrimSpace(in.Project), strings.TrimSpace(in.TicketID))
	})

	registerTool(s, "link_ticket_commits", "Link existing Git commits from workspace_root. Preserves previous links and ticket status. Records no test result.", func(ctx context.Context, in linkTicketCommitsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.LinkTicketCommits(ctx, app.LinkTicketCommitsRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project), TicketID: strings.TrimSpace(in.TicketID),
			ExpectedRevision: rev, Commits: in.Commits, DryRun: in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "record_ticket_verification", "Record a test report in the ticket and Worklog. Does not execute the command or change status.", func(ctx context.Context, in recordTicketVerificationInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		out, err := svc.RecordTicketVerification(ctx, app.RecordTicketVerificationRequest{
			Caller: caller, ProjectID: strings.TrimSpace(in.Project), TicketID: strings.TrimSpace(in.TicketID),
			ExpectedRevision: rev, TestedCommit: in.TestedCommit, CoveredCommits: in.CoveredCommits,
			Scope: in.Scope, Outcome: in.Outcome, Worktree: in.Worktree, ArtifactID: in.ArtifactID, DryRun: in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "append_ticket_worklog", "Append a structured progress entry to a ticket's ## Worklog section.", func(ctx context.Context, in appendTicketWorklogInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		ts, err := parseOptionalRFC3339("timestamp", in.Timestamp)
		if err != nil {
			return nil, err
		}
		out, err := svc.AppendTicketWorklog(ctx, app.AppendTicketWorklogRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			TicketID:         strings.TrimSpace(in.TicketID),
			Body:             in.Body,
			ExpectedRevision: rev,
			Timestamp:        ts,
			EntryActor:       in.EntryActor,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	if role == domain.RoleHarness {
		registerTool(s, "update_ticket_fields", "Update ticket metadata and epic membership (harness only).", func(ctx context.Context, in updateTicketFieldsInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			var priority *domain.TicketPriority
			if in.Priority != nil {
				p := domain.TicketPriority(strings.TrimSpace(*in.Priority))
				priority = &p
			}
			out, err := svc.UpdateTicketFields(ctx, app.UpdateTicketFieldsRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				EpicID:           in.EpicID.value,
				EpicIDSet:        in.EpicID.set,
				TicketID:         strings.TrimSpace(in.TicketID),
				ExpectedRevision: rev,
				Title:            in.Title,
				Priority:         priority,
				Assignee:         in.Assignee,
				RequiresEvidence: in.RequiresEvidence,
				Labels:           in.Labels,
				DependsOn:        in.DependsOn,
				RelatedADRs:      in.RelatedADRs,
				ExternalSource:   in.ExternalSource,
				ExternalID:       in.ExternalID,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})

		registerTool(s, "update_ticket_body", "Replace a ticket's Markdown description above ## Worklog without losing history (harness only).", func(ctx context.Context, in updateTicketBodyInput) (any, error) {
			caller, err := makeCaller(role, in.Actor, in.RunID)
			if err != nil {
				return nil, err
			}
			rev, err := requireExpectedRevision(in.ExpectedRevision)
			if err != nil {
				return nil, err
			}
			out, err := svc.UpdateTicketBody(ctx, app.UpdateTicketBodyRequest{
				Caller:           caller,
				ProjectID:        strings.TrimSpace(in.Project),
				TicketID:         strings.TrimSpace(in.TicketID),
				Body:             in.Body,
				ExpectedRevision: rev,
				DryRun:           in.DryRun,
			})
			return wrapDryRun(in.DryRun, out, err)
		})
	}

	registerTool(s, "collect_ticket_artifacts", "Safely move (untracked only) or copy evidence files from workspace_root into the ticket artifact vault and record them in ## Worklog.", func(ctx context.Context, in collectTicketArtifactsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		rev, err := requireExpectedRevision(in.ExpectedRevision)
		if err != nil {
			return nil, err
		}
		items := make([]artifacts.CollectItem, 0, len(in.Items))
		for _, item := range in.Items {
			items = append(items, artifacts.CollectItem{
				Path:    item.Path,
				Caption: item.Caption,
				Kind:    domain.ArtifactKind(strings.TrimSpace(item.Kind)),
			})
		}
		out, err := svc.CollectTicketArtifacts(ctx, app.CollectTicketArtifactsRequest{
			Caller:           caller,
			ProjectID:        strings.TrimSpace(in.Project),
			TicketID:         strings.TrimSpace(in.TicketID),
			ExpectedRevision: rev,
			Mode:             artifacts.CollectMode(strings.TrimSpace(in.Mode)),
			Items:            items,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "collect_entity_artifacts", "Attach workspace files (diagrams, mockups, logs, evidence) to a ticket, ADR, or documentation page by canonical UID.", func(ctx context.Context, in collectEntityArtifactsInput) (any, error) {
		caller, err := makeCaller(role, in.Actor, in.RunID)
		if err != nil {
			return nil, err
		}
		items := make([]artifacts.CollectItem, 0, len(in.Items))
		for _, item := range in.Items {
			items = append(items, artifacts.CollectItem{
				Path:    item.Path,
				Caption: item.Caption,
				Kind:    domain.ArtifactKind(strings.TrimSpace(item.Kind)),
			})
		}
		out, err := svc.CollectEntityArtifacts(ctx, app.CollectEntityArtifactsRequest{
			Caller:           caller,
			EntityUID:        strings.TrimSpace(in.EntityUID),
			ExpectedRevision: strings.TrimSpace(in.ExpectedRevision),
			Mode:             artifacts.CollectMode(strings.TrimSpace(in.Mode)),
			Items:            items,
			DryRun:           in.DryRun,
		})
		return wrapDryRun(in.DryRun, out, err)
	})

	registerTool(s, "list_ticket_artifacts", "List all evidence artifacts attached to a ticket.", func(ctx context.Context, in ticketReferenceInput) (any, error) {
		arts, err := svc.ListTicketArtifacts(ctx, strings.TrimSpace(in.Project), strings.TrimSpace(in.TicketID))
		if err != nil {
			return nil, err
		}
		if arts == nil {
			arts = []domain.ArtifactMeta{}
		}
		return map[string]any{"artifacts": arts}, nil
	})
}
