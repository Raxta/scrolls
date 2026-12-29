package app

import (
	"context"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
)

func TestCompareDocs(t *testing.T) {
	before := domain.Doc{ID: "docs/test", Project: "demo", Title: "Пример", Body: "# Код\n\n~~~\nДо\n\n~~~"}
	after := before
	after.Tags, after.RelatedADRs = []string{}, []string{}
	after.Body = strings.ReplaceAll(before.Body, "\n", "\r\n") + "\r\n"
	after.UpdatedAt = time.Unix(10, 0)
	same, err := CompareDocs(t.Context(), &before, &after, 0, 0)
	if err != nil || same.Total != 0 || len(same.Hunks) != 0 || same.Added != 0 || same.Removed != 0 ||
		len(same.Metadata) != 1 || same.Metadata[0].Field != "updated_at" {
		t.Fatalf("normalized bodies: %+v %v", same, err)
	}
	after.Body = "# Код\r\n\r\n~~~\r\nПосле\r\n~~~"
	after.Title = "Правка"
	diff, err := CompareDocs(t.Context(), &before, &after, 0, 0)
	if err != nil || diff.Removed != 2 || diff.Added != 1 || len(diff.Hunks) != 1 ||
		len(diff.Metadata) != 2 || diff.Metadata[0].Field != "title" || diff.Metadata[1].Field != "updated_at" {
		t.Fatalf("changed bodies: %+v %v", diff, err)
	}
	want := []DocDiffLine{
		{"context", 1, 1, "# Код"}, {"context", 2, 2, ""}, {"context", 3, 3, "~~~"},
		{"remove", 4, 0, "До"}, {"remove", 5, 0, ""}, {"add", 0, 4, "После"}, {"context", 6, 5, "~~~"},
	}
	if !slices.Equal(diff.Hunks[0].Lines, want) {
		t.Fatalf("unexpected line numbers or text: %+v", diff.Hunks)
	}
	after.Body = ""
	deleted, err := CompareDocs(t.Context(), &before, &after, 1, 0)
	if err != nil || deleted.Removed != 6 || deleted.Added != 0 || deleted.Total != 6 || deleted.NextOffset != 1 {
		t.Fatalf("cleared body: %+v %v", deleted, err)
	}
	reversed, err := CompareDocs(t.Context(), &after, &before, 1, 5)
	if err != nil || reversed.Removed != 0 || reversed.Added != 6 || reversed.HasMore || reversed.Hunks[0].Lines[0].NewLine != 6 {
		t.Fatalf("reverse diff: %+v %v", reversed, err)
	}
	after.ID = "docs/other"
	_, err = CompareDocs(t.Context(), &before, &after, 0, 0)
	assertDomainErrorCode(t, err, domain.ErrCodeValidationError)
}

func TestCompareDocsRewrite(t *testing.T) {
	report := func(line string) *domain.Doc {
		return &domain.Doc{Body: strings.Repeat(line+"\n", 10000) + "# Итог" + strings.Repeat("\n"+line, 10000)}
	}
	d, err := CompareDocs(t.Context(), report("До"), report("После"), 3, 19999)
	if err != nil || d.Added != 20000 || d.Removed != 20000 || d.Total != 40001 || d.NextOffset != 20002 ||
		d.Hunks[0].Lines[1] != (DocDiffLine{"context", 10001, 10001, "# Итог"}) {
		t.Fatalf("large rewrite: %+v %v", d, err)
	}
}

func TestCompareDocsPagination(t *testing.T) {
	middle := strings.Repeat("\nтекст", 20000)
	before := domain.Doc{Body: "old" + middle + "\nend"}
	after := domain.Doc{Body: "new" + middle + "\ndone"}
	all, err := CompareDocs(t.Context(), &before, &after, 0, 0)
	if err != nil || all.Added != 2 || all.Removed != 2 || all.Total != 10 || len(all.Hunks) != 2 {
		t.Fatalf("whole diff: %+v %v", all, err)
	}
	var hunks []DocDiffHunk
	for offset := 0; ; {
		part, err := CompareDocs(t.Context(), &before, &after, 3, offset)
		if err != nil || part.Total != all.Total || part.Added != all.Added || part.Removed != all.Removed {
			t.Fatalf("part: %+v %v", part, err)
		}
		for _, h := range part.Hunks {
			if h.Index > len(hunks) {
				hunks = append(hunks, h)
			} else {
				hunks[h.Index-1].Lines = append(hunks[h.Index-1].Lines, h.Lines...)
			}
		}
		if !part.HasMore {
			break
		}
		if part.NextOffset != offset+3 {
			t.Fatal(part)
		}
		offset = part.NextOffset
	}
	if !reflect.DeepEqual(hunks, all.Hunks) {
		t.Fatalf("pages lost lines: %+v", hunks)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CompareDocs(ctx, &before, &after, 0, 0); err != context.Canceled {
		t.Fatalf("canceled: %v", err)
	}
}

// Check both reconstruction and shortest edit length against an independent
// small dynamic program. Repeated lines make several alignments possible.
func TestLineEdits(t *testing.T) {
	rng := rand.New(rand.NewPCG(2, 5))
	lines := func() []string {
		items := make([]string, rng.IntN(28))
		for i := range items {
			items[i] = []string{"", "a", "b", "c"}[rng.IntN(4)]
		}
		return items
	}
	for range 3000 {
		a, b := lines(), lines()
		var edits lineEdits
		if err := edits.compare(t.Context(), a, b); err != nil {
			t.Fatal(err)
		}
		i, j := 0, 0
		for _, op := range edits {
			switch op {
			case '-':
				i++
			case '+':
				j++
			case ' ':
				if a[i] != b[j] {
					t.Fatalf("context differs: %q %q %q", a, b, edits)
				}
				i++
				j++
			}
		}
		var lcs [28][28]int
		for x := range a {
			for y := range b {
				if a[x] == b[y] {
					lcs[x+1][y+1] = lcs[x][y] + 1
				} else {
					lcs[x+1][y+1] = max(lcs[x][y+1], lcs[x+1][y])
				}
			}
		}
		if i != len(a) || j != len(b) || len(edits) != i+j-lcs[i][j] {
			t.Fatalf("invalid script: %q %q %q", a, b, edits)
		}
	}
}
