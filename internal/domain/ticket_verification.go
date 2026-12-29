package domain

import (
	"strings"
	"time"
)

// TicketVerification describes the checkout at test time, independently of
// the workspace at report time. CoveredCommits is explicit even for one link.
type TicketVerification struct {
	TestedCommit   string    `json:"tested_commit" yaml:"tested_commit"`
	CoveredCommits []string  `json:"covered_commits" yaml:"covered_commits"`
	Scope          string    `json:"scope" yaml:"scope"`
	Outcome        string    `json:"outcome" yaml:"outcome"`
	Worktree       string    `json:"worktree" yaml:"worktree"`
	ArtifactID     string    `json:"artifact_id,omitempty" yaml:"artifact_id,omitempty"`
	RecordedAt     time.Time `json:"recorded_at" yaml:"recorded_at"`
	Actor          string    `json:"actor" yaml:"actor"`
	RunID          string    `json:"run_id" yaml:"run_id"`
}

func ValidateTicketVerifications(links []TicketCommit, runs []TicketVerification) error {
	if len(runs) == 0 {
		return nil
	}
	linked := make(map[string]bool, len(links))
	for _, link := range links {
		linked[link.CommitID] = true
	}
	for _, run := range runs {
		if err := ValidateCommitID(run.TestedCommit); err != nil {
			return err
		}
		if len(run.CoveredCommits) == 0 {
			return NewValidationError("covered_commits", "empty", "supply the ticket commits covered by this run")
		}
		seen := make(map[string]bool, len(run.CoveredCommits))
		for _, id := range run.CoveredCommits {
			if !linked[id] || seen[id] || len(id) != len(run.TestedCommit) {
				return NewValidationError("covered_commits", "invalid_coverage", "each covered commit must be a distinct link on this ticket with the same Git hash format")
			}
			seen[id] = true
		}
		switch run.Outcome {
		case "passed", "failed", "partial", "skipped":
		default:
			return NewValidationError("outcome", "invalid_outcome", "expected passed, failed, partial or skipped")
		}
		if run.Worktree != "clean" && run.Worktree != "dirty" {
			return NewValidationError("worktree", "invalid_worktree", "specify clean or dirty at test time")
		}
		if strings.TrimSpace(run.Scope) == "" {
			return NewValidationError("scope", "empty", "supply the command or test suite")
		}
		if run.ArtifactID != "" {
			if err := ValidateArtifactID(run.ArtifactID); err != nil {
				return err
			}
		}
		if run.RecordedAt.IsZero() || strings.TrimSpace(run.Actor) == "" || strings.TrimSpace(run.RunID) == "" ||
			strings.ContainsAny(run.Actor, "|\r\n") || strings.ContainsAny(run.RunID, "\r\n") {
			return NewValidationError("verifications", "invalid_metadata", "each run requires a time, actor and run_id valid for Worklog")
		}
	}
	return nil
}

type VerificationSummary struct {
	State             string               `json:"state"`
	NeedsVerification bool                 `json:"needs_verification"`
	CurrentRun        *int                 `json:"current_run,omitempty"`
	Commits           []CommitVerification `json:"commits"`
}

type CommitVerification struct {
	CommitID string `json:"commit_id"`
	Active   bool   `json:"active"`
	LastRun  *int   `json:"last_run,omitempty"`
}

// Run indices refer to the append-only verifications array. Only a run over
// the exact active set can supersede another result for that set.
func (t *Ticket) VerificationSummary() VerificationSummary {
	out := VerificationSummary{State: "no_record", Commits: make([]CommitVerification, len(t.Commits))}
	pos := make(map[string]int, len(t.Commits))
	active := 0
	for i, link := range t.Commits {
		out.Commits[i] = CommitVerification{CommitID: link.CommitID, Active: true}
		pos[link.CommitID] = i
		for _, old := range link.Replaces {
			out.Commits[pos[old]].Active = false
		}
		active += 1 - len(link.Replaces)
	}
	if len(t.Verifications) > 0 {
		out.State = "stale"
	}
	for i, run := range t.Verifications {
		matches := len(run.CoveredCommits) == active
		for _, id := range run.CoveredCommits {
			link := &out.Commits[pos[id]]
			link.LastRun = &i
			matches = matches && link.Active
		}
		if matches {
			out.CurrentRun = &i
			out.State = run.Outcome
			if run.Worktree == "dirty" {
				out.State = "dirty"
			}
		}
	}
	out.NeedsVerification = active > 0 && out.State != "passed"
	return out
}
