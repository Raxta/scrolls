package app

import (
	"context"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
	"scrolls/internal/storage/gitread"
)

type RecordTicketVerificationRequest struct {
	Caller           Caller
	ProjectID        string
	TicketID         string
	ExpectedRevision string
	TestedCommit     string
	CoveredCommits   []string
	Scope            string
	Outcome          string
	Worktree         string
	ArtifactID       string
	DryRun           bool
}

func (s *AppService) RecordTicketVerification(ctx context.Context, req RecordTicketVerificationRequest) (*domain.Ticket, error) {
	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uid.String())
	defer unlock()
	project, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionRecordVerification)
	if err != nil {
		return nil, err
	}
	ticket, original, err := s.repo.ReadTicket(req.ProjectID, req.TicketID)
	if err != nil {
		return nil, err
	}
	if err := checkRevision(uid.String(), req.ExpectedRevision, ticket.Revision); err != nil {
		return nil, err
	}
	run := domain.TicketVerification{
		Actor: req.Caller.Actor, RunID: req.Caller.RunID, RecordedAt: s.now(),
		TestedCommit: strings.ToLower(req.TestedCommit), CoveredCommits: slices.Clone(req.CoveredCommits),
		Scope: strings.TrimSpace(req.Scope), Outcome: req.Outcome, Worktree: req.Worktree, ArtifactID: req.ArtifactID,
	}
	for i, id := range run.CoveredCommits {
		run.CoveredCommits[i] = strings.ToLower(id)
	}
	ticket.Verifications = append(ticket.Verifications, run)
	ticket.UpdatedAt = run.RecordedAt
	entry := markdown.NewVerificationEntry(run)
	ticket.Worklog = append(ticket.Worklog, entry)
	data, err := markdown.FormatTicketWithEntry(ticket, original, entry)
	if err != nil {
		return nil, err
	}
	if run.ArtifactID != "" {
		items, err := s.vault.ReadTicketManifest(req.ProjectID, req.TicketID)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(items, func(a domain.ArtifactMeta) bool { return a.ArtifactID == run.ArtifactID }) {
			return nil, domain.NewValidationError("artifact_id", "not_attached", "evidence must be attached to this ticket")
		}
	}
	gitCtx, cancel := context.WithTimeout(ctx, ticketGitTimeout)
	defer cancel()
	if err := gitread.CheckCoverage(gitCtx, project.WorkspaceRoot, run.TestedCommit, run.CoveredCommits); err != nil {
		return nil, err
	}
	change, err := ticketChange(ticket, original, data, ticket.EpicID)
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		return ticket, nil
	}
	err = s.saveTicketFields(ctx, req.Caller, []ticketFieldChange{change}, []string{"verifications", "worklog"}, "ticket.record_verification")
	if code, _ := domain.ErrorCodeOf(err); err != nil && code != domain.ErrCodeIndexDirty {
		return nil, err
	}
	return ticket, err
}
