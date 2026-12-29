package markdown

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

type Heading struct {
	Level int
	Title string
	Slug  string
	Line  int
}

type SectionBody struct {
	Title string
	Level int
	Line  int
	Body  string
}

// SectionBodies keeps the direct text of each rendered heading separate
// from its children. An explicit anchor can shadow a slug but not its text.
func SectionBodies(md string) []SectionBody {
	doc := parseDocument(md)
	var sections []SectionBody
	start := 0
	finish := func(end int) {
		if len(sections) > 0 {
			sections[len(sections)-1].Body = strings.TrimSpace(string(doc.source[start:end]))
		}
	}
	ast.Walk(doc.root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		h, ok := n.(*ast.Heading)
		if !entering || !ok || h.Lines().Len() == 0 {
			return ast.WalkContinue, nil
		}
		line := doc.lineNumber(h.Lines().At(0).Start)
		finish(doc.lineStarts[line-1])
		title := headingTitle(string(h.Lines().Value(doc.source)))
		sections = append(sections, SectionBody{Title: title, Level: h.Level, Line: line})
		next := line - 1 + h.Lines().Len()
		if _, atx := h.AttributeString("atx"); !atx {
			next++ // Exclude the Setext underline.
		}
		start = len(doc.source)
		if next < len(doc.lineStarts) {
			start = doc.lineStarts[next]
		}
		return ast.WalkSkipChildren, nil
	})
	finish(len(doc.source))
	return sections
}

// Keep inline cleanup and slug generation in sync with web/src/utils/entity.ts.
var headingMarkup = []*regexp.Regexp{
	regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`),
	regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`),
	regexp.MustCompile("`([^`]+)`"),
	regexp.MustCompile(`\*\*(.*?)\*\*`),
	regexp.MustCompile(`__(.*?)__`),
	regexp.MustCompile(`\*(.*?)\*`),
	regexp.MustCompile(`_(.*?)_`),
	regexp.MustCompile(`~~(.*?)~~`),
}

func headingTitle(raw string) string {
	for _, pattern := range headingMarkup {
		raw = pattern.ReplaceAllString(raw, "$1")
	}
	return strings.TrimSpace(raw)
}

var headingDashes = regexp.MustCompile(`-+`)

func headingSlug(title string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r), r == '-':
			return unicode.ToLower(r)
		case unicode.IsSpace(r), r == '\uFEFF':
			return ' '
		default:
			return -1
		}
	}, title)
	if slug := strings.TrimSpace(cleaned); slug != "" {
		return headingDashes.ReplaceAllString(strings.ReplaceAll(slug, " ", "-"), "-")
	}
	return "section"
}

// Match the same limited syntax as web/src/utils/markdown.ts. The inline parser
// leaves escaped markup, code spans and code blocks to Goldmark.
var explicitAnchor = regexp.MustCompile(`(?i)^<a[ \t]+(?:id|name)[ \t]*=[ \t]*(?:"([\pL\pM\pN_.:-]+)"|'([\pL\pM\pN_.:-]+)')[ \t]*>(?:</a>)?`)

type anchorParser struct{}

func (anchorParser) Trigger() []byte { return []byte{'<'} }

func (anchorParser) Parse(_ ast.Node, reader text.Reader, _ parser.Context) ast.Node {
	line, pos := reader.PeekLine()
	match := explicitAnchor.FindSubmatch(line)
	if match == nil {
		return nil
	}
	node := ast.NewRawHTML()
	span := text.NewSegment(pos.Start, pos.Start+len(match[0]))
	node.Segments.Append(span)
	node.SetAttributeString("span", span)
	node.SetAttributeString("anchor", string(match[1])+string(match[2]))
	reader.Advance(len(match[0]))
	return node
}

// ExtractHeadings returns rendered headings and explicit targets (level zero).
func ExtractHeadings(md string) []Heading {
	doc := parseDocument(md)
	counts := make(map[string]int)
	anchors := make(map[string]bool)
	var headings []Heading
	ast.Walk(doc.root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.(type) {
		case *ast.Link, *ast.Image:
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if value, ok := n.AttributeString("anchor"); ok {
				id := value.(string)
				if !anchors[id] && counts[id] == 0 {
					anchors[id] = true
					start := n.(*ast.RawHTML).Segments.At(0).Start
					headings = append(headings, Heading{Slug: id, Line: doc.lineNumber(start)})
				}
			}
		}
		h, ok := n.(*ast.Heading)
		if ok && h.Lines().Len() > 0 {
			title := headingTitle(string(h.Lines().Value(doc.source)))
			base := headingSlug(title)
			slug := base
			for counts[slug] > 0 {
				slug = base + "-" + strconv.Itoa(counts[base])
				counts[base]++
			}
			counts[slug] = 1
			if anchors[slug] {
				return ast.WalkContinue, nil
			}
			headings = append(headings, Heading{
				Level: h.Level, Title: title, Slug: slug, Line: doc.lineNumber(h.Lines().At(0).Start),
			})
		}
		return ast.WalkContinue, nil
	})
	return headings
}
