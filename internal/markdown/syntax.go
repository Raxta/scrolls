package markdown

import (
	"sort"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Goldmark retains the destination but drops the delimiters and the label's
// start offset. Record the consumed span while its reader still has both.
type positionedInline struct {
	links parser.InlineParser
	code  parser.InlineParser
}

var labelStarts = parser.NewContextKey()

func (p positionedInline) Trigger() []byte { return []byte{'!', '[', ']', '`'} }

func (p positionedInline) Parse(parent ast.Node, reader text.Reader, pc parser.Context) ast.Node {
	_, pos := reader.Position()
	start := pos.Start
	var node ast.Node
	switch reader.Peek() {
	case '`':
		node = p.code.Parse(parent, reader, pc)
		if _, ok := node.(*ast.CodeSpan); !ok {
			return node
		}
	case ']':
		stack, _ := pc.Get(labelStarts).([]int)
		if len(stack) == 0 {
			return nil
		}
		start = stack[len(stack)-1]
		pc.Set(labelStarts, stack[:len(stack)-1])
		node = p.links.Parse(parent, reader, pc)
		if node == nil {
			return nil
		}
	default:
		node = p.links.Parse(parent, reader, pc)
		if node != nil {
			stack, _ := pc.Get(labelStarts).([]int)
			pc.Set(labelStarts, append(stack, start))
		}
		return node
	}
	_, end := reader.Position()
	node.SetAttributeString("span", text.NewSegment(start, end.Start))
	return node
}

func (p positionedInline) CloseBlock(parent ast.Node, reader text.Reader, pc parser.Context) {
	pc.Set(labelStarts, nil)
	p.links.(parser.CloseBlocker).CloseBlock(parent, reader, pc)
}

// Goldmark omits line information on empty headings. They still consume a
// "section" anchor in the renderer, so retain their source position.
type positionedHeading struct{ parser.BlockParser }

func (p positionedHeading) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	_, pos := reader.Position()
	node, state := p.BlockParser.Open(parent, reader, pc)
	if node != nil {
		node.SetAttributeString("atx", true)
		if node.Lines().Len() == 0 {
			node.Lines().Append(text.NewSegment(pos.Start, pos.Start))
		}
	}
	return node, state
}

var markdownParser = newMarkdownParser()

func newMarkdownParser() parser.Parser {
	var blocks []util.PrioritizedValue
	for _, item := range parser.DefaultBlockParsers() {
		block := item.Value.(parser.BlockParser)
		switch string(block.Trigger()) {
		case "<":
			continue // MarkdownViewer renders raw HTML as text.
		case "#":
			item.Value = positionedHeading{block}
		}
		blocks = append(blocks, item)
	}
	return parser.NewParser(
		parser.WithBlockParsers(blocks...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
		parser.WithInlineParsers(
			util.Prioritized(positionedInline{parser.NewLinkParser(), parser.NewCodeSpanParser()}, 100),
			util.Prioritized(anchorParser{}, 200),
		),
	)
}

type document struct {
	source     []byte
	lineStarts []int
	root       ast.Node
}

func parseDocument(md string) document {
	source := []byte(NormalizeLF(md))
	starts := []int{0}
	for i, c := range source {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return document{source, starts, markdownParser.Parse(text.NewReader(source))}
}

func (d document) lineNumber(offset int) int {
	return sort.SearchInts(d.lineStarts, offset+1)
}
