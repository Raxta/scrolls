package fsrepo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"

	"scrolls/internal/domain"
)

var (
	ticketFilenameRe = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)\.md$`)
	epicFilenameRe   = regexp.MustCompile(`^EPIC-([0-9]+)\.md$`)
	adrFilenameRe    = regexp.MustCompile(`^ADR-([0-9]+)\.md$`)
	ticketIDParseRe  = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)
	epicIDParseRe    = regexp.MustCompile(`^EPIC-([0-9]+)$`)
	adrIDParseRe     = regexp.MustCompile(`^ADR-([0-9]+)$`)
)

// SeqCounters maintains thread-safe per-project sequence counters for tickets, epics and ADRs.
// Initialization scans filenames directly on disk (without parsing YAML) so that files
// with corrupted frontmatter still reserve their sequence numbers and are never overwritten.
type SeqCounters struct {
	mu      sync.Mutex
	tickets map[string]int
	epics   map[string]int
	adrs    map[string]int
}

// NewSeqCounters creates an empty SeqCounters registry.
func NewSeqCounters() *SeqCounters {
	return &SeqCounters{
		tickets: make(map[string]int),
		epics:   make(map[string]int),
		adrs:    make(map[string]int),
	}
}

// FormatTicketID formats a ticket identifier using zero-padded 3+ digit sequence numbers
// (e.g. "SCROLLS-001", "SCROLLS-1000").
func FormatTicketID(prefix string, seq int) string {
	return fmt.Sprintf("%s-%03d", prefix, seq)
}

// FormatEpicID formats an epic ID with at least three digits.
func FormatEpicID(seq int) string {
	return fmt.Sprintf("EPIC-%03d", seq)
}

// FormatADRID formats an ADR identifier using zero-padded 3+ digit sequence numbers
// (e.g. "ADR-001", "ADR-1000").
func FormatADRID(seq int) string {
	return fmt.Sprintf("ADR-%03d", seq)
}

// ScanAll initializes the counters for each project directory on disk.
func (s *SeqCounters) ScanAll(projectsDir string) error {
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read projects directory %q: %w", projectsDir, err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := s.ScanProject(projectsDir, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

// ScanProject inspects tickets/, epics/ and adr/ filenames under projectsDir/<projectID> and
// updates the in-memory counters to at least the highest sequence number present on disk.
func (s *SeqCounters) ScanProject(projectsDir, projectID string) error {
	maxTicket, err := scanMaxSeq(filepath.Join(projectsDir, projectID, "tickets"), ticketFilenameRe, 2)
	if err != nil {
		return err
	}
	maxEpic, err := scanMaxSeq(filepath.Join(projectsDir, projectID, "epics"), epicFilenameRe, 1)
	if err != nil {
		return err
	}
	maxADR, err := scanMaxSeq(filepath.Join(projectsDir, projectID, "adr"), adrFilenameRe, 1)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if maxTicket > s.tickets[projectID] {
		s.tickets[projectID] = maxTicket
	}
	if maxEpic > s.epics[projectID] {
		s.epics[projectID] = maxEpic
	}
	if maxADR > s.adrs[projectID] {
		s.adrs[projectID] = maxADR
	}
	return nil
}

// NextTicketSeq allocates and returns the next ticket sequence number for projectID.
func (s *SeqCounters) NextTicketSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickets[projectID]++
	return s.tickets[projectID]
}

// NextTicketID validates projectID and prefix, allocates the next sequence number,
// and returns the formatted ticket ID (e.g. "SCROLLS-001").
func (s *SeqCounters) NextTicketID(projectID, prefix string) (string, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return "", err
	}
	if err := domain.ValidateProjectPrefix(prefix); err != nil {
		return "", err
	}
	seq := s.NextTicketSeq(projectID)
	return FormatTicketID(prefix, seq), nil
}

// NextEpicSeq allocates the next epic sequence number for projectID.
func (s *SeqCounters) NextEpicSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epics[projectID]++
	return s.epics[projectID]
}

// NextEpicID validates projectID and allocates the next epic ID.
func (s *SeqCounters) NextEpicID(projectID string) (string, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return "", err
	}
	return FormatEpicID(s.NextEpicSeq(projectID)), nil
}

// NextADRSeq allocates and returns the next ADR sequence number for projectID.
func (s *SeqCounters) NextADRSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adrs[projectID]++
	return s.adrs[projectID]
}

// NextADRID validates projectID, allocates the next ADR sequence number,
// and returns the formatted ADR ID (e.g. "ADR-001").
func (s *SeqCounters) NextADRID(projectID string) (string, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return "", err
	}
	seq := s.NextADRSeq(projectID)
	return FormatADRID(seq), nil
}

// CurrentTicketSeq returns the highest allocated or observed ticket sequence number for projectID.
func (s *SeqCounters) CurrentTicketSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tickets[projectID]
}

// CurrentEpicSeq returns the highest allocated or observed epic number for projectID.
func (s *SeqCounters) CurrentEpicSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epics[projectID]
}

// CurrentADRSeq returns the highest allocated or observed ADR sequence number for projectID.
func (s *SeqCounters) CurrentADRSeq(projectID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adrs[projectID]
}

// ObserveTicketID ensures the project's ticket counter is at least the sequence number in ticketID.
func (s *SeqCounters) ObserveTicketID(projectID, ticketID string) {
	m := ticketIDParseRe.FindStringSubmatch(ticketID)
	if len(m) != 3 {
		return
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.tickets[projectID] {
		s.tickets[projectID] = n
	}
}

// ObserveEpicID reserves the number of an epic written with an explicit ID.
func (s *SeqCounters) ObserveEpicID(projectID, epicID string) {
	m := epicIDParseRe.FindStringSubmatch(epicID)
	if len(m) != 2 {
		return
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.epics[projectID] {
		s.epics[projectID] = n
	}
}

// ObserveADRID ensures the project's ADR counter is at least the sequence number in adrID.
func (s *SeqCounters) ObserveADRID(projectID, adrID string) {
	m := adrIDParseRe.FindStringSubmatch(adrID)
	if len(m) != 2 {
		return
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > s.adrs[projectID] {
		s.adrs[projectID] = n
	}
}

func scanMaxSeq(dir string, pattern *regexp.Regexp, seqGroup int) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("read directory %q: %w", dir, err)
	}

	maxSeq := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		matches := pattern.FindStringSubmatch(entry.Name())
		if len(matches) <= seqGroup {
			continue
		}
		n, err := strconv.Atoi(matches[seqGroup])
		if err != nil {
			continue
		}
		if n > maxSeq {
			maxSeq = n
		}
	}
	return maxSeq, nil
}
