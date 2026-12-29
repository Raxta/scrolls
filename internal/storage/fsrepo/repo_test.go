package fsrepo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/lockmgr"
	"scrolls/internal/markdown"
)

func TestRepositoryInitCreatesLayoutAndGitFiles(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	repo, err := New(dataDir)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	for _, dir := range []string{"_index", "_audit", "_artifacts", "projects"} {
		info, err := os.Stat(filepath.Join(dataDir, dir))
		if err != nil {
			t.Fatalf("expected directory %q to exist: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("expected %q to be a directory", dir)
		}
	}

	gitignoreBytes, err := os.ReadFile(filepath.Join(dataDir, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	gitignore := string(gitignoreBytes)
	if strings.Contains(gitignore, "\r") {
		t.Fatalf(".gitignore must use LF line endings, got %q", gitignore)
	}
	if !strings.Contains(gitignore, "_index/\n") || !strings.Contains(gitignore, "_artifacts/\n") {
		t.Fatalf(".gitignore missing required entries: %q", gitignore)
	}

	gitattrBytes, err := os.ReadFile(filepath.Join(dataDir, ".gitattributes"))
	if err != nil {
		t.Fatalf("read .gitattributes: %v", err)
	}
	gitattr := string(gitattrBytes)
	if strings.Contains(gitattr, "\r") {
		t.Fatalf(".gitattributes must use LF line endings, got %q", gitattr)
	}
	if !strings.Contains(gitattr, "*.md text eol=lf\n") || !strings.Contains(gitattr, "*.jsonl text eol=lf\n") {
		t.Fatalf(".gitattributes missing required entries: %q", gitattr)
	}

	// Verify Init is idempotent and preserves custom user entries.
	customIgnore := "# custom\n*.tmp\n_index/\n"
	if err := os.WriteFile(filepath.Join(dataDir, ".gitignore"), []byte(customIgnore), 0o644); err != nil {
		t.Fatalf("write custom .gitignore: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("second Init() error = %v", err)
	}
	updatedIgnoreBytes, err := os.ReadFile(filepath.Join(dataDir, ".gitignore"))
	if err != nil {
		t.Fatalf("read updated .gitignore: %v", err)
	}
	updatedIgnore := string(updatedIgnoreBytes)
	if !strings.Contains(updatedIgnore, "*.tmp\n") || !strings.Contains(updatedIgnore, "_artifacts/\n") {
		t.Fatalf("expected custom line preserved and missing rule appended, got %q", updatedIgnore)
	}
}

func TestRepositoryPathTraversalAndAbsolutePathsRejected(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	repo, err := New(dataDir)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	badPaths := []string{
		"",
		"..",
		"../outside.md",
		"projects/../../outside.md",
		"projects/scrolls/../other/project.md",
		`projects\..\..\outside.md`,
		"/etc/passwd",
		`\Windows\System32\drivers\etc\hosts`,
		`C:\Windows\win.ini`,
		`\\server\share\file.md`,
		"projects/scrolls/bad\x00name.md",
	}

	for _, p := range badPaths {
		t.Run("reject_"+strings.ReplaceAll(p, "/", "_"), func(t *testing.T) {
			if _, err := repo.ResolvePath(p); err == nil {
				t.Fatalf("ResolvePath(%q) succeeded, expected VALIDATION_ERROR", p)
			} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
				t.Fatalf("ResolvePath(%q) error code = %q, want %q (err=%v)", p, code, domain.ErrCodeValidationError, err)
			}

			if _, err := repo.ReadFile(p); err == nil {
				t.Fatalf("ReadFile(%q) succeeded, expected VALIDATION_ERROR", p)
			} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
				t.Fatalf("ReadFile(%q) error code = %q, want %q", p, code, domain.ErrCodeValidationError)
			}

			if err := repo.WriteFileAtomic(p, []byte("x")); err == nil {
				t.Fatalf("WriteFileAtomic(%q) succeeded, expected VALIDATION_ERROR", p)
			} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
				t.Fatalf("WriteFileAtomic(%q) error code = %q, want %q", p, code, domain.ErrCodeValidationError)
			}
		})
	}
}

func TestRepositorySymlinkEscapeRejected(t *testing.T) {
	base := t.TempDir()
	outsideDir := filepath.Join(base, "outside")
	dataDir := filepath.Join(base, "data")

	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	repo, err := New(dataDir)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	// 1. Symlink to a file outside dataDir.
	fileLink := filepath.Join(dataDir, "projects", "escape-file.md")
	if err := os.Symlink(outsideFile, fileLink); err != nil {
		t.Skipf("os.Symlink not permitted in this environment: %v", err)
	}

	if _, err := repo.ResolvePath("projects/escape-file.md"); err == nil {
		t.Fatal("expected VALIDATION_ERROR for file symlink outside data-dir")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("file symlink error code = %q, want %q", code, domain.ErrCodeValidationError)
	}

	// 2. Symlink to a directory outside dataDir, targeting a non-existent child file.
	dirLink := filepath.Join(dataDir, "projects", "escape-dir")
	if err := os.Symlink(outsideDir, dirLink); err != nil {
		t.Fatalf("create dir symlink: %v", err)
	}

	if _, err := repo.ResolvePath("projects/escape-dir/new-file.md"); err == nil {
		t.Fatal("expected VALIDATION_ERROR for directory symlink outside data-dir")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("dir symlink error code = %q, want %q", code, domain.ErrCodeValidationError)
	}

	// 3. Dangling symlink pointing outside dataDir.
	danglingLink := filepath.Join(dataDir, "projects", "dangling.md")
	if err := os.Symlink(filepath.Join(outsideDir, "nonexistent.md"), danglingLink); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}
	if _, err := repo.ResolvePath("projects/dangling.md"); err == nil {
		t.Fatal("expected VALIDATION_ERROR for dangling symlink")
	} else if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("dangling symlink error code = %q, want %q", code, domain.ErrCodeValidationError)
	}
}

func TestRepositoryEntityReadWriteRoundtrip(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	repo, err := New(dataDir)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)

	proj := &domain.Project{
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls Tracker",
		Status:        domain.ProjectStatusActive,
		WorkspaceRoot: "C:/Projects/demo",
		Body:          "Project overview.",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	rev, rel, err := repo.WriteProject(proj)
	if err != nil {
		t.Fatalf("WriteProject() error = %v", err)
	}
	if rel != "projects/scrolls/project.md" {
		t.Fatalf("project rel = %q, want projects/scrolls/project.md", rel)
	}
	gotProj, rawProj, err := repo.ReadProject("scrolls")
	if err != nil {
		t.Fatalf("ReadProject() error = %v", err)
	}
	if gotProj.Revision != rev || markdown.ComputeRevision(rawProj) != rev {
		t.Fatalf("project revision mismatch: got %q, want %q", gotProj.Revision, rev)
	}

	ticketID, err := repo.NextTicketID("scrolls", "SCROLLS")
	if err != nil {
		t.Fatalf("NextTicketID() error = %v", err)
	}
	ticket := &domain.Ticket{
		ID:        ticketID,
		Project:   "scrolls",
		Title:     "Implement FS repo",
		Status:    domain.TicketStatusReady,
		Priority:  domain.TicketPriorityCritical,
		Body:      "## Description\n\nDetails.",
		CreatedAt: now,
		UpdatedAt: now,
	}
	tRev, tRel, err := repo.WriteTicket(ticket)
	if err != nil {
		t.Fatalf("WriteTicket() error = %v", err)
	}
	if tRel != "projects/scrolls/tickets/SCROLLS-001.md" {
		t.Fatalf("ticket rel = %q", tRel)
	}
	gotTicket, _, err := repo.ReadTicket("scrolls", ticketID)
	if err != nil {
		t.Fatalf("ReadTicket() error = %v", err)
	}
	if gotTicket.Revision != tRev || gotTicket.Title != ticket.Title {
		t.Fatalf("ticket roundtrip mismatch: %+v", gotTicket)
	}

	adrID, err := repo.NextADRID("scrolls")
	if err != nil {
		t.Fatalf("NextADRID() error = %v", err)
	}
	adr := &domain.ADR{
		ID:        adrID,
		Project:   "scrolls",
		Title:     "Atomic FS persistence",
		Status:    domain.ADRStatusAccepted,
		Body:      "## Context\n\nUse temp file + rename.",
		CreatedAt: now,
		UpdatedAt: now,
	}
	aRev, aRel, err := repo.WriteADR(adr)
	if err != nil {
		t.Fatalf("WriteADR() error = %v", err)
	}
	if aRel != "projects/scrolls/adr/ADR-001.md" {
		t.Fatalf("adr rel = %q", aRel)
	}
	gotADR, _, err := repo.ReadADR("scrolls", adrID)
	if err != nil {
		t.Fatalf("ReadADR() error = %v", err)
	}
	if gotADR.Revision != aRev || gotADR.Title != adr.Title {
		t.Fatalf("adr roundtrip mismatch: %+v", gotADR)
	}

	doc := &domain.Doc{
		ID:        "docs/api/contract",
		Project:   "scrolls",
		Title:     "API Contract",
		Status:    domain.DocStatusActive,
		Tags:      []string{"api"},
		Body:      "## Endpoints\n\nGET /api/v1/projects",
		CreatedAt: now,
		UpdatedAt: now,
	}
	dRev, dRel, err := repo.WriteDoc(doc)
	if err != nil {
		t.Fatalf("WriteDoc() error = %v", err)
	}
	if dRel != "projects/scrolls/docs/api/contract.md" {
		t.Fatalf("doc rel = %q", dRel)
	}
	gotDoc, _, err := repo.ReadDoc("scrolls", "docs/api/contract")
	if err != nil {
		t.Fatalf("ReadDoc() error = %v", err)
	}
	if gotDoc.Revision != dRev || gotDoc.Title != doc.Title {
		t.Fatalf("doc roundtrip mismatch: %+v", gotDoc)
	}

	// Missing file should return NOT_FOUND.
	_, _, err = repo.ReadTicket("scrolls", "SCROLLS-999")
	if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeNotFound {
		t.Fatalf("missing ticket error code = %q, want %q", code, domain.ErrCodeNotFound)
	}
}

func TestRepositoryEpicReadWrite(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.ReadEpic("scrolls", "EPIC-007"); err == nil {
		t.Fatal("expected a missing epic")
	} else if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeNotFound {
		t.Fatalf("ReadEpic missing file: %v", err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	epic := &domain.Epic{
		ID: "EPIC-007", Project: "scrolls", Title: "Storage", Status: domain.EpicStatusPlanned,
		Body: "## Goal\n\nStore epics.", CreatedAt: now, UpdatedAt: now,
	}
	rev, rel, err := repo.WriteEpic(epic)
	if err != nil || rel != "projects/scrolls/epics/EPIC-007.md" || epic.Revision != rev {
		t.Fatalf("WriteEpic: %q, %q, %v", rev, rel, err)
	}
	got, raw, err := repo.ReadEpic(epic.Project, epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UID() != epic.UID() || got.Body != epic.Body || got.Revision != rev || markdown.ComputeRevision(raw) != rev {
		t.Fatalf("ReadEpic: %+v, want %+v", got, epic)
	}
	if repo.CurrentEpicSeq("scrolls") != 7 || repo.CurrentTicketSeq("scrolls") != 0 || repo.CurrentADRSeq("scrolls") != 0 {
		t.Fatal("WriteEpic should advance only the epic counter")
	}
	if err := repo.WriteFileAtomic("projects/scrolls/epics/EPIC-006.md", raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.ReadEpic("scrolls", "EPIC-006"); err == nil {
		t.Fatal("ReadEpic accepted an ID that does not match the filename")
	}

	// Fail the final rename for both an edit and a new epic.
	originalRename, originalSleep := renameFunc, sleepFunc
	t.Cleanup(func() { renameFunc, sleepFunc = originalRename, originalSleep })
	locked := errors.New("file locked")
	renameFunc = func(string, string) error { return locked }
	sleepFunc = func(time.Duration) {}
	epic.Body = "New goal"
	if _, _, err := repo.WriteEpic(epic); !errors.Is(err, locked) || epic.Revision != rev {
		t.Fatalf("failed edit changed revision or returned wrong error: %q, %v", epic.Revision, err)
	}
	if _, after, err := repo.ReadEpic(epic.Project, epic.ID); err != nil || !bytes.Equal(raw, after) {
		t.Fatalf("failed edit changed the original file: %s, %v", after, err)
	}
	epic.ID = "EPIC-010"
	if _, _, err := repo.WriteEpic(epic); !errors.Is(err, locked) || repo.CurrentEpicSeq("scrolls") != 7 {
		t.Fatalf("failed creation changed the counter or returned wrong error: %v", err)
	}
	assertNoTempFiles(t, filepath.Join(repo.ProjectsDir(), "scrolls", "epics"))
}

func TestRepositoryAndLockManagerConcurrentTicketCreation(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	repo, err := New(dataDir)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	if err := repo.EnsureProjectDirs("scrolls"); err != nil {
		t.Fatalf("EnsureProjectDirs() error = %v", err)
	}

	lm := lockmgr.New()
	now := time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC)

	const workers = 10
	const perWorker = 5
	const total = workers * perWorker

	var wg sync.WaitGroup
	errCh := make(chan error, total)
	idCh := make(chan string, total)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				unlockProj := lm.LockProject("scrolls")
				id, err := repo.NextTicketID("scrolls", "SCROLLS")
				unlockProj()
				if err != nil {
					errCh <- err
					return
				}

				uid := domain.EntityUID{
					Project: "scrolls",
					Type:    domain.EntityTypeTicket,
					LocalID: id,
				}
				unlockEntity := lm.LockEntity(uid.String())
				ticket := &domain.Ticket{
					ID:        id,
					Project:   "scrolls",
					Title:     "Concurrent ticket " + id,
					Status:    domain.TicketStatusReady,
					Priority:  domain.TicketPriorityMedium,
					Body:      "Body for " + id,
					CreatedAt: now,
					UpdatedAt: now,
				}
				_, _, writeErr := repo.WriteTicket(ticket)
				unlockEntity()
				if writeErr != nil {
					errCh <- writeErr
					return
				}
				idCh <- id
			}
		}()
	}

	wg.Wait()
	close(errCh)
	close(idCh)

	for err := range errCh {
		t.Fatalf("concurrent write error: %v", err)
	}

	seen := make(map[string]bool, total)
	for id := range idCh {
		if seen[id] {
			t.Fatalf("duplicate ticket ID: %s", id)
		}
		seen[id] = true
		got, _, err := repo.ReadTicket("scrolls", id)
		if err != nil {
			t.Fatalf("ReadTicket(%s) error = %v", id, err)
		}
		if got.ID != id {
			t.Fatalf("ReadTicket(%s) returned ID %q", id, got.ID)
		}
	}
	if len(seen) != total {
		t.Fatalf("created %d tickets, want %d", len(seen), total)
	}

	// Re-initialize a fresh Repository on the same dataDir and verify SEQ recovery.
	repo2, err := New(dataDir)
	if err != nil {
		t.Fatalf("New(repo2) error = %v", err)
	}
	if err := repo2.Init(); err != nil {
		t.Fatalf("Init(repo2) error = %v", err)
	}
	if got := repo2.CurrentTicketSeq("scrolls"); got != total {
		t.Fatalf("recovered CurrentTicketSeq = %d, want %d", got, total)
	}
}
