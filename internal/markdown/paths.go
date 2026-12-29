package markdown

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"scrolls/internal/domain"
)

// NormalizeSourcePath validates a repository file name and preserves literal
// percent signs in the base directory across round trips.
func NormalizeSourcePath(source *string) (*string, error) {
	if source == nil {
		return nil, nil
	}
	s := strings.ReplaceAll(*source, `\`, "/")
	if strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") || path.Base(s) == "." || path.Base(s) == ".." {
		return nil, invalidPath("source_path")
	}
	cleaned, err := repositoryPath(s, "source_path")
	if err != nil {
		return nil, err
	}
	return &cleaned, nil
}

func invalidPath(field string) error {
	return domain.NewValidationError(field, "invalid_path", "expected a path within the source repository")
}

// Historical workspace paths start at the root. Explicit relative paths and
// inline schema references use the source directory, like Markdown links.
func (kind LinkKind) fromWorkspaceRoot(raw string) bool {
	if kind != LinkPath && kind != LinkInlinePath {
		return false
	}
	address, anchor, _ := strings.Cut(raw, "#")
	name := strings.ReplaceAll(address, `\`, "/")
	relative := strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")
	schema := kind == LinkInlinePath && !strings.Contains(name, "/") && strings.HasSuffix(strings.ToLower(name), ".json") && anchor != ""
	return name != "" && !relative && !schema
}

// InvalidPathHint distinguishes an unknown source directory from a confirmed
// escape. Never suggest changing the base of an absolute or malformed path.
func InvalidPathHint(kind LinkKind, raw, sourcePath, uid, revision string) string {
	workspace := kind.fromWorkspaceRoot(raw)
	if workspace {
		sourcePath = ""
	}
	address, _, rooted, err := linkPath(raw, sourcePath)
	if err != nil || strings.Contains(address, ":") || !outsideRoot(path.Clean(address)) {
		return ""
	}
	if rooted || workspace || strings.Contains(uid, ":project:") {
		return fmt.Sprintf("%s: path leaves the repository root.", uid)
	}
	if sourcePath != "" {
		return fmt.Sprintf("%s: path leaves the repository root from source_path %q.", uid, sourcePath)
	}
	return fmt.Sprintf("Missing source_path for %s. Verify the original file path. Use import_batch.bindings with this uid, source_path and expected_revision %s. Refresh the revision with get_entity before writing.", uid, revision)
}

func outsideRoot(cleaned string) bool {
	return cleaned == ".." || strings.HasPrefix(cleaned, "../")
}

func repositoryPath(s, field string) (string, error) {
	// Keep the path relative while cleaning. Cleaning "/../x" would hide an escape.
	cleaned := path.Clean(s)
	if strings.TrimSpace(cleaned) == "" || cleaned == "." || outsideRoot(cleaned) ||
		strings.Contains(s, ":") || !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", invalidPath(field)
	}
	return cleaned, nil
}

// NormalizeLinkPath resolves a raw link against a repository-relative source file.
// A leading slash selects the repository root. A fragment alone selects the
// current page, even if the page has no known source path.
func NormalizeLinkPath(raw, sourcePath string) (normalized, fragment string, err error) {
	if sourcePath != "" {
		base, err := NormalizeSourcePath(&sourcePath)
		if err != nil {
			return "", "", err
		}
		sourcePath = *base
	}
	address, fragment, _, err := linkPath(raw, sourcePath)
	if err != nil || address == "" {
		return address, fragment, err
	}
	normalized, err = repositoryPath(address, "path")
	return normalized, fragment, err
}

func linkPath(raw, sourcePath string) (address, fragment string, rooted bool, err error) {
	address, anchor, hasAnchor := strings.Cut(raw, "#")
	fragment, err = decodeLinkPart(anchor)
	if err != nil {
		return "", "", false, err
	}
	if address == "" && hasAnchor {
		return sourcePath, fragment, false, nil
	}
	address, err = decodeLinkPart(address)
	if err != nil {
		return "", "", false, err
	}
	address = strings.ReplaceAll(address, `\`, "/")
	if strings.HasPrefix(address, "//") || strings.TrimSpace(address) == "" {
		return "", "", false, invalidPath("path")
	}
	if rest, ok := strings.CutPrefix(address, "/"); ok {
		if rest == "" {
			return "", fragment, true, invalidPath("path")
		}
		return rest, fragment, true, nil
	}
	if sourcePath != "" {
		address = path.Dir(sourcePath) + "/" + address
	}
	return address, fragment, false, nil
}

func decodeLinkPart(s string) (string, error) {
	decoded, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(decoded) || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return "", invalidPath("path")
	}
	return decoded, nil
}

const scrollsPrefix = "scrolls://projects/"

var viewIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// ScrollsAddress identifies either an entity or a collection view.
type ScrollsAddress struct {
	Project string
	Type    domain.EntityType
	LocalID string
	ViewID  string
}

// ParseScrollsURI validates a resource address without its fragment.
func ParseScrollsURI(raw string) (ScrollsAddress, error) {
	if !strings.HasPrefix(raw, scrollsPrefix) {
		return ScrollsAddress{}, invalidPath("uri")
	}
	rest, err := decodeLinkPart(raw[len(scrollsPrefix):])
	if err != nil {
		return ScrollsAddress{}, err
	}
	project, resource, hasResource := strings.Cut(rest, "/")
	if err := domain.ValidateProjectSlug(project); err != nil {
		return ScrollsAddress{}, err
	}
	collection, id, _ := strings.Cut(resource, "/")
	var typ domain.EntityType
	switch collection {
	case "":
		if hasResource {
			return ScrollsAddress{}, invalidPath("uri")
		}
		typ, id = domain.EntityTypeProject, project
	case "tickets":
		typ = domain.EntityTypeTicket
	case "adr":
		typ = domain.EntityTypeADR
	case "docs":
		typ = domain.EntityTypeDoc
		if !strings.HasPrefix(id, "docs/") {
			id = "docs/" + id
		}
	case "epics":
		typ = domain.EntityTypeEpic
	case "artifacts":
		typ = domain.EntityTypeArtifact
	case "views":
		if !viewIDPattern.MatchString(id) {
			return ScrollsAddress{}, invalidPath("uri")
		}
		return ScrollsAddress{Project: project, ViewID: id}, nil
	default:
		return ScrollsAddress{}, invalidPath("uri")
	}
	if _, err := domain.NewEntityUID(project, typ, id); err != nil {
		return ScrollsAddress{}, err
	}
	return ScrollsAddress{Project: project, Type: typ, LocalID: id}, nil
}
