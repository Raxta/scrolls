package fsrepo

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"scrolls/internal/domain"
)

func TestSeqCountersScanIncludesCorruptedYAMLFiles(t *testing.T) {
	projectsDir := filepath.Join(t.TempDir(), "projects")
	ticketsDir := filepath.Join(projectsDir, "scrolls", "tickets")
	adrDir := filepath.Join(projectsDir, "scrolls", "adr")

	if err := os.MkdirAll(ticketsDir, 0o755); err != nil {
		t.Fatalf("mkdir tickets: %v", err)
	}
	if err := os.MkdirAll(adrDir, 0o755); err != nil {
		t.Fatalf("mkdir adr: %v", err)
	}

	// Valid-looking file with low SEQ.
	mustWriteFile(t, filepath.Join(ticketsDir, "SCROLLS-001.md"), "---\ntype: ticket\nid: SCROLLS-001\n---\n")
	// Corrupted YAML file with high SEQ: must still be counted so it is never overwritten.
	mustWriteFile(t, filepath.Join(ticketsDir, "SCROLLS-042.md"), "::: NOT VALID YAML AT ALL {{{{ \x00\xff")
	// Non-ticket files and subdirectories should be ignored.
	mustWriteFile(t, filepath.Join(ticketsDir, "README.md"), "# ignore me")
	mustWriteFile(t, filepath.Join(ticketsDir, ".tmp-999"), "temp")
	if err := os.MkdirAll(filepath.Join(ticketsDir, "SCROLLS-999.md"), 0o755); err != nil {
		t.Fatalf("mkdir fake dir: %v", err)
	}

	// ADRs: valid low SEQ + corrupted high SEQ.
	mustWriteFile(t, filepath.Join(adrDir, "ADR-002.md"), "---\ntype: adr\nid: ADR-002\n---\n")
	mustWriteFile(t, filepath.Join(adrDir, "ADR-015.md"), "broken: [unterminated")
	mustWriteFile(t, filepath.Join(adrDir, "notes.md"), "not an adr")

	// Second project with independent counters.
	otherTicketsDir := filepath.Join(projectsDir, "payments", "tickets")
	if err := os.MkdirAll(otherTicketsDir, 0o755); err != nil {
		t.Fatalf("mkdir other tickets: %v", err)
	}
	mustWriteFile(t, filepath.Join(otherTicketsDir, "PAY-007.md"), "")

	counters := NewSeqCounters()
	if err := counters.ScanAll(projectsDir); err != nil {
		t.Fatalf("ScanAll() error = %v", err)
	}

	if got := counters.CurrentTicketSeq("scrolls"); got != 42 {
		t.Fatalf("CurrentTicketSeq(scrolls) = %d, want 42", got)
	}
	if got := counters.CurrentADRSeq("scrolls"); got != 15 {
		t.Fatalf("CurrentADRSeq(scrolls) = %d, want 15", got)
	}
	if got := counters.CurrentTicketSeq("payments"); got != 7 {
		t.Fatalf("CurrentTicketSeq(payments) = %d, want 7", got)
	}
	if got := counters.CurrentADRSeq("payments"); got != 0 {
		t.Fatalf("CurrentADRSeq(payments) = %d, want 0", got)
	}

	nextTicket, err := counters.NextTicketID("scrolls", "SCROLLS")
	if err != nil {
		t.Fatalf("NextTicketID() error = %v", err)
	}
	if nextTicket != "SCROLLS-043" {
		t.Fatalf("NextTicketID() = %q, want %q", nextTicket, "SCROLLS-043")
	}

	nextADR, err := counters.NextADRID("scrolls")
	if err != nil {
		t.Fatalf("NextADRID() error = %v", err)
	}
	if nextADR != "ADR-016" {
		t.Fatalf("NextADRID() = %q, want %q", nextADR, "ADR-016")
	}
}

func TestEpicCountersRecoverByProject(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Even a ticket with the EPIC prefix belongs to a separate sequence.
	for _, rel := range []string{
		"projects/legacy/tickets/OLD-001.md",
		"projects/scrolls/tickets/EPIC-053.md",
		"projects/scrolls/adr/ADR-012.md",
		"projects/scrolls/epics/EPIC-002.md",
		"projects/scrolls/epics/EPIC-039.md",
		"projects/scrolls/epics/EPIC-888.md.tmp",
		"projects/scrolls/epics/ADR-999.md",
		"projects/other/epics/EPIC-004.md",
	} {
		if err := repo.WriteFileAtomic(rel, []byte("broken: [")); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	if exists, err := repo.Exists("projects/legacy/epics"); err != nil || exists {
		t.Fatalf("Init should leave the legacy project untouched: exists=%v, err=%v", exists, err)
	}
	for project, want := range map[string]int{"legacy": 0, "scrolls": 39, "other": 4} {
		if got := repo.CurrentEpicSeq(project); got != want {
			t.Fatalf("CurrentEpicSeq(%s) = %d, want %d", project, got, want)
		}
		if got := repo.NextEpicSeq(project); got != want+1 {
			t.Fatalf("NextEpicSeq(%s) = %d, want %d", project, got, want+1)
		}
	}
	if err := repo.WriteFileAtomic("projects/scrolls/epics/EPIC-1000.md", nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.InitCounters(); err != nil {
		t.Fatal(err)
	}
	if id, err := repo.NextEpicID("scrolls"); err != nil || id != "EPIC-1001" {
		t.Fatalf("NextEpicID after rescan = %q, %v", id, err)
	}
	if repo.CurrentEpicSeq("other") != 5 || repo.CurrentEpicSeq("legacy") != 1 {
		t.Fatal("rescan lost previously allocated epic numbers")
	}
	if repo.CurrentTicketSeq("scrolls") != 53 || repo.CurrentADRSeq("scrolls") != 12 {
		t.Fatal("epic allocation changed ticket or ADR counters")
	}
}

func TestSeqCountersFormattingBeyondThreeDigits(t *testing.T) {
	if got := FormatTicketID("SCROLLS", 1); got != "SCROLLS-001" {
		t.Fatalf("FormatTicketID(1) = %q, want SCROLLS-001", got)
	}
	if got := FormatTicketID("SCROLLS", 1000); got != "SCROLLS-1000" {
		t.Fatalf("FormatTicketID(1000) = %q, want SCROLLS-1000", got)
	}
	if got := FormatEpicID(1); got != "EPIC-001" {
		t.Fatalf("FormatEpicID(1) = %q, want EPIC-001", got)
	}
	if got := FormatEpicID(1000); got != "EPIC-1000" {
		t.Fatalf("FormatEpicID(1000) = %q, want EPIC-1000", got)
	}
	if got := FormatADRID(9); got != "ADR-009" {
		t.Fatalf("FormatADRID(9) = %q, want ADR-009", got)
	}
	if got := FormatADRID(1234); got != "ADR-1234" {
		t.Fatalf("FormatADRID(1234) = %q, want ADR-1234", got)
	}
}

func TestSeqCountersValidationErrors(t *testing.T) {
	counters := NewSeqCounters()

	if _, err := counters.NextTicketID("../evil", "SCROLLS"); err == nil {
		t.Fatal("expected validation error for invalid project slug")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("error code = %q, want %q", code, domain.ErrCodeValidationError)
	}

	if _, err := counters.NextTicketID("scrolls", "bad_prefix"); err == nil {
		t.Fatal("expected validation error for invalid prefix")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("error code = %q, want %q", code, domain.ErrCodeValidationError)
	}

	if _, err := counters.NextEpicID("INVALID"); err == nil || counters.CurrentEpicSeq("INVALID") != 0 {
		t.Fatalf("NextEpicID must reject invalid projects before allocation: %v", err)
	}

	if _, err := counters.NextADRID("INVALID"); err == nil {
		t.Fatal("expected validation error for invalid project slug")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("error code = %q, want %q", code, domain.ErrCodeValidationError)
	}
}

func TestSeqCountersConcurrentAllocation(t *testing.T) {
	counters := NewSeqCounters()
	const workers = 20
	const perWorker = 50
	const total = workers * perWorker

	ticketCh := make(chan string, total)
	epicCh := make(chan int, total)
	adrCh := make(chan string, total)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				tid, err := counters.NextTicketID("scrolls", "SCROLLS")
				if err != nil {
					t.Errorf("NextTicketID() error = %v", err)
					return
				}
				ticketCh <- tid
				epicCh <- counters.NextEpicSeq("scrolls")

				aid, err := counters.NextADRID("scrolls")
				if err != nil {
					t.Errorf("NextADRID() error = %v", err)
					return
				}
				adrCh <- aid
			}
		}()
	}

	wg.Wait()
	close(ticketCh)
	close(epicCh)
	close(adrCh)

	seenTickets := make(map[string]bool, total)
	for id := range ticketCh {
		if seenTickets[id] {
			t.Fatalf("duplicate ticket ID allocated: %s", id)
		}
		seenTickets[id] = true
	}
	if len(seenTickets) != total {
		t.Fatalf("allocated %d unique ticket IDs, want %d", len(seenTickets), total)
	}

	seenEpics := make(map[int]bool, total)
	for seq := range epicCh {
		if seenEpics[seq] || seq < 1 || seq > total {
			t.Fatalf("duplicate or invalid epic sequence number: %d", seq)
		}
		seenEpics[seq] = true
	}
	if len(seenEpics) != total {
		t.Fatalf("allocated %d unique epic numbers, want %d", len(seenEpics), total)
	}

	seenADRs := make(map[string]bool, total)
	for id := range adrCh {
		if seenADRs[id] {
			t.Fatalf("duplicate ADR ID allocated: %s", id)
		}
		seenADRs[id] = true
	}
	if len(seenADRs) != total {
		t.Fatalf("allocated %d unique ADR IDs, want %d", len(seenADRs), total)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
}
