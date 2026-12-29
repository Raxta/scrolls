package markdown

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"scrolls/internal/domain"
)

type LinkKind string

const (
	LinkMarkdown   LinkKind = "markdown_link"
	LinkImage      LinkKind = "markdown_image"
	LinkExternal   LinkKind = "external"
	LinkScrolls    LinkKind = "scrolls"
	LinkArtifact   LinkKind = "artifact"
	LinkShortID    LinkKind = "short_id"
	LinkInlinePath LinkKind = "inline_path"
	LinkPath       LinkKind = "workspace_path"
	LinkFragment   LinkKind = "fragment"
)

// LinkOccurrence describes one use, before alias lookup. Raw includes markup.
// Target retains the original destination. NormalizedPath and Fragment are
// decoded once. Line and Column count from 1 in the Markdown body, in runes.
// WorklogIndex counts from 0 and is -1 outside a structured entry.
type LinkOccurrence struct {
	Raw          string
	Kind         LinkKind
	Section      string
	WorklogIndex int
	Line         int
	Column       int
	Target       string
	ScrollsAddress
	NormalizedPath string
	Fragment       string
	External       bool
	Reason         string
}

type linkScanner struct {
	document
	sourcePath   string
	section      string
	worklogIndex int
	links        []LinkOccurrence
	lastOffset   int
}

// ExtractLinks parses a description or a complete ticket body, including Worklog.
// It does not resolve candidates against a project or access the file system.
func ExtractLinks(md, sourcePath string) []LinkOccurrence {
	s := linkScanner{document: parseDocument(md), sourcePath: sourcePath, section: "body", worklogIndex: -1}
	ast.Walk(s.root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.(type) {
		case *ast.Heading, *ast.Paragraph, *ast.TextBlock:
			s.scanBlock(n)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return s.links
}

func (s *linkScanner) scanBlock(block ast.Node) {
	lines := block.Lines()
	child := block.FirstChild()
	consumed := 0
	for i := 0; i < lines.Len(); i++ {
		line := lines.At(i)
		num := s.lineNumber(line.Start)
		start := s.lineStarts[num-1]
		rawLine := string(s.source[start:line.Stop])
		if h, ok := block.(*ast.Heading); ok {
			if h.Level == 2 && strings.EqualFold(strings.TrimSpace(string(line.Value(s.source))), "Worklog") {
				s.section = "worklog"
				continue
			}
			if s.section == "worklog" && h.Level == 3 && worklogEntryHeaderRe.MatchString(strings.TrimSpace(rawLine)) {
				s.worklogIndex++
				continue
			}
		}
		if isIndentedCode(rawLine) || isCommand(strings.TrimSpace(string(line.Value(s.source)))) {
			continue
		}
		pos := max(line.Start, consumed)
		// Only scan gaps between top-level tokens. A label, destination or
		// inline command must never yield a second, local mention.
		for child != nil {
			attr, ok := child.AttributeString("span")
			if !ok {
				child = child.NextSibling()
				continue
			}
			span := attr.(text.Segment)
			if span.Start >= line.Stop {
				break
			}
			if span.Start >= pos {
				s.scanText(pos, span.Start)
				switch n := child.(type) {
				case *ast.Link:
					s.add(span.Start, span.Stop, LinkMarkdown, string(n.Destination))
				case *ast.Image:
					s.add(span.Start, span.Stop, LinkImage, string(n.Destination))
				case *ast.CodeSpan:
					value := strings.TrimSpace(strings.Trim(string(span.Value(s.source)), "`"))
					if isInlineTarget(value) {
						s.add(span.Start, span.Stop, LinkInlinePath, value)
					}
				}
			}
			consumed = span.Stop
			pos = max(pos, consumed)
			child = child.NextSibling()
		}
		if pos < line.Stop {
			s.scanText(pos, line.Stop)
		}
	}
}

// Outside code blocks, recognize prompts, executable invocations and common
// shell commands only at the beginning of a line or an inline code span.
var commandStart = regexp.MustCompile(
	`^(?:[$#%>]\s|PS [^>]*>\s*|[\w.-]+@[\w.-]+[^$#]*[$#]\s|` +
		`(?:[\w.-]+=\S+\s+)*(?:(?:\.[/\\]\S+|[\w.-]+\.(?:sh|ps1|bat|cmd)|` +
		`sudo|env|sh|bash|zsh|cmd|powershell|pwsh|cd|ls|dir|cat|type|less|head|tail|echo|printf|cp|mv|rm|mkdir|touch|` +
		`find|rg|grep|sed|awk|curl|wget|git|go|make|docker|npm|npx|node|python[0-9.]*|pip|cargo|flutter|dart|scrolls|` +
		`(?i:Get-Content|Get-ChildItem|Set-Location|Invoke-WebRequest))\s+|[\w.-]+\s+--?[\w-]))`)

func isIndentedCode(line string) bool {
	return strings.HasPrefix(line, "    ") || strings.HasPrefix(strings.TrimLeft(line, " "), "\t")
}

func isCommand(s string) bool {
	return commandStart.MatchString(s)
}

const (
	uriToken      = `[a-zA-Z][a-zA-Z0-9+.-]*://[^\s<>"'\x60]+`
	artifactToken = `\[artifact:art_[a-zA-Z0-9_-]+\]`
	pathToken     = `(?:docs[/\\]|\.{1,2}[/\\])[^\s<>"'\x60\[\]|]+`
	idToken       = `[A-Z][A-Z0-9]*-[0-9]+`
	fragmentToken = `#[\p{L}\p{N}_%-]+`
	worklogFile   = `(?:[\p{L}\p{N}_.%-]+[/\\])+[\p{L}\p{N}_.%/-]+|[\p{L}\p{N}_-]+(?:\.\p{L}[\p{L}\p{N}]*)+`
)

var (
	bareLink       = regexp.MustCompile(strings.Join([]string{uriToken, artifactToken, pathToken, idToken, fragmentToken}, "|"))
	worklogLink    = regexp.MustCompile(strings.Join([]string{uriToken, artifactToken, pathToken, worklogFile, idToken, fragmentToken}, "|"))
	shortID        = regexp.MustCompile("^" + idToken + "$")
	hexColor       = regexp.MustCompile(`(?i)^#(?:[a-f0-9]{3,4}|[a-f0-9]{6}|[a-f0-9]{8})$`)
	inlineFragment = regexp.MustCompile("^" + fragmentToken + "$")

	// A bare identifier with a dot is also common in code and event names.
	// Avoid OS-specific MIME tables when distinguishing the two.
	fileSuffix = regexp.MustCompile(`(?i)\.(?:md|markdown|txt|rst|log|csv|tsv|jsonl?|ya?ml|toml|ini|xml|sql|db|sqlite3?|html?|css|` +
		`png|jpe?g|gif|webp|svg|pdf|docx?|xlsx?|pptx?|mp[34]|wav|webm|zip|tar|gz|bz2|xz|7z|zst|` +
		`go|mod|sum|py|sh|bash|ps1|bat|cmd|exe|bin|js|[mc]js|jsx|tsx?|vue|rs|java|c|cpp|h|cs|rb|php|dart|kt|swift|diff|patch)$`)
	fileHint    = regexp.MustCompile(`\.[\p{L}][\p{L}\p{N}]*$`)
	dottedName  = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*(?:\.[\p{L}_][\p{L}\p{N}_]*)+$`)
	pathPattern = regexp.MustCompile(`[<>{}*|]|\.\.\.|(?:\]|\\[dsw])\+`)
	mcpMethod   = regexp.MustCompile(`^(?:(?:tools|resources|resources/templates|prompts)/list|tools/call|` +
		`resources/(?:read|subscribe|unsubscribe)|prompts/get|notifications/[\w/]+)$`)
	mediaType  = regexp.MustCompile(`^(?:application|audio|font|image|message|model|multipart|text|video)/[\w.+-]+$`)
	modulePath = regexp.MustCompile(`^(?:[a-z0-9-]+\.)+[a-z]{2,}/[\w/-]+(?:\.v\d+)?$`)
	platform   = regexp.MustCompile(`^(?:windows|linux|darwin)/(?:amd64|arm64|386)$`)
	assignment = regexp.MustCompile(`^[\w.-]+\s*=`)
	envPath    = regexp.MustCompile(`^(?:~[/\\]|\$|%[A-Za-z_]\w*%)`)
	hostPort   = regexp.MustCompile(`^(?:[a-zA-Z0-9][\w.-]*|\[[0-9a-fA-F:]+\]):[0-9]+[/?#]`)
	drivePath  = regexp.MustCompile(`^[a-zA-Z]:[/\\]`)
	editorPos  = regexp.MustCompile(`:[0-9]+(?::[0-9]+)?$`)
	fraction   = regexp.MustCompile(`^\d+/\d+$`)
)

// IsLocalCodePath recognizes local drive paths and editor positions in code.
// Validate the path without the position so an encoded escape stays invalid.
func IsLocalCodePath(s string) bool {
	name := editorPos.ReplaceAllString(s, "")
	if drivePath.MatchString(name) {
		name = name[2:]
	}
	if name == s {
		return false
	}
	_, _, err := NormalizeLinkPath(name, "")
	return err == nil
}

func isInlineExample(s string) bool {
	if isCommand(s) || strings.ContainsAny(s, "\r\n") {
		return true
	}
	if strings.HasPrefix(s, "#") {
		return !inlineFragment.MatchString(s) || hexColor.MatchString(s)
	}
	if strings.Contains(s, "://") {
		return !isPathHint(s)
	}
	return strings.Contains(s, ": ") || assignment.MatchString(s) || envPath.MatchString(s) || hostPort.MatchString(s)
}

func isInlineTarget(s string) bool {
	return !isInlineExample(s) && (strings.HasPrefix(s, "#") || shortID.MatchString(s) || isPathHint(s) || editorPos.MatchString(s))
}

// Only inferred paths need disambiguation. Markdown destinations and explicit
// URIs must reach classification even when they contain invalid path syntax.
func isPathHint(s string) bool {
	if scheme, _, ok := strings.Cut(s, "://"); ok {
		return strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "scrolls")
	}
	address, _, _ := strings.Cut(s, "#")
	if pathPattern.MatchString(address) {
		return false
	}
	if !strings.ContainsAny(address, `/\`) {
		return isFileNameHint(address)
	}
	if strings.Contains(address, " /") || strings.Contains(address, "/ ") {
		return false
	}
	// A file under image/ or text/ can also match the syntax of a MIME type.
	if fileSuffix.MatchString(address) {
		return true
	}
	switch address {
	case "/", `\`, `\n`, `\r`, `\t`:
		return false
	}
	// Extensionless HTTP routes look like root-relative files.
	if strings.HasPrefix(address, "/") {
		return strings.HasPrefix(address, "//") || strings.HasPrefix(address, "/docs/") || strings.Contains(address, ".")
	}
	return !mcpMethod.MatchString(address) && !mediaType.MatchString(address) &&
		!modulePath.MatchString(address) && !platform.MatchString(address) && !fraction.MatchString(address)
}

func isFileNameHint(name string) bool {
	if name == "Node.js" || strings.ContainsAny(name, "[]") {
		return false
	}
	if rest, ok := strings.CutPrefix(name, "."); ok {
		// Distinguish dotfiles from suffix examples such as .md and .json.gz.
		first, _, _ := strings.Cut(rest, ".")
		return fileHint.MatchString(name) && !fileSuffix.MatchString("."+first)
	}
	return fileSuffix.MatchString(name) || fileHint.MatchString(name) && !dottedName.MatchString(name)
}

func wordChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune(`_-/\`, r)
}

func (s *linkScanner) scanText(start, stop int) {
	value := string(s.source[start:stop])
	pattern := bareLink
	if s.section == "worklog" {
		pattern = worklogLink
	}
	for _, loc := range pattern.FindAllStringIndex(value, -1) {
		prev, _ := utf8.DecodeLastRuneInString(value[:loc[0]])
		if wordChar(prev) {
			continue
		}
		raw := value[loc[0]:loc[1]]
		kind, target := LinkPath, raw
		switch {
		case strings.HasPrefix(raw, "[artifact:"):
			kind, target = LinkArtifact, raw[len("[artifact:"):len(raw)-1]
		case shortID.MatchString(raw):
			after := value[loc[1]:]
			next, _ := utf8.DecodeRuneInString(after)
			afterDot, _ := utf8.DecodeRuneInString(strings.TrimPrefix(after, "."))
			if wordChar(next) || (next == '.' && wordChar(afterDot)) {
				continue
			}
			kind = LinkShortID
		case raw[0] == '#':
			if hexColor.MatchString(raw) {
				continue
			}
			kind = LinkFragment
		default:
			// Trimming punctuation first would turn the Go pattern ./... into a directory.
			if strings.Contains(raw, "/...") && !isPathHint(raw) {
				continue
			}
			raw = strings.TrimRight(raw, ".,;:!?»”")
			if extra := strings.Count(raw, ")") - strings.Count(raw, "("); extra > 0 {
				raw = raw[:max(len(raw)-extra, len(strings.TrimRight(raw, ")")))]
			}
			target = raw
			if !isPathHint(target) {
				continue
			}
		}
		offset := start + loc[0]
		// The file name next to an explicit artifact ID is its display label.
		if kind == LinkPath && !strings.Contains(raw, "://") && len(s.links) > 0 {
			last := s.links[len(s.links)-1]
			if last.Kind == LinkArtifact && strings.Trim(string(s.source[s.lastOffset+len(last.Raw):offset]), " \t") == "" {
				continue
			}
		}
		s.add(offset, offset+len(raw), kind, target)
	}
}

func (s *linkScanner) add(start, end int, kind LinkKind, target string) {
	line := s.lineNumber(start)
	column := 1
	from := s.lineStarts[line-1]
	if n := len(s.links); n > 0 && s.links[n-1].Line == line {
		from, column = s.lastOffset, s.links[n-1].Column
	}
	s.lastOffset = start
	link := LinkOccurrence{
		Raw: string(s.source[start:end]), Kind: kind, Target: target,
		Section: s.section, WorklogIndex: s.worklogIndex,
		Line: line, Column: column + utf8.RuneCount(s.source[from:start]),
	}
	if err := link.classify(s.sourcePath); err != nil {
		link.Reason = "invalid_path"
	}
	s.links = append(s.links, link)
}

// ParseLink handles one destination outside a Markdown document, using the same
// path and fragment rules as the scanner.
func ParseLink(raw string, kind LinkKind, sourcePath string) LinkOccurrence {
	if kind == "" {
		kind = LinkMarkdown
	}
	target := raw
	if strings.HasPrefix(raw, "[artifact:") && strings.HasSuffix(raw, "]") {
		target = raw[1 : len(raw)-1]
		kind = LinkArtifact
	}
	link := LinkOccurrence{Raw: raw, Target: target, Kind: kind, WorklogIndex: -1}
	if err := link.classify(sourcePath); err != nil {
		link.Reason = "invalid_path"
	}
	// A direct inline_path query supplies the contents of a code span.
	// Apply the same exclusions as the scanner before any workspace lookup.
	if link.Kind == LinkInlinePath && link.Type == "" && isInlineExample(target) {
		link.Reason = "unresolved_hint"
	}
	return link
}

func (l *LinkOccurrence) classify(sourcePath string) error {
	address, anchor, _ := strings.Cut(l.Target, "#")
	lower := strings.ToLower(address)
	artifactID := strings.TrimPrefix(address, "artifact:")
	var err error
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
		l.External = true
		if l.Kind == LinkPath || l.Kind == LinkInlinePath {
			l.Kind = LinkExternal
		}
		return nil
	case strings.HasPrefix(lower, "scrolls://"):
		if l.Kind == LinkPath || l.Kind == LinkInlinePath {
			l.Kind = LinkScrolls
		}
		l.ScrollsAddress, err = ParseScrollsURI(address)
		if err != nil {
			return err
		}
	case strings.Count(address, ":") == 2:
		uid, parseErr := domain.ParseEntityUID(address)
		if parseErr != nil {
			return parseErr
		}
		l.Project, l.Type, l.LocalID = uid.Project, uid.Type, uid.LocalID
	case strings.HasPrefix(artifactID, "art_") && domain.ValidateArtifactID(artifactID) == nil:
		l.Type, l.LocalID = domain.EntityTypeArtifact, artifactID
	case shortID.MatchString(address):
		if l.Kind == LinkInlinePath {
			l.Kind = LinkShortID
		}
		l.LocalID = address
		switch {
		case strings.HasPrefix(address, "ADR-"):
			l.Type = domain.EntityTypeADR
		case strings.HasPrefix(address, "EPIC-"):
			l.Type = domain.EntityTypeEpic
		default:
			l.Type = domain.EntityTypeTicket
		}
	default:
		if l.Kind.fromWorkspaceRoot(l.Target) {
			sourcePath = ""
		}
		l.NormalizedPath, l.Fragment, err = NormalizeLinkPath(l.Target, sourcePath)
		return err
	}
	l.Fragment, err = decodeLinkPart(anchor)
	return err
}
