package app

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

type DocDiff struct {
	DocPage
	Added    int                 `json:"added"`
	Removed  int                 `json:"removed"`
	Metadata []DocMetadataChange `json:"metadata"`
	Hunks    []DocDiffHunk       `json:"hunks"`
}

type DocMetadataChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

type DocDiffHunk struct {
	Index int           `json:"index"`
	Lines []DocDiffLine `json:"lines"`
}

type DocDiffLine struct {
	Kind    string `json:"kind"`
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Text    string `json:"text"`
}

// CompareDocs accepts both published documents and in-memory proposals. Line
// numbers refer to the normalized body returned by get_entity, starting at 1.
func CompareDocs(ctx context.Context, before, after *domain.Doc, limit, offset int) (DocDiff, error) {
	if before == nil || after == nil || before.UID() != after.UID() {
		return DocDiff{}, domain.NewValidationError("uid", "document_mismatch", "both documents must have the same UID")
	}
	limit, err := docPageLimit(limit, offset)
	if err != nil {
		return DocDiff{}, err
	}
	if err := ctx.Err(); err != nil {
		return DocDiff{}, err
	}
	out := DocDiff{Metadata: []DocMetadataChange{}, Hunks: []DocDiffHunk{}}
	field := func(name string, old, next any) {
		if !reflect.DeepEqual(old, next) {
			out.Metadata = append(out.Metadata, DocMetadataChange{Field: name, Before: old, After: next})
		}
	}
	field("title", before.Title, after.Title)
	field("status", before.Status, after.Status)
	if !slices.Equal(before.Tags, after.Tags) {
		field("tags", before.Tags, after.Tags)
	}
	if !slices.Equal(before.RelatedADRs, after.RelatedADRs) {
		field("related_adrs", before.RelatedADRs, after.RelatedADRs)
	}
	field("external_source", before.ExternalSource, after.ExternalSource)
	field("external_id", before.ExternalID, after.ExternalID)
	field("source_path", before.SourcePath, after.SourcePath)
	field("created_at", before.CreatedAt.UTC(), after.CreatedAt.UTC())
	field("updated_at", before.UpdatedAt.UTC(), after.UpdatedAt.UTC())

	body := func(doc *domain.Doc) string { return strings.Trim(markdown.NormalizeLF(doc.Body), "\n") }
	old, next := body(before), body(after)
	if old == next {
		return out, nil
	}
	lines := func(body string) []string {
		if body == "" {
			return nil
		}
		return strings.Split(body, "\n")
	}
	a, b := lines(old), lines(next)
	ops := make(lineEdits, 0, len(a)+len(b))
	if err := ops.compare(ctx, a, b); err != nil {
		return DocDiff{}, err
	}
	out.page(ops, a, b, limit, offset)
	return out, nil
}

// Keep three context lines on each side. Each page counts the entire edit
// script but only materializes the requested lines, even within a single hunk.
func (d *DocDiff) page(ops lineEdits, a, b []string, limit, offset int) {
	const contextLines = 3
	old, next, hunk := 0, 0, 0
	inHunk := false
	for i, op := range ops {
		var line DocDiffLine
		switch op {
		case '-':
			old++
			d.Removed++
			line = DocDiffLine{Kind: "remove", OldLine: old, Text: a[old-1]}
		case '+':
			next++
			d.Added++
			line = DocDiffLine{Kind: "add", NewLine: next, Text: b[next-1]}
		default:
			old++
			next++
			if !bytes.ContainsAny(ops[max(0, i-contextLines):min(len(ops), i+contextLines+1)], "+-") {
				inHunk = false
				continue
			}
			line = DocDiffLine{Kind: "context", OldLine: old, NewLine: next, Text: a[old-1]}
		}
		if !inHunk {
			hunk++
			inHunk = true
		}
		if d.Total >= offset && d.Total-offset < limit {
			if len(d.Hunks) == 0 || d.Hunks[len(d.Hunks)-1].Index != hunk {
				d.Hunks = append(d.Hunks, DocDiffHunk{Index: hunk})
			}
			last := &d.Hunks[len(d.Hunks)-1]
			last.Lines = append(last.Lines, line)
		}
		d.Total++
	}
	d.bounds(limit, offset)
}

type lineEdits []byte

func (e *lineEdits) emit(op byte, count int) {
	for range count {
		*e = append(*e, op)
	}
}

func (e *lineEdits) compare(ctx context.Context, a, b []string) error {
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		*e = append(*e, ' ')
		a, b = a[1:], b[1:]
	}
	tail := 0
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		tail++
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a) == 0 || len(b) == 0 {
		e.emit('-', len(a))
		e.emit('+', len(b))
	} else if !e.orderedMatches(a, b) {
		x, y, err := editMidpoint(ctx, a, b)
		if err != nil {
			return err
		}
		if err := e.compare(ctx, a[:x], b[:y]); err != nil {
			return err
		}
		if err := e.compare(ctx, a[x:], b[y:]); err != nil {
			return err
		}
	}
	e.emit(' ', tail)
	return nil
}

// A rewrite can leave just a few lines unchanged. If all common lines occur
// once and in the same order, their alignment is optimal without any search.
func (e *lineEdits) orderedMatches(a, b []string) bool {
	position := make(map[string]int, len(a))
	for i, line := range a {
		if _, exists := position[line]; exists {
			i = -1
		}
		position[line] = i
	}
	start := len(*e)
	old, next := 0, 0
	for j, line := range b {
		i, found := position[line]
		if !found {
			continue
		}
		if i < old {
			*e = (*e)[:start]
			return false
		}
		e.emit('-', i-old)
		e.emit('+', j-next)
		*e = append(*e, ' ')
		old, next = i+1, j+1
	}
	e.emit('-', len(a)-old)
	e.emit('+', len(b)-next)
	return true
}

// Myers' bidirectional search keeps only the furthest x on each diagonal
// k = x-y. The two frontiers meet on a shortest edit path. Splitting there
// avoids keeping a quadratic trace for backtracking.
func editMidpoint(ctx context.Context, a, b []string) (int, int, error) {
	n, m := len(a), len(b)
	half := (n + m + 1) / 2
	base := half + 1
	front := [2][]int{make([]int, 2*half+3), make([]int, 2*half+3)}
	for d := 0; d <= half; d++ {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		for reverse, v := range front {
			// The other direction is one edit behind during the forward pass.
			other := d - 1 + reverse
			// A path cannot delete more than n or insert more than m lines.
			for k := max(-d, d-2*m); k <= min(d, 2*n-d); k += 2 {
				i := base + k
				x := v[i-1] + 1
				if k == -d || k != d && v[i-1] < v[i+1] {
					x = v[i+1]
				}
				y := x - k
				for x < n && y < m {
					if reverse == 0 && a[x] != b[y] || reverse == 1 && a[n-1-x] != b[m-1-y] {
						break
					}
					x++
					y++
				}
				v[i] = x
				opposite := n - m - k
				if opposite < max(-other, other-2*m) || opposite > min(other, 2*n-other) || (opposite-other)%2 != 0 {
					continue
				}
				if x+front[1-reverse][base+opposite] >= n {
					if reverse == 1 {
						return n - x, m - y, nil
					}
					return x, y, nil
				}
			}
		}
	}
	panic("no path between document bodies")
}
