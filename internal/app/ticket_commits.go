package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/storage/gitread"
	"scrolls/internal/storage/sqlite"
)

type TicketCommitInput struct {
	CommitID string   `json:"commit_id" jsonschema:"Full local Git commit ID (40 or 64 hexadecimal digits)."`
	Replaces []string `json:"replaces,omitempty" jsonschema:"Earlier active commit IDs on this ticket replaced by this commit."`
}

type LinkTicketCommitsRequest struct {
	Caller           Caller
	ProjectID        string
	TicketID         string
	ExpectedRevision string
	Commits          []TicketCommitInput
	DryRun           bool
}

type TicketCommitDetail struct {
	domain.TicketCommit
	Git   *gitread.Commit     `json:"git,omitempty"`
	Error *domain.DomainError `json:"error,omitempty"`
}

type TicketCommitList struct {
	UID           string                      `json:"uid"`
	Revision      string                      `json:"revision"`
	Status        domain.TicketStatus         `json:"status"`
	ClosedAt      *time.Time                  `json:"closed_at,omitempty"`
	Commits       []TicketCommitDetail        `json:"commits"`
	Verification  domain.VerificationSummary  `json:"verification"`
	Verifications []domain.TicketVerification `json:"verifications,omitempty"`
}

const ticketGitTimeout = 15 * time.Second

func (s *AppService) LinkTicketCommits(ctx context.Context, req LinkTicketCommitsRequest) (*domain.Ticket, error) {
	uid, err := domain.NewEntityUID(req.ProjectID, domain.EntityTypeTicket, req.TicketID)
	if err != nil {
		return nil, err
	}
	unlock := s.locks.LockProjectAndEntity(req.ProjectID, uid.String())
	defer unlock()
	project, err := s.projectForMutation(req.Caller, req.ProjectID, domain.ActionLinkTicketCommits)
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
	if len(req.Commits) == 0 {
		return nil, domain.NewValidationError("commits", "empty", "supply at least one local commit ID")
	}

	now := s.now()
	before := len(ticket.Commits)
	known := make(map[string][]string, before)
	for _, link := range ticket.Commits {
		known[link.CommitID] = link.Replaces
	}
	for _, item := range req.Commits {
		id := strings.ToLower(item.CommitID)
		replaces := slices.Clone(item.Replaces)
		for i, old := range replaces {
			replaces[i] = strings.ToLower(old)
		}
		if previous, ok := known[id]; ok {
			if len(replaces) > 0 && !slices.Equal(previous, replaces) {
				return nil, domain.NewValidationError("replaces", "immutable_link", "cannot change an existing replacement")
			}
			continue
		}
		ticket.Commits = append(ticket.Commits, domain.TicketCommit{
			CommitID: id, Replaces: replaces, Actor: req.Caller.Actor, RunID: req.Caller.RunID, LinkedAt: now,
		})
		known[id] = replaces
	}
	if len(ticket.Commits) == before {
		return ticket, nil
	}
	change, err := prepareTicketFields(ticket, original, ticket.EpicID, now)
	if err != nil {
		return nil, err
	}
	change.linkedCommits = ticket.Commits[before:]
	gitCtx, cancel := context.WithTimeout(ctx, ticketGitTimeout)
	defer cancel()
	for _, link := range change.linkedCommits {
		if err := gitread.Check(gitCtx, project.WorkspaceRoot, link.CommitID); err != nil {
			return nil, err
		}
	}
	if req.DryRun {
		return ticket, nil
	}
	err = s.saveTicketFields(ctx, req.Caller, []ticketFieldChange{change}, []string{"commits"}, "ticket.link_commits")
	if code, _ := domain.ErrorCodeOf(err); err != nil && code != domain.ErrCodeIndexDirty {
		return nil, err
	}
	return ticket, err
}

func (s *AppService) ListTicketCommits(ctx context.Context, projectID, ticketID string) (*TicketCommitList, error) {
	project, _, err := s.repo.ReadProject(projectID)
	if err != nil {
		return nil, err
	}
	ticket, _, err := s.repo.ReadTicket(projectID, ticketID)
	if err != nil {
		return nil, err
	}
	out := &TicketCommitList{UID: ticket.UID().String(), Revision: ticket.Revision, Status: ticket.Status,
		Verification: ticket.VerificationSummary(), Verifications: ticket.Verifications,
		Commits: make([]TicketCommitDetail, 0, len(ticket.Commits))}
	// A later edit can move updated_at. An imported closed ticket may have no transition.
	if ticket.Status == domain.TicketStatusDone || ticket.Status == domain.TicketStatusCanceled {
		events, err := s.db.ListAuditEvents(ctx, sqlite.ListAuditOptions{EntityUID: out.UID, Action: "ticket.set_status", Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(events) > 0 && events[0].Details["to"] == string(ticket.Status) {
			out.ClosedAt = &events[0].Timestamp
		}
	}

	gitCtx, cancel := context.WithTimeout(ctx, ticketGitTimeout)
	defer cancel()
	for _, link := range ticket.Commits {
		info, err := gitread.Inspect(gitCtx, project.WorkspaceRoot, link.CommitID)
		detail := TicketCommitDetail{TicketCommit: link, Git: info}
		if err != nil {
			var ok bool
			if detail.Error, ok = domain.AsDomainError(err); !ok {
				return nil, err
			}
		}
		out.Commits = append(out.Commits, detail)
	}
	return out, nil
}
