package markdown

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
)

func strPtr(s string) *string { return &s }

func TestProjectCodecRoundTripAndFieldOrder(t *testing.T) {
	created := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 25, 17, 25, 0, 0, time.UTC)

	orig := &domain.Project{
		ID:            "scrolls",
		Prefix:        "SCROLLS",
		Title:         "Scrolls Knowledge & Issue Tracker",
		Status:        domain.ProjectStatusActive,
		WorkspaceRoot: "C:/Projects/demo",
		Body:          "Краткое описание проекта.\n\nВторая строка.",
		CreatedAt:     created,
		UpdatedAt:     updated,
	}

	raw1, err := FormatProject(orig)
	if err != nil {
		t.Fatalf("FormatProject failed: %v", err)
	}
	if bytes.Contains(raw1, []byte("\r")) {
		t.Fatalf("formatted project contains CR bytes")
	}

	assertKeyOrder(t, string(raw1), []string{
		"type:", "id:", "prefix:", "title:", "status:", "workspace_root:", "created_at:", "updated_at:",
	})

	parsed1, err := ParseProject(raw1)
	if err != nil {
		t.Fatalf("ParseProject failed: %v", err)
	}
	if parsed1.Revision != ComputeRevision(raw1) {
		t.Fatalf("revision mismatch: got %s, want %s", parsed1.Revision, ComputeRevision(raw1))
	}

	raw2, err := FormatProject(parsed1)
	if err != nil {
		t.Fatalf("second FormatProject failed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("round-trip mismatch:\n--- raw1 ---\n%s\n--- raw2 ---\n%s", raw1, raw2)
	}
	if ComputeRevision(raw1) != ComputeRevision(raw2) {
		t.Fatalf("SHA-256 changed across round-trip")
	}

	parsed2, err := ParseProject(raw2)
	if err != nil {
		t.Fatalf("second ParseProject failed: %v", err)
	}
	if !reflect.DeepEqual(parsed1, parsed2) {
		t.Fatalf("parsed structs differ across round-trip:\n%+v\nvs\n%+v", parsed1, parsed2)
	}
}

func TestTicketCodecRoundTripAndFieldOrder(t *testing.T) {
	created := time.Date(2026, 12, 25, 12, 10, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 25, 14, 35, 0, 0, time.UTC)

	orig := &domain.Ticket{
		ID:               "SCROLLS-003",
		Project:          "scrolls",
		Title:            "Канонический кодек YAML + Markdown",
		Status:           domain.TicketStatusInProgress,
		Priority:         domain.TicketPriorityCritical,
		Assignee:         strPtr("agent-coder-1"),
		RequiresEvidence: true,
		Labels:           []string{"backend", "markdown"},
		DependsOn:        []string{"SCROLLS-002"},
		RelatedADRs:      []string{"ADR-002"},
		Body:             "## Описание\n\nТекст описания.\n\n```markdown\n## Worklog\nпример внутри кода\n```",
		Worklog: []domain.WorklogEntry{
			{
				Timestamp: time.Date(2026, 12, 25, 14, 30, 0, 0, time.UTC),
				Actor:     "agent-coder-1",
				RunID:     "run_8f21a",
				Body:      "Реализован парсер и кодек.",
			},
			{
				Timestamp:   time.Date(2026, 12, 25, 14, 35, 0, 0, time.UTC),
				Actor:       "agent-coder-1",
				RunID:       "run_8f21a",
				Body:        "Собраны доказательства выполнения:\n- [artifact:art_20261225_9a1f] bench.log (log, 4.2 KB, sha256:4b825dc6) — Бенчмарк",
				ArtifactIDs: []string{"art_20261225_9a1f"},
			},
		},
		CreatedAt: created,
		UpdatedAt: updated,
	}

	raw1, err := FormatTicket(orig)
	if err != nil {
		t.Fatalf("FormatTicket failed: %v", err)
	}
	if bytes.Contains(raw1, []byte("\r")) {
		t.Fatalf("formatted ticket contains CR bytes")
	}

	assertKeyOrder(t, string(raw1), []string{
		"type:", "id:", "project:", "title:", "status:", "priority:",
		"assignee:", "requires_evidence:", "labels:", "depends_on:",
		"related_adrs:", "created_at:", "updated_at:",
	})

	parsed1, err := ParseTicket(raw1)
	if err != nil {
		t.Fatalf("ParseTicket failed: %v", err)
	}
	if len(parsed1.Worklog) != 2 {
		t.Fatalf("expected 2 worklog entries, got %d", len(parsed1.Worklog))
	}
	if !reflect.DeepEqual(parsed1.Worklog[1].ArtifactIDs, []string{"art_20261225_9a1f"}) {
		t.Fatalf("unexpected artifact IDs: %+v", parsed1.Worklog[1].ArtifactIDs)
	}

	raw2, err := FormatTicket(parsed1)
	if err != nil {
		t.Fatalf("second FormatTicket failed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatalf("ticket round-trip mismatch:\n--- raw1 ---\n%s\n--- raw2 ---\n%s", raw1, raw2)
	}
	if ComputeRevision(raw1) != ComputeRevision(raw2) {
		t.Fatalf("ticket SHA-256 changed across round-trip")
	}

	parsed2, err := ParseTicket(raw2)
	if err != nil {
		t.Fatalf("second ParseTicket failed: %v", err)
	}
	if !reflect.DeepEqual(parsed1, parsed2) {
		t.Fatalf("parsed tickets differ across round-trip")
	}
}

func TestTicketEpicMembershipPreservesCanonicalBytes(t *testing.T) {
	const legacy = `---
type: ticket
id: SCROLLS-003
project: scrolls
title: Markdown
status: in_progress
priority: high
assignee: agent-1
requires_evidence: true
labels:
  - backend
depends_on:
  - SCROLLS-002
related_adrs:
  - ADR-002
created_at: 2026-12-25T12:00:00Z
updated_at: 2026-12-25T14:00:00Z
---

## Описание

Упоминание EPIC-001 не задаёт принадлежность.

## Worklog

### 2026-12-25T14:00:00Z | actor: agent-1 | run: run_1
Проверен кодек.
`
	ticket, err := ParseTicket([]byte(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if ticket.EpicID != nil || ticket.Revision != ComputeRevision([]byte(legacy)) {
		t.Fatalf("unexpected legacy ticket: %+v", ticket)
	}
	withField := func(value string) string {
		return strings.Replace(legacy, "depends_on:", "epic_id: "+value+"\ndepends_on:", 1)
	}
	for _, id := range []*string{nil, strPtr("EPIC-001"), strPtr("EPIC-002"), nil} {
		ticket.EpicID = id
		want := legacy
		if id != nil {
			want = withField(*id)
		}
		raw, err := FormatTicket(ticket)
		if err != nil || string(raw) != want {
			t.Fatalf("FormatTicket: %v\ngot:\n%s\nwant:\n%s", err, raw, want)
		}
		ticket, err = ParseTicket(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ticket.EpicID, id) || ticket.Revision != ComputeRevision(raw) {
			t.Fatalf("unexpected ticket after membership change: %+v", ticket)
		}
	}

	if cleared, err := ParseTicket([]byte(withField("null"))); err != nil || cleared.EpicID != nil {
		t.Fatalf("epic_id: null should clear membership: %+v, %v", cleared, err)
	}
	for _, invalid := range []string{"SCROLLS-001", "other:epic:EPIC-001"} {
		if _, err := ParseTicket([]byte(withField(invalid))); err == nil {
			t.Errorf("ParseTicket accepted epic_id %q", invalid)
		}
		ticket.EpicID = &invalid
		if _, err := FormatTicket(ticket); err == nil {
			t.Errorf("FormatTicket accepted epic_id %q", invalid)
		}
	}
}

func TestEpicCodecRoundTripAndFieldOrder(t *testing.T) {
	const canonical = `---
type: epic
id: EPIC-003
project: scrolls
title: Хранение эпиков
status: active
depends_on:
  - EPIC-002
  - EPIC-001
related_docs:
  - docs/api/contract
related_adrs:
  - ADR-007
external_source: legacy
external_id: group-3
source_path: Epics/README.md
created_at: 2026-12-25T12:00:00Z
updated_at: 2026-12-26T13:00:00Z
---

## Цель

Сохранить историю.

## Worklog

Часть описания эпика.
`
	crlf := []byte(strings.ReplaceAll(canonical, "\n", "\r\n"))
	kind, entity, err := ParseAny(crlf)
	if err != nil {
		t.Fatal(err)
	}
	epic, ok := entity.(*domain.Epic)
	if kind != domain.EntityTypeEpic || !ok {
		t.Fatalf("ParseAny returned %q, %T", kind, entity)
	}
	if epic.Revision != ComputeRevision(crlf) || epic.Body != "## Цель\n\nСохранить историю.\n\n## Worklog\n\nЧасть описания эпика." {
		t.Fatalf("unexpected epic body or revision: %+v", epic)
	}
	epic.Body = strings.ReplaceAll(epic.Body, "\n", "\r")
	epic.SourcePath = strPtr(`Epics\draft\..\README.md`)
	raw, err := FormatEpic(epic)
	if err != nil || string(raw) != canonical {
		t.Fatalf("FormatEpic: %v\ngot:\n%s\nwant:\n%s", err, raw, canonical)
	}
	parsed, err := ParseEpic(raw)
	if err != nil || parsed.Revision != ComputeRevision(raw) || parsed.SourcePath == nil || *parsed.SourcePath != "Epics/README.md" {
		t.Fatalf("ParseEpic: %+v, %v", parsed, err)
	}
}

func TestEpicCodecOptionalFieldsAndValidation(t *testing.T) {
	ts := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	epic := &domain.Epic{
		ID: "EPIC-001", Project: "scrolls", Title: "Example", Status: domain.EpicStatusPlanned,
		CreatedAt: ts, UpdatedAt: ts,
	}
	raw, err := FormatEpic(epic)
	if err != nil {
		t.Fatal(err)
	}
	assertKeyOrder(t, string(raw), []string{
		"type:", "id:", "project:", "title:", "status:", "depends_on:",
		"related_docs:", "related_adrs:", "created_at:", "updated_at:",
	})
	parsed, err := ParseEpic(raw)
	if err != nil || parsed.DependsOn == nil || parsed.RelatedDocs == nil || parsed.RelatedADRs == nil {
		t.Fatalf("expected empty lists: %+v, %v", parsed, err)
	}
	for _, tc := range []struct{ from, to string }{
		{"type: epic", "type: ticket"},
		{"EPIC-001", "ADR-001"},
		{"scrolls", "../scrolls"},
		{"Example", "''"},
		{"planned", "draft"},
		{"created_at:", "extra: true\ncreated_at:"},
		{"created_at:", "external_source: legacy\ncreated_at:"},
		{"created_at:", "source_path: ../escape\ncreated_at:"},
		{"updated_at: 2026-12-26T12:00:00Z", ""},
	} {
		bad := strings.Replace(string(raw), tc.from, tc.to, 1)
		_, err := ParseEpic([]byte(bad))
		if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
			t.Errorf("ParseEpic after replacing %q with %q: expected VALIDATION_ERROR, got %v", tc.from, tc.to, err)
		}
	}
	epic.SourcePath = strPtr("../escape")
	if _, err := FormatEpic(epic); err == nil {
		t.Fatal("FormatEpic accepted invalid source_path")
	}
}

func TestADRCodecRoundTripAndFieldOrder(t *testing.T) {
	created := time.Date(2026, 12, 25, 12, 5, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 25, 12, 20, 0, 0, time.UTC)

	orig := &domain.ADR{
		ID:           "ADR-002",
		Project:      "scrolls",
		Title:        "Канонический Markdown + YAML Frontmatter",
		Status:       domain.ADRStatusAccepted,
		Supersedes:   nil,
		SupersededBy: strPtr("ADR-009"),
		Body:         "## Контекст\n\nОписание.\n\n## Решение\n\nРешение.",
		CreatedAt:    created,
		UpdatedAt:    updated,
	}

	raw1, err := FormatADR(orig)
	if err != nil {
		t.Fatalf("FormatADR failed: %v", err)
	}
	if bytes.Contains(raw1, []byte("\r")) {
		t.Fatalf("formatted ADR contains CR bytes")
	}

	assertKeyOrder(t, string(raw1), []string{
		"type:", "id:", "project:", "title:", "status:", "supersedes:", "superseded_by:", "created_at:", "updated_at:",
	})

	parsed1, err := ParseADR(raw1)
	if err != nil {
		t.Fatalf("ParseADR failed: %v", err)
	}
	raw2, err := FormatADR(parsed1)
	if err != nil {
		t.Fatalf("second FormatADR failed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) || ComputeRevision(raw1) != ComputeRevision(raw2) {
		t.Fatalf("ADR round-trip mismatch")
	}
	parsed2, err := ParseADR(raw2)
	if err != nil {
		t.Fatalf("second ParseADR failed: %v", err)
	}
	if !reflect.DeepEqual(parsed1, parsed2) {
		t.Fatalf("parsed ADRs differ across round-trip")
	}
}

func TestDocCodecRoundTripAndFieldOrder(t *testing.T) {
	created := time.Date(2026, 12, 25, 12, 15, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)

	orig := &domain.Doc{
		ID:          "docs/api/contract",
		Project:     "scrolls",
		Title:       "Контракт HTTP API",
		Status:      domain.DocStatusActive,
		Tags:        []string{"api", "http"},
		RelatedADRs: []string{"ADR-001", "ADR-002"},
		Body:        "## Эндпоинты\n\nОписание API.",
		CreatedAt:   created,
		UpdatedAt:   updated,
	}

	raw1, err := FormatDoc(orig)
	if err != nil {
		t.Fatalf("FormatDoc failed: %v", err)
	}
	if bytes.Contains(raw1, []byte("\r")) {
		t.Fatalf("formatted Doc contains CR bytes")
	}

	assertKeyOrder(t, string(raw1), []string{
		"type:", "id:", "project:", "title:", "status:", "tags:", "related_adrs:", "created_at:", "updated_at:",
	})

	parsed1, err := ParseDoc(raw1)
	if err != nil {
		t.Fatalf("ParseDoc failed: %v", err)
	}
	raw2, err := FormatDoc(parsed1)
	if err != nil {
		t.Fatalf("second FormatDoc failed: %v", err)
	}
	if !bytes.Equal(raw1, raw2) || ComputeRevision(raw1) != ComputeRevision(raw2) {
		t.Fatalf("Doc round-trip mismatch")
	}
	parsed2, err := ParseDoc(raw2)
	if err != nil {
		t.Fatalf("second ParseDoc failed: %v", err)
	}
	if !reflect.DeepEqual(parsed1, parsed2) {
		t.Fatalf("parsed Docs differ across round-trip")
	}
}

func TestCRLFNormalizationOnParseAndLFOnFormat(t *testing.T) {
	crlfDoc := strings.Join([]string{
		"---",
		"type: doc",
		"id: docs/guide",
		"project: scrolls",
		"title: Guide",
		"status: draft",
		"tags: []",
		"related_adrs: []",
		"created_at: 2026-12-25T12:00:00Z",
		"updated_at: 2026-12-25T12:00:00Z",
		"---",
		"",
		"## Intro",
		"",
		"Hello CRLF",
		"",
	}, "\r\n")

	parsed, err := ParseDoc([]byte(crlfDoc))
	if err != nil {
		t.Fatalf("ParseDoc(CRLF) failed: %v", err)
	}
	if strings.Contains(parsed.Body, "\r") {
		t.Fatalf("parsed body still contains CR")
	}
	// Revision must reflect the exact bytes on disk (including CRLF).
	if parsed.Revision != ComputeRevision([]byte(crlfDoc)) {
		t.Fatalf("revision does not match exact input bytes")
	}

	formatted, err := FormatDoc(parsed)
	if err != nil {
		t.Fatalf("FormatDoc failed: %v", err)
	}
	if bytes.Contains(formatted, []byte("\r")) {
		t.Fatalf("formatted output must use LF only")
	}
}

func TestParseValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"missing frontmatter", "# Just markdown\n"},
		{"unclosed frontmatter", "---\ntype: doc\nid: docs/a\n"},
		{"empty frontmatter", "---\n---\n\nbody\n"},
		{"unknown type", "---\ntype: unknown\n---\n"},
		{"unknown yaml field", "---\ntype: doc\nid: docs/a\nproject: scrolls\ntitle: A\nstatus: draft\nextra_field: 1\ncreated_at: 2026-12-25T12:00:00Z\nupdated_at: 2026-12-25T12:00:00Z\n---\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseAny([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected validation error, got nil")
			}
			code, ok := domain.ErrorCodeOf(err)
			if !ok || code != domain.ErrCodeValidationError {
				t.Fatalf("expected VALIDATION_ERROR, got %v", err)
			}
		})
	}
}

func TestParseMarkdownFiles(t *testing.T) {
	files := []struct {
		path     string
		wantType domain.EntityType
	}{
		{filepath.Join("testdata", "project.md"), domain.EntityTypeProject},
		{filepath.Join("testdata", "ADR-002.md"), domain.EntityTypeADR},
		{filepath.Join("..", "..", "docs", "integration.md"), domain.EntityTypeDoc},
		{filepath.Join("..", "..", "docs", "integration.ru.md"), domain.EntityTypeDoc},
		{filepath.Join("..", "..", "docs", "migration-runbook.md"), domain.EntityTypeDoc},
		{filepath.Join("..", "..", "docs", "migration-runbook.ru.md"), domain.EntityTypeDoc},
		{filepath.Join("testdata", "DEMO-003.md"), domain.EntityTypeTicket},
	}

	for _, f := range files {
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatalf("read %s: %v", f.path, err)
		}
		gotType, entity, err := ParseAny(data)
		if err != nil {
			t.Fatalf("ParseAny(%s) failed: %v", f.path, err)
		}
		if gotType != f.wantType {
			t.Fatalf("ParseAny(%s) type = %s, want %s", f.path, gotType, f.wantType)
		}

		var canonical1 []byte
		switch e := entity.(type) {
		case *domain.Project:
			canonical1, err = FormatProject(e)
		case *domain.Ticket:
			canonical1, err = FormatTicket(e)
		case *domain.ADR:
			canonical1, err = FormatADR(e)
		case *domain.Doc:
			name := strings.TrimSuffix(filepath.Base(f.path), ".md")
			if want := "docs/" + strings.ReplaceAll(name, ".ru", "-ru"); e.ID != want {
				t.Errorf("%s: document ID = %q, want %q", f.path, e.ID, want)
			}
			canonical1, err = FormatDoc(e)
		}
		if err != nil {
			t.Fatalf("Format(%s) failed: %v", f.path, err)
		}

		// Re-parse canonical output and verify byte-identical second format.
		_, entity2, err := ParseAny(canonical1)
		if err != nil {
			t.Fatalf("re-ParseAny(%s) failed: %v", f.path, err)
		}
		var canonical2 []byte
		switch e := entity2.(type) {
		case *domain.Project:
			canonical2, err = FormatProject(e)
		case *domain.Ticket:
			canonical2, err = FormatTicket(e)
		case *domain.ADR:
			canonical2, err = FormatADR(e)
		case *domain.Doc:
			canonical2, err = FormatDoc(e)
		}
		if err != nil {
			t.Fatalf("re-Format(%s) failed: %v", f.path, err)
		}
		if !bytes.Equal(canonical1, canonical2) {
			t.Fatalf("canonical round-trip mismatch for %s", f.path)
		}
	}
}

func assertKeyOrder(t *testing.T, formatted string, keys []string) {
	t.Helper()
	fm, _, err := SplitFrontmatter([]byte(formatted))
	if err != nil {
		t.Fatalf("SplitFrontmatter failed: %v", err)
	}
	lines := strings.Split(fm, "\n")
	var topKeys []string
	for _, line := range lines {
		if len(line) == 0 || line[0] == ' ' || line[0] == '-' {
			continue
		}
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			topKeys = append(topKeys, line[:idx+1])
		}
	}
	if !reflect.DeepEqual(topKeys, keys) {
		t.Fatalf("frontmatter key order mismatch:\ngot:  %v\nwant: %v", topKeys, keys)
	}
}

func TestExternalRefRoundTripAndValidation(t *testing.T) {
	ts := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	ticket := &domain.Ticket{
		ID:             "SCROLLS-010",
		Project:        "scrolls",
		Title:          "Imported ticket",
		Status:         domain.TicketStatusDone,
		Priority:       domain.TicketPriorityHigh,
		ExternalSource: strPtr("legacy-md"),
		ExternalID:     strPtr("EXT-001"),
		Body:           "Migrated history",
		CreatedAt:      ts,
		UpdatedAt:      ts,
	}
	rawTicket, err := FormatTicket(ticket)
	if err != nil {
		t.Fatalf("FormatTicket(external ref) failed: %v", err)
	}
	assertKeyOrder(t, string(rawTicket), []string{
		"type:", "id:", "project:", "title:", "status:", "priority:",
		"assignee:", "requires_evidence:", "labels:", "depends_on:",
		"related_adrs:", "external_source:", "external_id:", "created_at:", "updated_at:",
	})
	parsedTicket, err := ParseTicket(rawTicket)
	if err != nil {
		t.Fatalf("ParseTicket(external ref) failed: %v", err)
	}
	if parsedTicket.ExternalSource == nil || *parsedTicket.ExternalSource != "legacy-md" ||
		parsedTicket.ExternalID == nil || *parsedTicket.ExternalID != "EXT-001" {
		t.Fatalf("unexpected parsed external ref: %+v / %+v", parsedTicket.ExternalSource, parsedTicket.ExternalID)
	}

	// Partial external ref (only external_id without external_source) must fail validation.
	_, err = FormatTicket(&domain.Ticket{
		ID:         "SCROLLS-011",
		Project:    "scrolls",
		Title:      "Incomplete external ref",
		Status:     domain.TicketStatusBacklog,
		Priority:   domain.TicketPriorityMedium,
		ExternalID: strPtr("EXT-002"),
		CreatedAt:  ts,
		UpdatedAt:  ts,
	})
	if code, ok := domain.ErrorCodeOf(err); !ok || code != domain.ErrCodeValidationError {
		t.Fatalf("expected VALIDATION_ERROR for missing external_source, got %v", err)
	}
}
