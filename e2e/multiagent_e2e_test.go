package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/transport/mcp"
)

const (
	e2eHarnessToken = "e2e-harness-token-9f4e2a"
	e2eAgentToken   = "e2e-agent-token-3c7b1d"
)

// minimalValidPNG is a valid 1x1 transparent PNG image for artifact testing.
var minimalValidPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

func TestMultiAgentE2EAndIndexRebuild(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git binary is required for E2E test: %v", err)
	}

	repoRoot := findRepoRoot(t)
	binPath := buildScrollsBinary(t, repoRoot)

	dataDir := filepath.Join(t.TempDir(), "scrolls-data")
	workspaceDir := initTempGitWorkspace(t)

	// 1. Start real `scrolls serve` HTTP/MCP server.
	srv1 := startScrollsServer(t, binPath, dataDir)
	defer srv1.Stop()

	// Verify embedded SPA and health endpoint are up.
	verifyHealthOK(t, srv1.BaseURL)
	verifyRootSPA(t, srv1.BaseURL)

	// 2. Connect SSE subscriber before mutations to verify real-time event delivery.
	sseSub := startSSESubscriber(t, srv1.BaseURL+"/api/v1/events")
	defer sseSub.Close()

	// 3. Connect Harness + two parallel Agent MCP clients over Streamable HTTP.
	harness := connectMCPClient(t, srv1.BaseURL+mcp.PathHarness, e2eHarnessToken)
	agent1 := connectMCPClient(t, srv1.BaseURL+mcp.PathAgent, e2eAgentToken)
	agent2 := connectMCPClient(t, srv1.BaseURL+mcp.PathAgent, e2eAgentToken)

	// 4. Harness creates project, ADR-001 (accepted), and a documentation page.
	proj := callToolJSON[domain.Project](t, harness, "create_project", map[string]any{
		"actor":          "harness-orchestrator",
		"run_id":         "run-e2e-h1",
		"id":             "alpha",
		"prefix":         "ALPHA",
		"title":          "Alpha Multi-Agent Project",
		"workspace_root": workspaceDir,
		"body":           "End-to-end verification project.",
	})
	if proj.ID != "alpha" || proj.Prefix != "ALPHA" {
		t.Fatalf("unexpected project: %+v", proj)
	}

	adr1 := callToolJSON[domain.ADR](t, harness, "create_adr", map[string]any{
		"actor":   "harness-orchestrator",
		"run_id":  "run-e2e-h1",
		"project": "alpha",
		"title":   "Storage Architecture v1",
		"body":    "## Context\nInitial Markdown + SQLite index design.",
	})
	adr1 = callToolJSON[domain.ADR](t, harness, "accept_adr", map[string]any{
		"actor":             "harness-orchestrator",
		"run_id":            "run-e2e-h1",
		"project":           "alpha",
		"adr_id":            adr1.ID,
		"expected_revision": adr1.Revision,
	})
	if adr1.ID != "ADR-001" || adr1.Status != domain.ADRStatusAccepted {
		t.Fatalf("unexpected accepted ADR-001: %+v", adr1)
	}

	_ = callToolJSON[domain.Doc](t, harness, "create_doc", map[string]any{
		"actor":        "harness-orchestrator",
		"run_id":       "run-e2e-h1",
		"project":      "alpha",
		"doc_id":       "docs/e2e/runbook",
		"title":        "E2E Runbook",
		"status":       "active",
		"tags":         []string{"e2e", "testing"},
		"related_adrs": []string{adr1.ID},
		"body":         "## Overview\nMulti-agent workflow verification guide.",
	})

	// 5. Harness creates base ticket T1 and dependent ticket T2 (depends_on: [T1], requires_evidence: true).
	t1 := callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
		"actor":        "harness-orchestrator",
		"run_id":       "run-e2e-h1",
		"project":      "alpha",
		"title":        "Implement core foundation",
		"status":       "ready",
		"priority":     "high",
		"labels":       []string{"backend", "core"},
		"related_adrs": []string{adr1.ID},
		"body":         "## Description\nBuild foundational layer before dependent tasks.",
	})
	t2 := callToolJSON[domain.Ticket](t, harness, "create_ticket", map[string]any{
		"actor":             "harness-orchestrator",
		"run_id":            "run-e2e-h1",
		"project":           "alpha",
		"title":             "Verify UI and collect artifacts",
		"status":            "ready",
		"priority":          "critical",
		"requires_evidence": true,
		"labels":            []string{"qa", "evidence"},
		"depends_on":        []string{t1.ID},
		"related_adrs":      []string{adr1.ID},
		"body":              "## Description\nMust wait for ALPHA-001 and attach verification evidence.",
	})

	// 6. Verify depends_on blocks agent from starting T2 while T1 is not done.
	depErr := callToolExpectDomainError(t, agent1, "update_ticket_status", map[string]any{
		"actor":             "agent-1",
		"run_id":            "run-e2e-a1",
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"status":            "in_progress",
		"expected_revision": t2.Revision,
	}, domain.ErrCodePreconditionFailed)
	if depErr.Code != domain.ErrCodePreconditionFailed {
		t.Fatalf("expected PRECONDITION_FAILED for blocked dependency, got %+v", depErr)
	}

	// 7. Race two parallel agents trying to claim T1 with the exact same expected_revision.
	type raceResult struct {
		actor   string
		runID   string
		session *sdkmcp.ClientSession
		ticket  domain.Ticket
		errCode domain.ErrorCode
		domErr  domain.DomainError
		ok      bool
	}

	startBarrier := make(chan struct{})
	resultsCh := make(chan raceResult, 2)

	raceAgent := func(actor, runID string, session *sdkmcp.ClientSession) {
		<-startBarrier
		res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{
			Name: "update_ticket_status",
			Arguments: map[string]any{
				"actor":             actor,
				"run_id":            runID,
				"project":           "alpha",
				"ticket_id":         t1.ID,
				"status":            "in_progress",
				"expected_revision": t1.Revision,
			},
		})
		if err != nil {
			t.Errorf("%s protocol error during race: %v", actor, err)
			resultsCh <- raceResult{actor: actor}
			return
		}
		raw := extractTextContent(t, res)
		if !res.IsError {
			var updated domain.Ticket
			if err := json.Unmarshal([]byte(raw), &updated); err != nil {
				t.Errorf("%s unmarshal winner ticket: %v", actor, err)
				resultsCh <- raceResult{actor: actor}
				return
			}
			resultsCh <- raceResult{
				actor:   actor,
				runID:   runID,
				session: session,
				ticket:  updated,
				ok:      true,
			}
			return
		}
		var de domain.DomainError
		if err := json.Unmarshal([]byte(raw), &de); err != nil {
			t.Errorf("%s unmarshal loser DomainError %q: %v", actor, raw, err)
			resultsCh <- raceResult{actor: actor}
			return
		}
		resultsCh <- raceResult{
			actor:   actor,
			runID:   runID,
			session: session,
			errCode: de.Code,
			domErr:  de,
			ok:      false,
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		raceAgent("agent-1", "run-e2e-a1", agent1)
	}()
	go func() {
		defer wg.Done()
		raceAgent("agent-2", "run-e2e-a2", agent2)
	}()
	close(startBarrier)
	wg.Wait()
	close(resultsCh)

	var winners, losers []raceResult
	for r := range resultsCh {
		if r.ok {
			winners = append(winners, r)
		} else {
			losers = append(losers, r)
		}
	}
	if len(winners) != 1 || len(losers) != 1 {
		t.Fatalf("expected exactly 1 winner and 1 CONFLICT loser in parallel race; got winners=%d losers=%d", len(winners), len(losers))
	}
	winner := winners[0]
	loser := losers[0]
	if loser.errCode != domain.ErrCodeConflict {
		t.Fatalf("expected loser to receive CONFLICT, got %q (%+v)", loser.errCode, loser.domErr)
	}
	if gotRev := loser.domErr.Details["current_revision"]; gotRev != winner.ticket.Revision {
		t.Fatalf("CONFLICT current_revision = %v, want winner revision %q", gotRev, winner.ticket.Revision)
	}

	// Winner completes T1 (worklog -> review), harness marks T1 done.
	t1 = callToolJSON[domain.Ticket](t, winner.session, "append_ticket_worklog", map[string]any{
		"actor":             winner.actor,
		"run_id":            winner.runID,
		"project":           "alpha",
		"ticket_id":         t1.ID,
		"body":              "Implemented core foundation and passed unit checks.",
		"expected_revision": winner.ticket.Revision,
	})
	t1 = callToolJSON[domain.Ticket](t, winner.session, "update_ticket_status", map[string]any{
		"actor":             winner.actor,
		"run_id":            winner.runID,
		"project":           "alpha",
		"ticket_id":         t1.ID,
		"status":            "review",
		"expected_revision": t1.Revision,
	})
	t1 = callToolJSON[domain.Ticket](t, harness, "update_ticket_status", map[string]any{
		"actor":             "harness-orchestrator",
		"run_id":            "run-e2e-h2",
		"project":           "alpha",
		"ticket_id":         t1.ID,
		"status":            "done",
		"expected_revision": t1.Revision,
	})
	if t1.Status != domain.TicketStatusDone {
		t.Fatalf("expected T1 done, got %s", t1.Status)
	}

	// 8. Now T2 is unblocked: loser agent picks up T2 and writes worklog.
	t2 = callToolJSON[domain.Ticket](t, loser.session, "update_ticket_status", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"status":            "in_progress",
		"expected_revision": t2.Revision,
	})
	t2 = callToolJSON[domain.Ticket](t, loser.session, "append_ticket_worklog", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"body":              "Prepared verification script and UI screenshot.",
		"expected_revision": t2.Revision,
	})

	// 9. Verify requires_evidence blocks moving T2 to review without artifacts.
	callToolExpectDomainError(t, loser.session, "update_ticket_status", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"status":            "review",
		"expected_revision": t2.Revision,
	}, domain.ErrCodePreconditionFailed)

	// 10. Verify mode="move" is rejected for a Git-tracked file, and the file remains intact.
	trackedPath := filepath.Join(workspaceDir, "tracked.go")
	trackedBefore, err := os.ReadFile(trackedPath)
	if err != nil {
		t.Fatalf("read tracked.go before move attempt: %v", err)
	}
	trackedErr := callToolExpectDomainError(t, loser.session, "collect_ticket_artifacts", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"expected_revision": t2.Revision,
		"mode":              "move",
		"items": []map[string]any{
			{
				"path":    "tracked.go",
				"caption": "Must not move tracked source file",
			},
		},
	}, domain.ErrCodePreconditionFailed)
	if trackedErr.Details["reason"] != "tracked_git_file_cannot_be_moved" {
		t.Fatalf("unexpected tracked move error details: %+v", trackedErr.Details)
	}
	trackedAfter, err := os.ReadFile(trackedPath)
	if err != nil {
		t.Fatalf("tracked.go disappeared after rejected move: %v", err)
	}
	if !bytes.Equal(trackedBefore, trackedAfter) {
		t.Fatalf("tracked.go content changed after rejected move")
	}

	// 11. Create untracked verification script and PNG screenshot in workspace_root,
	// collect them with mode="move", and verify cleanup from workspace_root.
	scriptBytes := []byte("#!/usr/bin/env python3\nprint('e2e verification passed')\n")
	scriptWorkspacePath := filepath.Join(workspaceDir, "verify_e2e.py")
	pngWorkspacePath := filepath.Join(workspaceDir, "evidence_shot.png")
	if err := os.WriteFile(scriptWorkspacePath, scriptBytes, 0o644); err != nil {
		t.Fatalf("write verify_e2e.py: %v", err)
	}
	if err := os.WriteFile(pngWorkspacePath, minimalValidPNG, 0o644); err != nil {
		t.Fatalf("write evidence_shot.png: %v", err)
	}

	collectRes := callToolJSON[app.CollectTicketArtifactsResult](t, loser.session, "collect_ticket_artifacts", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"expected_revision": t2.Revision,
		"mode":              "move",
		"items": []map[string]any{
			{
				"path":    "verify_e2e.py",
				"caption": "Automated E2E verification script",
			},
			{
				"path":    "evidence_shot.png",
				"caption": "Dashboard verification screenshot",
			},
		},
	})
	if len(collectRes.Artifacts) != 2 {
		t.Fatalf("expected 2 collected artifacts, got %d", len(collectRes.Artifacts))
	}
	if collectRes.Ticket == nil {
		t.Fatalf("collect_ticket_artifacts returned nil ticket")
	}
	t2 = *collectRes.Ticket

	// Verify both untracked files were removed from workspace_root.
	if _, err := os.Stat(scriptWorkspacePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected verify_e2e.py to be removed from workspace_root after move, stat err=%v", err)
	}
	if _, err := os.Stat(pngWorkspacePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected evidence_shot.png to be removed from workspace_root after move, stat err=%v", err)
	}

	// Verify list_ticket_artifacts returns both collected artifacts.
	listArtRes := callToolJSON[struct {
		Artifacts []domain.ArtifactMeta `json:"artifacts"`
	}](t, loser.session, "list_ticket_artifacts", map[string]any{
		"project":   "alpha",
		"ticket_id": t2.ID,
	})
	if len(listArtRes.Artifacts) != 2 {
		t.Fatalf("list_ticket_artifacts returned %d items, want 2", len(listArtRes.Artifacts))
	}

	// Verify artifact content via REST API matches exact bytes and carries CSP/nosniff headers.
	artifactIDs := make([]string, 0, len(collectRes.Artifacts))
	for _, art := range collectRes.Artifacts {
		artifactIDs = append(artifactIDs, art.ArtifactID)
		content, headers := fetchArtifactContent(t, srv1.BaseURL, art.ArtifactID)
		if headers.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("artifact %s missing X-Content-Type-Options: nosniff", art.ArtifactID)
		}
		if headers.Get("Content-Security-Policy") == "" {
			t.Fatalf("artifact %s missing Content-Security-Policy header", art.ArtifactID)
		}
		switch art.Filename {
		case "verify_e2e.py":
			if !bytes.Equal(content, scriptBytes) {
				t.Fatalf("verify_e2e.py content mismatch")
			}
		case "evidence_shot.png":
			if !bytes.Equal(content, minimalValidPNG) {
				t.Fatalf("evidence_shot.png content mismatch")
			}
		default:
			t.Fatalf("unexpected artifact filename: %q", art.Filename)
		}
	}

	// Now T2 has evidence: agent moves T2 to review, harness approves to done.
	t2 = callToolJSON[domain.Ticket](t, loser.session, "update_ticket_status", map[string]any{
		"actor":             loser.actor,
		"run_id":            loser.runID,
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"status":            "review",
		"expected_revision": t2.Revision,
	})
	t2 = callToolJSON[domain.Ticket](t, harness, "update_ticket_status", map[string]any{
		"actor":             "harness-orchestrator",
		"run_id":            "run-e2e-h3",
		"project":           "alpha",
		"ticket_id":         t2.ID,
		"status":            "done",
		"expected_revision": t2.Revision,
	})
	if t2.Status != domain.TicketStatusDone {
		t.Fatalf("expected T2 done, got %s", t2.Status)
	}

	// 12. Harness supersedes ADR-001 with ADR-002 via supersede_adr.
	supRes := callToolJSON[app.SupersedeADRResult](t, harness, "supersede_adr", map[string]any{
		"actor":             "harness-orchestrator",
		"run_id":            "run-e2e-h3",
		"project":           "alpha",
		"old_adr_id":        adr1.ID,
		"expected_revision": adr1.Revision,
		"title":             "Storage Architecture v2 (WAL + FTS5)",
		"body":              "## Decision\nUse pure-Go SQLite WAL + FTS5 with full Markdown rebuild.",
	})
	if supRes.NewADR.ID != "ADR-002" || supRes.NewADR.Status != domain.ADRStatusAccepted || supRes.NewADR.Supersedes == nil || *supRes.NewADR.Supersedes != "ADR-001" {
		t.Fatalf("unexpected new ADR after supersede: %+v", supRes.NewADR)
	}
	if supRes.OldADR.ID != "ADR-001" || supRes.OldADR.Status != domain.ADRStatusSuperseded || supRes.OldADR.SupersededBy == nil || *supRes.OldADR.SupersededBy != "ADR-002" {
		t.Fatalf("unexpected old ADR after supersede: %+v", supRes.OldADR)
	}

	// 13. Verify real-time SSE event delivery for created, updated, and artifact.added events.
	sseSub.WaitFor(t, 5*time.Second, func(ev audit.Event) bool {
		return ev.Type == audit.EventEntityCreated && ev.EntityUID == "alpha:project:alpha"
	}, "entity.created for project alpha")
	sseSub.WaitFor(t, 5*time.Second, func(ev audit.Event) bool {
		return ev.Type == audit.EventArtifactAdded && ev.EntityUID == "alpha:ticket:ALPHA-002"
	}, "artifact.added for ALPHA-002")
	sseSub.WaitFor(t, 5*time.Second, func(ev audit.Event) bool {
		return ev.Type == audit.EventEntityCreated && ev.EntityUID == "alpha:adr:ADR-002"
	}, "entity.created for ADR-002")
	sseSub.WaitFor(t, 5*time.Second, func(ev audit.Event) bool {
		return ev.Type == audit.EventEntityUpdated && ev.EntityUID == "alpha:adr:ADR-001"
	}, "entity.updated for superseded ADR-001")

	// 14. Snapshot all REST API responses from Server #1 before stopping it.
	snap1 := captureRESTSnapshot(t, srv1.BaseURL, artifactIDs)
	if snap1.HealthStatus != "ok" {
		t.Fatalf("expected clean health before rebuild, got %q", snap1.HealthStatus)
	}
	if snap1.AuditCount == 0 {
		t.Fatalf("expected non-empty /api/v1/audit before rebuild")
	}

	// Close SSE & MCP clients cleanly before stopping Server #1.
	sseSub.Close()
	_ = harness.Close()
	_ = agent1.Close()
	_ = agent2.Close()

	// 15. Stop Server #1, delete _index/index.db (+ WAL/SHM), and restart `scrolls serve`.
	srv1.Stop()

	indexDir := filepath.Join(dataDir, fsrepo.DirIndex)
	indexDBPath := filepath.Join(indexDir, "index.db")
	if err := os.Remove(indexDBPath); err != nil {
		t.Fatalf("remove index.db: %v", err)
	}
	for _, sidecar := range []string{indexDBPath + "-wal", indexDBPath + "-shm"} {
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("remove %s: %v", sidecar, err)
		}
	}
	if _, err := os.Stat(indexDBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index.db still exists after deletion: err=%v", err)
	}

	srv2 := startScrollsServer(t, binPath, dataDir)
	defer srv2.Stop()
	verifyHealthOK(t, srv2.BaseURL)

	// 16. Capture REST API snapshot from Server #2 and assert 100% match.
	snap2 := captureRESTSnapshot(t, srv2.BaseURL, artifactIDs)

	for endpoint, beforeJSON := range snap1.Endpoints {
		afterJSON, ok := snap2.Endpoints[endpoint]
		if !ok {
			t.Fatalf("missing endpoint %s in post-rebuild snapshot", endpoint)
		}
		if !reflect.DeepEqual(beforeJSON, afterJSON) {
			beforeRaw, _ := json.MarshalIndent(beforeJSON, "", "  ")
			afterRaw, _ := json.MarshalIndent(afterJSON, "", "  ")
			t.Fatalf("REST API mismatch after index.db rebuild for %s:\n--- BEFORE ---\n%s\n--- AFTER ---\n%s",
				endpoint, string(beforeRaw), string(afterRaw))
		}
	}
	for id, beforeBytes := range snap1.ArtifactBlobs {
		afterBytes, ok := snap2.ArtifactBlobs[id]
		if !ok {
			t.Fatalf("missing artifact blob %s in post-rebuild snapshot", id)
		}
		if !bytes.Equal(beforeBytes, afterBytes) {
			t.Fatalf("artifact %s binary content mismatch after index.db rebuild", id)
		}
	}
}

// --- Process & Workspace Helpers ---

func findRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	cur := wd
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			t.Fatalf("could not locate go.mod above %s", wd)
		}
		cur = parent
	}
}

func buildScrollsBinary(t *testing.T, repoRoot string) string {
	t.Helper()
	binName := "scrolls"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/scrolls")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build ./cmd/scrolls failed: %v\n%s", err, string(out))
	}
	return binPath
}

func initTempGitWorkspace(t *testing.T) string {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	// Git marks object files under .git/objects as read-only, which causes
	// t.TempDir()'s os.RemoveAll cleanup to fail with Access Denied on Windows.
	t.Cleanup(func() {
		gitDir := filepath.Join(ws, ".git")
		_ = filepath.WalkDir(gitDir, func(p string, d os.DirEntry, err error) error {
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

	runGit(t, ws, "init")
	runGit(t, ws, "config", "user.email", "e2e@scrolls.local")
	runGit(t, ws, "config", "user.name", "Scrolls E2E")

	trackedFile := filepath.Join(ws, "tracked.go")
	if err := os.WriteFile(trackedFile, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write tracked.go: %v", err)
	}
	runGit(t, ws, "add", "tracked.go")
	runGit(t, ws, "commit", "-m", "initial tracked file")
	return ws
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

type runningServer struct {
	t       *testing.T
	cmd     *exec.Cmd
	BaseURL string
	done    chan error
	once    sync.Once

	logsMu sync.Mutex
	logs   bytes.Buffer
}

func startScrollsServer(t *testing.T, binPath, dataDir string) *runningServer {
	t.Helper()

	cmd := exec.Command(binPath,
		"serve",
		"--listen", "127.0.0.1:0",
		"--data-dir", dataDir,
		"--harness-token", e2eHarnessToken,
		"--agent-token", e2eAgentToken,
	)

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("StderrPipe: %v", err)
	}
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		t.Fatalf("start scrolls serve: %v", err)
	}

	srv := &runningServer{
		t:    t,
		cmd:  cmd,
		done: make(chan error, 1),
	}

	listenCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			srv.logsMu.Lock()
			srv.logs.WriteString(line)
			srv.logs.WriteByte('\n')
			srv.logsMu.Unlock()

			var entry struct {
				Msg    string `json:"msg"`
				Listen string `json:"listen"`
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "starting scrolls server" && entry.Listen != "" {
				select {
				case listenCh <- entry.Listen:
				default:
				}
			}
		}
	}()

	go func() {
		srv.done <- cmd.Wait()
	}()

	select {
	case addr := <-listenCh:
		srv.BaseURL = "http://" + addr
	case err := <-srv.done:
		t.Fatalf("scrolls serve exited before listening: %v\nlogs:\n%s", err, srv.Logs())
	case <-time.After(15 * time.Second):
		srv.Stop()
		t.Fatalf("timed out waiting for scrolls serve startup\nlogs:\n%s", srv.Logs())
	}

	return srv
}

func (s *runningServer) Logs() string {
	s.logsMu.Lock()
	defer s.logsMu.Unlock()
	return s.logs.String()
}

func (s *runningServer) Stop() {
	s.once.Do(func() {
		if s.cmd == nil || s.cmd.Process == nil {
			return
		}
		if runtime.GOOS != "windows" {
			_ = s.cmd.Process.Signal(os.Interrupt)
			select {
			case <-s.done:
				return
			case <-time.After(5 * time.Second):
			}
		}
		_ = s.cmd.Process.Kill()
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
	})
}

// --- MCP Client Helpers ---

type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(clone)
}

func connectMCPClient(t *testing.T, endpoint, token string) *sdkmcp.ClientSession {
	t.Helper()
	return connectMCPClientWithTimeout(t, endpoint, token, 30*time.Second)
}

func connectMCPClientWithTimeout(t *testing.T, endpoint, token string, timeout time.Duration) *sdkmcp.ClientSession {
	t.Helper()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    "scrolls-e2e-client",
		Version: "0.1.0",
	}, nil)

	httpClient := &http.Client{
		Transport: &bearerRoundTripper{
			base:  http.DefaultTransport,
			token: token,
		},
		Timeout: timeout,
	}
	transport := &sdkmcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}

	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect MCP client %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callToolJSON[T any](t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) T {
	t.Helper()

	res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	raw := extractTextContent(t, res)
	if res.IsError {
		t.Fatalf("CallTool(%s) returned error: %s", name, raw)
	}
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("CallTool(%s) unmarshal %q: %v", name, raw, err)
	}
	return out
}

func callToolExpectDomainError(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any, wantCode domain.ErrorCode) domain.DomainError {
	t.Helper()

	res, err := session.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) unexpected protocol error: %v", name, err)
	}
	raw := extractTextContent(t, res)
	if !res.IsError {
		t.Fatalf("CallTool(%s) expected error %s, got success: %s", name, wantCode, raw)
	}
	var de domain.DomainError
	if err := json.Unmarshal([]byte(raw), &de); err != nil {
		t.Fatalf("CallTool(%s) error JSON %q: %v", name, raw, err)
	}
	if de.Code != wantCode {
		t.Fatalf("CallTool(%s) code = %q, want %q (msg=%q, details=%v)", name, de.Code, wantCode, de.Message, de.Details)
	}
	return de
}

func extractTextContent(t *testing.T, res *sdkmcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatalf("empty CallToolResult content")
	}
	tc, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

// --- SSE Helpers ---

type sseSubscriber struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once

	mu     sync.Mutex
	events []audit.Event
	notify chan struct{}
}

func startSSESubscriber(t *testing.T, url string) *sseSubscriber {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("NewRequest SSE: %v", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET %s: %v", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		cancel()
		t.Fatalf("SSE status = %d, body = %s", resp.StatusCode, string(body))
	}

	sub := &sseSubscriber{
		cancel: cancel,
		done:   make(chan struct{}),
		notify: make(chan struct{}, 1),
	}

	connected := make(chan struct{})
	go func() {
		defer close(sub.done)
		defer resp.Body.Close()

		reader := bufio.NewReader(resp.Body)
		var connectedOnce sync.Once
		for {
			line, readErr := reader.ReadString('\n')
			trimmed := strings.TrimSpace(line)
			if trimmed == ": connected" {
				connectedOnce.Do(func() { close(connected) })
			} else if strings.HasPrefix(trimmed, "data: ") {
				payload := strings.TrimPrefix(trimmed, "data: ")
				var ev audit.Event
				if err := json.Unmarshal([]byte(payload), &ev); err == nil {
					sub.mu.Lock()
					sub.events = append(sub.events, ev)
					sub.mu.Unlock()
					select {
					case sub.notify <- struct{}{}:
					default:
					}
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		sub.Close()
		t.Fatalf("timed out waiting for SSE : connected")
	}

	return sub
}

func (s *sseSubscriber) WaitFor(t *testing.T, timeout time.Duration, pred func(audit.Event) bool, desc string) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	for {
		s.mu.Lock()
		for _, ev := range s.events {
			if pred(ev) {
				s.mu.Unlock()
				return
			}
		}
		s.mu.Unlock()

		select {
		case <-s.notify:
		case <-deadline.C:
			s.mu.Lock()
			captured := append([]audit.Event(nil), s.events...)
			s.mu.Unlock()
			t.Fatalf("timed out waiting for SSE event %q; captured %d events: %+v", desc, len(captured), captured)
		}
	}
}

func (s *sseSubscriber) Close() {
	s.once.Do(func() {
		s.cancel()
		<-s.done
	})
}

// --- REST API Verification & Snapshot Helpers ---

func verifyHealthOK(t *testing.T, baseURL string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(baseURL + "/api/v1/health")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("health returned %d: %s", resp.StatusCode, string(body))
			}
		} else if time.Now().After(deadline) {
			t.Fatalf("GET /api/v1/health failed: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func verifyRootSPA(t *testing.T, baseURL string) {
	t.Helper()
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(strings.ToLower(string(body)), "<html") {
		t.Fatalf("expected HTML from embedded SPA root, got: %q", string(body))
	}
}

func fetchArtifactContent(t *testing.T, baseURL, artifactID string) ([]byte, http.Header) {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/artifacts/%s/content", baseURL, artifactID))
	if err != nil {
		t.Fatalf("GET artifact content %s: %v", artifactID, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read artifact content %s: %v", artifactID, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET artifact content %s status = %d: %s", artifactID, resp.StatusCode, string(body))
	}
	return body, resp.Header.Clone()
}

type restSnapshot struct {
	Endpoints     map[string]any
	ArtifactBlobs map[string][]byte
	HealthStatus  string
	AuditCount    int
}

func captureRESTSnapshot(t *testing.T, baseURL string, artifactIDs []string) restSnapshot {
	t.Helper()

	paths := []string{
		"/api/v1/projects",
		"/api/v1/projects/alpha/entities",
		"/api/v1/entities/alpha:ticket:ALPHA-001",
		"/api/v1/entities/alpha:ticket:ALPHA-002",
		"/api/v1/entities/alpha:adr:ADR-001",
		"/api/v1/entities/alpha:adr:ADR-002",
		"/api/v1/entities/alpha:doc:docs/e2e/runbook",
		"/api/v1/search?q=SQLite&project=alpha",
		"/api/v1/audit?order=asc",
		"/api/v1/health",
	}
	for _, id := range artifactIDs {
		paths = append(paths, "/api/v1/artifacts/"+id)
	}

	snap := restSnapshot{
		Endpoints:     make(map[string]any, len(paths)),
		ArtifactBlobs: make(map[string][]byte, len(artifactIDs)),
	}

	for _, p := range paths {
		resp, err := http.Get(baseURL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d: %s", p, resp.StatusCode, string(body))
		}
		var parsed any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("unmarshal %s: %v", p, err)
		}
		snap.Endpoints[p] = parsed

		if p == "/api/v1/health" {
			if m, ok := parsed.(map[string]any); ok {
				if s, ok := m["status"].(string); ok {
					snap.HealthStatus = s
				}
			}
		}
		if p == "/api/v1/audit?order=asc" {
			if m, ok := parsed.(map[string]any); ok {
				if evs, ok := m["events"].([]any); ok {
					snap.AuditCount = len(evs)
				}
			}
		}
	}

	for _, id := range artifactIDs {
		content, _ := fetchArtifactContent(t, baseURL, id)
		snap.ArtifactBlobs[id] = content
	}

	return snap
}
