package domain

import (
	"regexp"
	"strings"
	"time"
)

// TicketCommit records a link independently of the current contents of the workspace.
type TicketCommit struct {
	CommitID string    `json:"commit_id" yaml:"commit_id"`
	Replaces []string  `json:"replaces,omitempty" yaml:"replaces,omitempty"`
	Actor    string    `json:"actor" yaml:"actor"`
	RunID    string    `json:"run_id" yaml:"run_id"`
	LinkedAt time.Time `json:"linked_at" yaml:"linked_at"`
}

var commitIDPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func ValidateCommitID(id string) error {
	if !commitIDPattern.MatchString(id) {
		return NewValidationError("commit_id", "invalid_commit_id", "expected a full SHA-1 or SHA-256 Git commit ID")
	}
	return nil
}

// Replacements only point back to active links. This keeps the history acyclic.
func ValidateTicketCommits(links []TicketCommit) error {
	active := make(map[string]bool, len(links))
	for _, link := range links {
		if err := ValidateCommitID(link.CommitID); err != nil {
			return err
		}
		if _, ok := active[link.CommitID]; ok {
			return NewValidationError("commits", "duplicate_commit", "each commit can be linked only once per ticket")
		}
		if strings.TrimSpace(link.Actor) == "" || strings.TrimSpace(link.RunID) == "" || link.LinkedAt.IsZero() {
			return NewValidationError("commits", "missing_metadata", "each link requires actor, run_id and linked_at")
		}
		for _, old := range link.Replaces {
			if !active[old] {
				return NewValidationError("replaces", "inactive_commit", "each replacement must reference an earlier active link in this ticket")
			}
			active[old] = false
		}
		active[link.CommitID] = true
	}
	return nil
}
