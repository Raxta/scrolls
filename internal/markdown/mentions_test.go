package markdown

import (
	"reflect"
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func TestExtractMentionsOutsideCodeBlocksAndDeduplicated(t *testing.T) {
	md := strings.Join([]string{
		"Связано с SCROLLS-002, `SCROLLS-003` и повторно SCROLLS-002.",
		"Архитектурные решения: ADR-001, ADR-002, ADR-001.",
		"Документация: docs/arch-design, [контракт](docs/api/contract.md), docs/arch-design.",
		"Не должно матчить URL https://example.com/docs/external или my-docs/foo.",
		"",
		"```go",
		"// Внутри backtick-блока кода: SCROLLS-999, ADR-999, docs/ignored-code",
		"```",
		"",
		"~~~text",
		"Внутри tilde-блока кода: SCROLLS-888, ADR-888, docs/ignored-tilde",
		"~~~",
		"",
		"После блоков кода: SCROLLS-004 и docs/sub_dir/guide-1.",
	}, "\n")

	got := ExtractMentions(md, "SCROLLS")
	want := []Mention{
		{Type: domain.EntityTypeTicket, Target: "SCROLLS-002"},
		{Type: domain.EntityTypeTicket, Target: "SCROLLS-003"},
		{Type: domain.EntityTypeADR, Target: "ADR-001"},
		{Type: domain.EntityTypeADR, Target: "ADR-002"},
		{Type: domain.EntityTypeDoc, Target: "docs/arch-design"},
		{Type: domain.EntityTypeDoc, Target: "docs/api/contract"},
		{Type: domain.EntityTypeTicket, Target: "SCROLLS-004"},
		{Type: domain.EntityTypeDoc, Target: "docs/sub_dir/guide-1"},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractMentions mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestExtractMentionsGenericPrefixAndADRSeparation(t *testing.T) {
	md := "Смотри PAY-42, V2-10, ADR-005 и docs/payments/flow."
	got := ExtractMentions(md, "")
	want := []Mention{
		{Type: domain.EntityTypeTicket, Target: "PAY-42"},
		{Type: domain.EntityTypeTicket, Target: "V2-10"},
		{Type: domain.EntityTypeADR, Target: "ADR-005"},
		{Type: domain.EntityTypeDoc, Target: "docs/payments/flow"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractMentions(generic) mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestExtractMentionsIgnoresFalsePositivesWithPrefix(t *testing.T) {
	md := "Используем SHA-256 и UTF-8 для тикета SCROLLS-003 (не MYSCROLLS-003 и не SCROLLS-003X)."
	got := ExtractMentions(md, "SCROLLS")
	want := []Mention{
		{Type: domain.EntityTypeTicket, Target: "SCROLLS-003"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected mentions: got %+v, want %+v", got, want)
	}
}
