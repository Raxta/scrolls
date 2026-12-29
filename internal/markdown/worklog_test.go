package markdown

import (
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
)

func TestAppendWorklogAndReplaceTicketDescriptionProtectWorklog(t *testing.T) {
	initialBody := "## Описание\n\nИсходное описание задачи.\n\n## Worklog"

	entry1 := domain.WorklogEntry{
		Timestamp: time.Date(2026, 12, 25, 14, 30, 0, 0, time.UTC),
		Actor:     "agent-coder-1",
		RunID:     "run_1",
		Body:      "Первая запись прогресса.",
	}
	body1, err := AppendWorklog(initialBody, entry1)
	if err != nil {
		t.Fatalf("AppendWorklog(1) failed: %v", err)
	}

	entry2 := domain.WorklogEntry{
		Timestamp: time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC),
		Actor:     "agent-coder-2",
		RunID:     "run_2",
		Body:      "Вторая запись прогресса.\nС несколькими строками.",
	}
	body2, err := AppendWorklog(body1, entry2)
	if err != nil {
		t.Fatalf("AppendWorklog(2) failed: %v", err)
	}

	_, worklogBefore, hasWL := SplitTicketBody(body2)
	if !hasWL {
		t.Fatalf("expected ## Worklog section to exist")
	}

	// Replace description and verify Worklog is preserved verbatim.
	newDesc := "## Описание\n\nПолностью обновленное описание.\n\n```markdown\n## Worklog\nэто всего лишь пример внутри блока кода\n```"
	body3, err := ReplaceTicketDescription(body2, newDesc)
	if err != nil {
		t.Fatalf("ReplaceTicketDescription failed: %v", err)
	}

	gotDesc, worklogAfter, hasWLAfter := SplitTicketBody(body3)
	if !hasWLAfter {
		t.Fatalf("expected ## Worklog section after ReplaceTicketDescription")
	}
	if gotDesc != newDesc {
		t.Fatalf("description mismatch:\ngot:\n%s\nwant:\n%s", gotDesc, newDesc)
	}
	if worklogAfter != worklogBefore {
		t.Fatalf("Worklog was altered by ReplaceTicketDescription!\nbefore:\n%s\nafter:\n%s", worklogBefore, worklogAfter)
	}

	entries, err := ParseWorklogEntries(worklogAfter)
	if err != nil {
		t.Fatalf("ParseWorklogEntries failed: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Actor != "agent-coder-1" || entries[1].Actor != "agent-coder-2" {
		t.Fatalf("unexpected entry actors: %+v", entries)
	}
}

func TestReplaceTicketDescriptionRejectsWorklogHeadingInjection(t *testing.T) {
	body := "## Описание\n\nСтарое\n\n## Worklog\n\n### 2026-12-25T14:30:00Z | actor: a | run: r\nЗапись."
	_, err := ReplaceTicketDescription(body, "## Описание\n\nНовое\n\n## Worklog\n\nПодделка")
	if err == nil {
		t.Fatalf("expected error when new description contains ## Worklog outside code fence")
	}
	code, ok := domain.ErrorCodeOf(err)
	if !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("expected VALIDATION_ERROR, got %v", err)
	}
}

func TestAppendWorklogCreatesSectionWhenMissing(t *testing.T) {
	body := "## Описание\n\nБез секции Worklog."
	entry := domain.WorklogEntry{
		Timestamp: time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC),
		Actor:     "harness",
		RunID:     "run_99",
		Body:      "Первая запись.",
	}
	updated, err := AppendWorklog(body, entry)
	if err != nil {
		t.Fatalf("AppendWorklog failed: %v", err)
	}
	desc, wl, hasWL := SplitTicketBody(updated)
	if !hasWL || desc != body {
		t.Fatalf("unexpected split: hasWL=%v desc=%q", hasWL, desc)
	}
	entries, err := ParseWorklogEntries(wl)
	if err != nil || len(entries) != 1 || entries[0].Body != "Первая запись." {
		t.Fatalf("unexpected entries: %+v, err=%v", entries, err)
	}
}

func TestFormatArtifactWorklogEntry(t *testing.T) {
	artifacts := []domain.ArtifactMeta{
		{
			ArtifactID: "art_20261225_9a1f",
			Filename:   "bench_fts.log",
			Kind:       domain.ArtifactKindLog,
			SizeBytes:  4301, // 4.2 KB
			SHA256:     "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
			Caption:    "Прогон бенчмарка переиндексации 1000 файлов",
		},
		{
			ArtifactID: "art_20261225_b2c3",
			Filename:   "kanban.png",
			Kind:       domain.ArtifactKindScreenshot,
			SizeBytes:  512,
			SHA256:     "abcdef1234567890",
			Caption:    "Скриншот доски",
		},
	}

	got := FormatArtifactWorklogEntry(artifacts)
	wantLine1 := "- [artifact:art_20261225_9a1f] bench_fts.log (log, 4.2 KB, sha256:4b825dc6) — Прогон бенчмарка переиндексации 1000 файлов"
	wantLine2 := "- [artifact:art_20261225_b2c3] kanban.png (screenshot, 512 B, sha256:abcdef12) — Скриншот доски"

	if !strings.Contains(got, wantLine1) {
		t.Fatalf("missing expected artifact line 1:\ngot:\n%s\nwant substring:\n%s", got, wantLine1)
	}
	if !strings.Contains(got, wantLine2) {
		t.Fatalf("missing expected artifact line 2:\ngot:\n%s\nwant substring:\n%s", got, wantLine2)
	}

	// Verify artifact IDs round-trip through ParseWorklogEntries.
	entry := NewArtifactWorklogEntry(time.Date(2026, 12, 25, 16, 10, 0, 0, time.UTC), "agent-1", "run_1", artifacts)
	body, err := AppendWorklog("## Описание\n\nТест", entry)
	if err != nil {
		t.Fatalf("AppendWorklog failed: %v", err)
	}
	_, wlRaw, _ := SplitTicketBody(body)
	parsed, err := ParseWorklogEntries(wlRaw)
	if err != nil || len(parsed) != 1 {
		t.Fatalf("ParseWorklogEntries failed: %v, len=%d", err, len(parsed))
	}
	if len(parsed[0].ArtifactIDs) != 2 || parsed[0].ArtifactIDs[0] != "art_20261225_9a1f" || parsed[0].ArtifactIDs[1] != "art_20261225_b2c3" {
		t.Fatalf("unexpected extracted ArtifactIDs: %+v", parsed[0].ArtifactIDs)
	}
}
