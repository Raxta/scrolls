package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available in PATH")
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\noutput:\n%s", args, err, string(out))
	}
}

func initGitWorkspace(t *testing.T) string {
	t.Helper()
	requireGit(t)

	ws := filepath.Join(t.TempDir(), "workspace")
	// On Windows, `git commit` marks `.git/objects/*` files read-only, which causes
	// t.TempDir()'s os.RemoveAll to fail with "Access is denied" unless we clear read-only bits first.
	t.Cleanup(func() {
		_ = filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(p, 0o755)
			} else {
				_ = os.Chmod(p, 0o644)
			}
			return nil
		})
	})
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	runGit(t, ws, "init")
	runGit(t, ws, "config", "user.email", "test@scrolls.local")
	runGit(t, ws, "config", "user.name", "Scrolls Test")

	return ws
}

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %q: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %q: %v", path, err)
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestVaultGitTrackedFileCannotBeMoved(t *testing.T) {
	ws := initGitWorkspace(t)
	dataDir := filepath.Join(t.TempDir(), "data")

	// Create and commit a tracked source file.
	trackedPath := filepath.Join(ws, "src", "main.go")
	trackedContent := []byte("package main\nfunc main() {}\n")
	mustWriteFile(t, trackedPath, trackedContent)
	runGit(t, ws, "add", "src/main.go")
	runGit(t, ws, "commit", "-m", "initial commit")

	// Also create a staged (uncommitted) file and an untracked file.
	stagedPath := filepath.Join(ws, "staged.txt")
	mustWriteFile(t, stagedPath, []byte("staged content\n"))
	runGit(t, ws, "add", "staged.txt")

	untrackedPath := filepath.Join(ws, "tmp_check.log")
	mustWriteFile(t, untrackedPath, []byte("ok\n"))

	vault, err := NewVault(dataDir, 10*1024*1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	// 1. Committed file in move mode must fail with PRECONDITION_FAILED (tracked_git_file_cannot_be_moved).
	_, err = vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeMove,
		Actor:         "agent-1",
		RunID:         "run-1",
		Items: []CollectItem{
			{Path: "src/main.go", Caption: "Should fail"},
		},
	})
	if err == nil {
		t.Fatal("expected PRECONDITION_FAILED when moving committed git file, got nil")
	}
	de, ok := domain.AsDomainError(err)
	if !ok {
		t.Fatalf("expected *domain.DomainError, got %T: %v", err, err)
	}
	if de.Code != domain.ErrCodePreconditionFailed {
		t.Fatalf("error code = %q, want %q", de.Code, domain.ErrCodePreconditionFailed)
	}
	if reason, _ := de.Details["reason"].(string); reason != "tracked_git_file_cannot_be_moved" {
		t.Fatalf("error reason = %q, want %q", reason, "tracked_git_file_cannot_be_moved")
	}

	// Verify tracked file was not removed and no manifest was created.
	if _, err := os.Stat(trackedPath); err != nil {
		t.Fatalf("tracked file should still exist: %v", err)
	}
	manifest, err := vault.ReadTicketManifest("scrolls", "SCROLLS-005")
	if err != nil {
		t.Fatalf("ReadTicketManifest() error = %v", err)
	}
	if len(manifest) != 0 {
		t.Fatalf("expected empty manifest, got %d entries", len(manifest))
	}

	// 2. Staged file + untracked file in same batch: preflight must reject before touching the untracked file.
	_, err = vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeMove,
		Actor:         "agent-1",
		RunID:         "run-2",
		Items: []CollectItem{
			{Path: "tmp_check.log", Caption: "Untracked log"},
			{Path: "staged.txt", Caption: "Staged file"},
		},
	})
	if err == nil {
		t.Fatal("expected PRECONDITION_FAILED for batch containing staged git file")
	}
	if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodePreconditionFailed {
		t.Fatalf("error code = %q, want %q", code, domain.ErrCodePreconditionFailed)
	}
	if _, err := os.Stat(untrackedPath); err != nil {
		t.Fatalf("untracked file should not be removed when preflight fails: %v", err)
	}
	if _, err := os.Stat(stagedPath); err != nil {
		t.Fatalf("staged file should not be removed: %v", err)
	}
}

func TestVaultMoveUntrackedScreenshotAndScript(t *testing.T) {
	ws := initGitWorkspace(t)
	dataDir := filepath.Join(t.TempDir(), "data")

	// Minimal valid PNG header bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	}
	scriptBytes := []byte("#!/usr/bin/env python3\nprint('verified ok')\n")
	logBytes := []byte("2026-12-25 INFO all tests passed\n")

	shotPath := filepath.Join(ws, "artifacts", "kanban board (v1).png")
	scriptPath := filepath.Join(ws, "verify_ui.py")
	logPath := filepath.Join(ws, "bench.log")

	mustWriteFile(t, shotPath, pngBytes)
	mustWriteFile(t, scriptPath, scriptBytes)
	mustWriteFile(t, logPath, logBytes)

	fixedNow := time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC)
	vault, err := NewVault(dataDir, 5*1024*1024, WithNowFunc(func() time.Time { return fixedNow }))
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	got, err := vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeMove,
		Actor:         "codex-agent",
		RunID:         "run-42",
		Items: []CollectItem{
			{Path: "artifacts/kanban board (v1).png", Caption: "Kanban UI screenshot"},
			{Path: "verify_ui.py", Caption: "Verification script"},
			{Path: "bench.log", Caption: "Benchmark log"},
		},
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3", len(got))
	}

	// Verify screenshot metadata and blob.
	if err := domain.ValidateArtifactID(got[0].ArtifactID); err != nil {
		t.Fatalf("invalid artifact_id %q: %v", got[0].ArtifactID, err)
	}
	if got[0].TicketUID != "scrolls:ticket:SCROLLS-005" {
		t.Errorf("TicketUID = %q, want scrolls:ticket:SCROLLS-005", got[0].TicketUID)
	}
	if got[0].Kind != domain.ArtifactKindScreenshot {
		t.Errorf("shot kind = %q, want %q", got[0].Kind, domain.ArtifactKindScreenshot)
	}
	if got[0].MimeType != "image/png" {
		t.Errorf("shot mime = %q, want image/png", got[0].MimeType)
	}
	if got[0].SHA256 != sha256Hex(pngBytes) {
		t.Errorf("shot sha256 = %q, want %q", got[0].SHA256, sha256Hex(pngBytes))
	}
	if got[0].SizeBytes != int64(len(pngBytes)) {
		t.Errorf("shot size = %d, want %d", got[0].SizeBytes, len(pngBytes))
	}
	if got[0].RelSource != "artifacts/kanban board (v1).png" {
		t.Errorf("shot rel_source = %q", got[0].RelSource)
	}
	if strings.Contains(got[0].BlobPath, " ") || strings.Contains(got[0].BlobPath, "(") {
		t.Errorf("expected sanitized blob_path without spaces/parens, got %q", got[0].BlobPath)
	}

	// Verify script & log kinds.
	if got[1].Kind != domain.ArtifactKindScript {
		t.Errorf("script kind = %q, want %q", got[1].Kind, domain.ArtifactKindScript)
	}
	if got[1].MimeType != "text/plain" {
		t.Errorf("script mime = %q, want text/plain", got[1].MimeType)
	}
	if got[1].SHA256 != sha256Hex(scriptBytes) {
		t.Errorf("script sha256 mismatch")
	}

	if got[2].Kind != domain.ArtifactKindLog {
		t.Errorf("log kind = %q, want %q", got[2].Kind, domain.ArtifactKindLog)
	}
	if got[2].SHA256 != sha256Hex(logBytes) {
		t.Errorf("log sha256 mismatch")
	}

	// Verify all source files were removed from workspace_root.
	for _, p := range []string{shotPath, scriptPath, logPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("source %q should have been removed after move (stat err=%v)", p, err)
		}
	}

	// Verify blobs exist and match original content.
	expectedContents := [][]byte{pngBytes, scriptBytes, logBytes}
	for i, meta := range got {
		absBlob, err := vault.ResolveBlobPath(meta.BlobPath)
		if err != nil {
			t.Fatalf("ResolveBlobPath(%q) error = %v", meta.BlobPath, err)
		}
		blobData, err := os.ReadFile(absBlob)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", absBlob, err)
		}
		if !bytes.Equal(blobData, expectedContents[i]) {
			t.Errorf("blob %d content mismatch", i)
		}
	}

	// Verify manifest.jsonl persisted all 3 entries accurately.
	manifestItems, err := vault.ReadTicketManifest("scrolls", "SCROLLS-005")
	if err != nil {
		t.Fatalf("ReadTicketManifest() error = %v", err)
	}
	if len(manifestItems) != 3 {
		t.Fatalf("manifest count = %d, want 3", len(manifestItems))
	}
	for i := range got {
		if manifestItems[i].ArtifactID != got[i].ArtifactID || manifestItems[i].SHA256 != got[i].SHA256 {
			t.Errorf("manifest item %d mismatch: got %+v, want %+v", i, manifestItems[i], got[i])
		}
	}
}

func TestVaultCopyModeKeepsTrackedAndUntrackedFiles(t *testing.T) {
	ws := initGitWorkspace(t)
	dataDir := filepath.Join(t.TempDir(), "data")

	trackedPath := filepath.Join(ws, "README.md")
	trackedContent := []byte("# Scrolls\n")
	mustWriteFile(t, trackedPath, trackedContent)
	runGit(t, ws, "add", "README.md")
	runGit(t, ws, "commit", "-m", "add readme")

	untrackedPath := filepath.Join(ws, "report.json")
	untrackedContent := []byte(`{"passed":true}`)
	mustWriteFile(t, untrackedPath, untrackedContent)

	vault, err := NewVault(dataDir, 1024*1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	items, err := vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeCopy,
		Actor:         "agent-1",
		RunID:         "run-copy",
		Items: []CollectItem{
			{Path: "README.md", Caption: "Tracked readme snapshot"},
			{Path: "report.json", Caption: "Test report"},
		},
	})
	if err != nil {
		t.Fatalf("Collect(copy) error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Kind != domain.ArtifactKindReport || items[1].Kind != domain.ArtifactKindReport {
		t.Errorf("expected report kinds, got %q and %q", items[0].Kind, items[1].Kind)
	}

	// Both source files must remain untouched.
	if gotBytes, err := os.ReadFile(trackedPath); err != nil || !bytes.Equal(gotBytes, trackedContent) {
		t.Fatalf("tracked file modified or missing: err=%v", err)
	}
	if gotBytes, err := os.ReadFile(untrackedPath); err != nil || !bytes.Equal(gotBytes, untrackedContent) {
		t.Fatalf("untracked file modified or missing: err=%v", err)
	}
}

func TestVaultPreflightRejectsSecurityViolations(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	dataDirInsideWS := filepath.Join(ws, "scrolls-data")

	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.MkdirAll(dataDirInsideWS, 0o755); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	// Initialize git in workspace so .git/HEAD exists.
	requireGit(t)
	runGit(t, ws, "init")

	outsideFile := filepath.Join(outside, "secret.txt")
	mustWriteFile(t, outsideFile, []byte("top secret"))

	dataFile := filepath.Join(dataDirInsideWS, "projects", "scrolls", "project.md")
	mustWriteFile(t, dataFile, []byte("# project"))

	subDir := filepath.Join(ws, "subdir")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	largeFile := filepath.Join(ws, "large.bin")
	mustWriteFile(t, largeFile, bytes.Repeat([]byte("A"), 2048))

	// Configure Vault with small max size (1024 bytes) and dataDir inside workspace.
	vault, err := NewVault(dataDirInsideWS, 1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	tests := []struct {
		name       string
		path       string
		wantCode   domain.ErrorCode
		wantReason string
	}{
		{
			name:       "relative traversal outside workspace",
			path:       "../outside/secret.txt",
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "outside_workspace",
		},
		{
			name:       "absolute path outside workspace",
			path:       outsideFile,
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "outside_workspace",
		},
		{
			name:       "file inside .git directory",
			path:       ".git/HEAD",
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "git_dir_forbidden",
		},
		{
			name:       "file inside data-dir",
			path:       "scrolls-data/projects/scrolls/project.md",
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "data_dir_forbidden",
		},
		{
			name:       "directory rejected",
			path:       "subdir",
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "is_directory",
		},
		{
			name:       "file exceeding MaxArtifactBytes",
			path:       "large.bin",
			wantCode:   domain.ErrCodeValidationError,
			wantReason: "file_too_large",
		},
		{
			name:     "non-existent file",
			path:     "does-not-exist.log",
			wantCode: domain.ErrCodeNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := vault.Collect(context.Background(), CollectRequest{
				ProjectID:     "scrolls",
				TicketID:      "SCROLLS-005",
				WorkspaceRoot: ws,
				Mode:          ModeMove,
				Items:         []CollectItem{{Path: tc.path}},
			})
			if err == nil {
				t.Fatalf("expected error %q, got nil", tc.wantCode)
			}
			de, ok := domain.AsDomainError(err)
			if !ok {
				t.Fatalf("expected *domain.DomainError, got %T: %v", err, err)
			}
			if de.Code != tc.wantCode {
				t.Errorf("error code = %q, want %q (err=%v)", de.Code, tc.wantCode, err)
			}
			if tc.wantReason != "" {
				if gotReason, _ := de.Details["reason"].(string); gotReason != tc.wantReason {
					t.Errorf("error reason = %q, want %q", gotReason, tc.wantReason)
				}
			}
		})
	}

	// Ensure outside file was never modified or removed.
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside file should remain intact: %v", err)
	}
}

func TestVaultSymlinkEscapeBlocked(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	dataDir := filepath.Join(base, "data")

	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	outsideFile := filepath.Join(outside, "credentials.env")
	mustWriteFile(t, outsideFile, []byte("SECRET=123\n"))

	linkPath := filepath.Join(ws, "escape.env")
	if err := os.Symlink(outsideFile, linkPath); err != nil {
		t.Skipf("os.Symlink not permitted in this environment: %v", err)
	}

	vault, err := NewVault(dataDir, 1024*1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	_, err = vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeMove,
		Items:         []CollectItem{{Path: "escape.env"}},
	})
	if err == nil {
		t.Fatal("expected VALIDATION_ERROR for symlink pointing outside workspace_root")
	}
	de, ok := domain.AsDomainError(err)
	if !ok || de.Code != domain.ErrCodeValidationError {
		t.Fatalf("expected VALIDATION_ERROR, got %v", err)
	}
	if reason, _ := de.Details["reason"].(string); reason != "outside_workspace" {
		t.Fatalf("reason = %q, want outside_workspace", reason)
	}

	// Ensure outside file is completely untouched.
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("outside target should remain untouched: %v", err)
	}

	// Also test dangling symlink.
	danglingLink := filepath.Join(ws, "dangling.log")
	if err := os.Symlink(filepath.Join(outside, "missing.log"), danglingLink); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}
	_, err = vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		Mode:          ModeCopy,
		Items:         []CollectItem{{Path: "dangling.log"}},
	})
	if err == nil {
		t.Fatal("expected VALIDATION_ERROR for dangling symlink")
	}
	if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeValidationError {
		t.Fatalf("dangling symlink code = %q, want %q", code, domain.ErrCodeValidationError)
	}
}

func TestVaultNonGitWorkspaceAllowsMove(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "plain-workspace")
	dataDir := filepath.Join(t.TempDir(), "data")

	filePath := filepath.Join(ws, "archive.zip")
	mustWriteFile(t, filePath, []byte("PK\x03\x04dummy-zip"))

	vault, err := NewVault(dataDir, 1024*1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	items, err := vault.Collect(context.Background(), CollectRequest{
		ProjectID:     "scrolls",
		TicketID:      "SCROLLS-005",
		WorkspaceRoot: ws,
		// Empty Mode should default to ModeMove.
		Items: []CollectItem{{Path: "archive.zip"}},
	})
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(items))
	}
	if items[0].Kind != domain.ArtifactKindArchive {
		t.Errorf("kind = %q, want %q", items[0].Kind, domain.ArtifactKindArchive)
	}
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Errorf("expected source file to be removed in default move mode")
	}
}

func TestVaultResolveBlobPathRejectsTraversal(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	vault, err := NewVault(dataDir, 1024*1024)
	if err != nil {
		t.Fatalf("NewVault() error = %v", err)
	}

	badPaths := []string{
		"",
		"../secret.txt",
		"_artifacts/../../secret.txt",
		"projects/scrolls/project.md",
		`_artifacts\scrolls\SCROLLS-005\blobs\file.png`,
	}
	for _, p := range badPaths {
		if _, err := vault.ResolveBlobPath(p); err == nil {
			t.Errorf("ResolveBlobPath(%q) expected error, got nil", p)
		} else if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeValidationError {
			t.Errorf("ResolveBlobPath(%q) code = %q, want %q", p, code, domain.ErrCodeValidationError)
		}
	}
}

func TestBatchMoveAndResume(t *testing.T) {
	ws := initGitWorkspace(t)
	nested := filepath.Join(ws, "module")
	mustWriteFile(t, filepath.Join(nested, "nested.txt"), []byte("nested"))
	runGit(t, nested, "init")
	runGit(t, nested, "add", "nested.txt")
	src := filepath.Join(ws, "logs", "new.log")
	mustWriteFile(t, src, []byte("first"))
	mustWriteFile(t, filepath.Join(ws, "tracked.txt"), []byte("tracked"))
	runGit(t, ws, "add", "tracked.txt")
	v, err := NewVault(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	owner := domain.EntityUID{Project: "demo", Type: domain.EntityTypeProject, LocalID: "demo"}
	req := BatchRequest{EntityUID: owner, WorkspaceRoot: ws, Actor: "harness", RunID: "migration", Mode: ModeMove,
		Items: []BatchItem{
			{Path: "tracked.txt"}, {Path: "logs/new.log"}, {Path: "../outside"},
			{Path: ".git/HEAD"}, {Path: "missing"}, {Path: "module/nested.txt"},
		},
	}
	collect := func() []BatchOutcome {
		t.Helper()
		out, err := v.CollectBatch(t.Context(), req)
		if err != nil || len(out) != len(req.Items) {
			t.Fatalf("results = %+v, error = %v", out, err)
		}
		return out
	}
	for _, dry := range []bool{true, false} {
		req.DryRun = dry
		out := collect()
		for i, want := range map[int]string{
			0: "tracked_git_file_cannot_be_moved", 2: "outside_workspace", 3: "git_dir_forbidden",
			5: "tracked_git_file_cannot_be_moved",
		} {
			if de, ok := domain.AsDomainError(out[i].Err); !ok || de.Details["reason"] != want {
				t.Fatalf("item %d, want %s, got %+v", i, want, out[i])
			}
		}
		if code, _ := domain.ErrorCodeOf(out[4].Err); code != domain.ErrCodeNotFound {
			t.Fatalf("missing source = %+v", out[4])
		}
		if _, err := os.Stat(filepath.Join(ws, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if dry {
			if _, err := os.Stat(src); err != nil || out[1].Result != "planned" {
				t.Fatalf("dry run: %v, %+v", err, out[1])
			}
			if _, err := os.Stat(v.ArtifactsDir()); !os.IsNotExist(err) {
				t.Fatalf("preview created artifacts directory: %v", err)
			}
			continue
		}
		if _, err := os.Stat(src); !os.IsNotExist(err) || out[1].Result != "moved" {
			t.Fatalf("move: %v, %+v", err, out[1])
		}
		retry := collect()[1]
		if retry.Err != nil || retry.Result != "deduplicated" || retry.Meta.ArtifactID != out[1].Meta.ArtifactID {
			t.Fatalf("resume: %+v", retry)
		}
	}
	req.Items = []BatchItem{{Path: "logs/new.log"}}
	req.RunID = "other"
	if code, _ := domain.ErrorCodeOf(collect()[0].Err); code != domain.ErrCodeNotFound {
		t.Fatal("an unrelated run claimed a missing file")
	}
	req.RunID = "migration"
	req.VersionPolicy = KeepBoth
	mustWriteFile(t, src, []byte("second"))
	if f := collect()[0]; f.Result != "moved" {
		t.Fatalf("second move: %+v", f)
	}
	if de, ok := domain.AsDomainError(collect()[0].Err); !ok || de.Details["reason"] != "ambiguous_target" {
		t.Fatalf("expected ambiguity, got %v", de)
	}
	req.Items[0].SHA256 = sha256Hex([]byte("first"))
	if f := collect()[0]; f.Err != nil || f.Meta.SHA256 != req.Items[0].SHA256 {
		t.Fatalf("resume by hash: %+v", f)
	}
	entries, err := ReadManifestFile(filepath.Join(v.ArtifactsDir(), "demo", "_project", FileManifest))
	if err != nil || len(entries) != 2 {
		t.Fatalf("project manifest: %+v, %v", entries, err)
	}
}

func TestBatchVerifiesSourceAndStoredContent(t *testing.T) {
	ws := t.TempDir()
	src := filepath.Join(ws, "result.txt")
	mustWriteFile(t, src, []byte("abc"))
	v, err := NewVault(t.TempDir(), 3)
	if err != nil {
		t.Fatal(err)
	}
	uid := domain.EntityUID{Project: "demo", Type: domain.EntityTypeTicket, LocalID: "D-001"}
	req := BatchRequest{EntityUID: uid, WorkspaceRoot: ws, Actor: "harness", RunID: "batch",
		Items: []BatchItem{{Path: "result.txt", SHA256: sha256Hex([]byte("bad"))}, {Path: "result.txt"}, {Path: "./result.txt"}}}
	out, err := v.CollectBatch(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if de, ok := domain.AsDomainError(out[0].Err); !ok || de.Details["reason"] != "hash_mismatch" {
		t.Fatalf("hash mismatch: %+v", out[0])
	}
	if out[1].Result != "copied" || out[2].Result != "deduplicated" || out[1].Meta.ArtifactID != out[2].Meta.ArtifactID {
		t.Fatalf("unexpected results: %+v", out)
	}
	blob, err := v.ResolveBlobPath(out[1].Meta.BlobPath)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, blob, []byte("bad"))
	req.Items = req.Items[1:2]
	out, err = v.CollectBatch(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if de, ok := domain.AsDomainError(out[0].Err); !ok || de.Details["reason"] != "hash_mismatch" {
		t.Fatalf("corrupt blob was reused: %+v", out[0])
	}
	if files, err := os.ReadDir(filepath.Dir(blob)); err != nil || len(files) != 1 {
		t.Fatalf("unexpected blobs: %v, %v", files, err)
	}
}
