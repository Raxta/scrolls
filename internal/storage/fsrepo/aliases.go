package fsrepo

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

const aliasesVersion = 1

type Alias struct {
	ScopeSource    string `yaml:"scope_source"`
	NormalizedPath string `yaml:"normalized_path"`
	Raw            string `yaml:"raw"`
	Kind           string `yaml:"kind"`
	RegisteredBy   string `yaml:"registered_by"`
	Target         string `yaml:"target"`
}

type AliasRegistry struct {
	Version  int     `yaml:"version"`
	Aliases  []Alias `yaml:"aliases"`
	Views    []View  `yaml:"views,omitempty"`
	Revision string  `yaml:"-"`
}

func aliasPath(projectID string) (string, error) {
	if err := domain.ValidateProjectSlug(projectID); err != nil {
		return "", err
	}
	return path.Join(DirProjects, projectID, "aliases.yaml"), nil
}

// ReadAliases leaves old projects untouched. A missing file has no revision.
func (r *Repository) ReadAliases(projectID string) (*AliasRegistry, []byte, error) {
	rel, err := aliasPath(projectID)
	if err != nil {
		return nil, nil, err
	}
	data, err := r.ReadFile(rel)
	if code, _ := domain.ErrorCodeOf(err); code == domain.ErrCodeNotFound {
		return &AliasRegistry{Version: aliasesVersion, Aliases: []Alias{}}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	registry, err := ParseAliases(data)
	return registry, data, err
}

func ParseAliases(data []byte) (*AliasRegistry, error) {
	if data == nil {
		return &AliasRegistry{Version: aliasesVersion, Aliases: []Alias{}}, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var registry AliasRegistry
	if err := dec.Decode(&registry); err != nil {
		return nil, domain.NewValidationError("aliases", "invalid_yaml", err.Error())
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, domain.NewValidationError("aliases", "invalid_yaml", "expected a single YAML document")
	}
	if registry.Version != aliasesVersion || registry.Aliases == nil {
		return nil, domain.NewValidationError("aliases", "invalid_registry", "expected a version 1 alias list")
	}
	if err := validateAliases(registry.Aliases, false); err != nil {
		return nil, err
	}
	if err := validateViews(registry.Views); err != nil {
		return nil, err
	}
	registry.Revision = markdown.ComputeRevision(data)
	return &registry, nil
}

// CommitAliases restores the exact previous file (or its absence) if the
// archive audit append fails. Never overwrite a third version on rollback.
func (r *Repository) CommitAliases(project string, before, after []byte, commit func() error) error {
	rel, err := aliasPath(project)
	if err != nil {
		return err
	}
	files := []replacement{{rel, before, after}}
	if err := r.install(files, true); err != nil {
		return err
	}
	if err := commit(); err != nil {
		return errors.Join(err, r.install(files, false))
	}
	return nil
}

// WriteAliases validates the complete registry before replacing the previous file.
// The caller owns the project lock and checks the expected revision.
func (r *Repository) WriteAliases(projectID string, registry *AliasRegistry) (string, string, error) {
	rel, err := aliasPath(projectID)
	if err != nil {
		return "", "", err
	}
	data, err := MarshalAliases(registry)
	if err != nil {
		return "", "", err
	}
	if err := r.WriteFileAtomic(rel, data); err != nil {
		return "", "", err
	}
	registry.Version = aliasesVersion
	registry.Revision = markdown.ComputeRevision(data)
	return registry.Revision, rel, nil
}

// MarshalAliases checks a proposed registry and computes the exact bytes for a preview or write.
func MarshalAliases(registry *AliasRegistry) ([]byte, error) {
	if registry == nil || (registry.Version != 0 && registry.Version != aliasesVersion) {
		return nil, domain.NewValidationError("aliases", "invalid_registry", "expected a version 1 registry")
	}
	canonical := AliasRegistry{Version: aliasesVersion, Aliases: slices.Clone(registry.Aliases), Views: slices.Clone(registry.Views)}
	if err := validateViews(canonical.Views); err != nil {
		return nil, err
	}
	slices.SortFunc(canonical.Views, func(a, b View) int { return cmp.Compare(a.ViewID, b.ViewID) })
	if err := validateAliases(canonical.Aliases, true); err != nil {
		return nil, err
	}
	slices.SortFunc(canonical.Aliases, func(a, b Alias) int {
		return cmp.Or(cmp.Compare(a.ScopeSource, b.ScopeSource), cmp.Compare(a.NormalizedPath, b.NormalizedPath))
	})
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(canonical); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func validateAliases(entries []Alias, fillKeys bool) error {
	type key struct{ scope, address string }
	seen := make(map[key]bool, len(entries))
	addresses := make(map[string]bool, len(entries))
	for i := range entries {
		a := &entries[i]
		for _, s := range []string{a.ScopeSource, a.Kind, a.RegisteredBy, a.Raw} {
			if s == "" || strings.TrimSpace(s) != s || !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
				return domain.NewValidationError("aliases", "invalid_metadata", "alias metadata must contain non-empty single-line values")
			}
		}
		normalized, err := NormalizeAliasAddress(a.Raw)
		if err != nil {
			return err
		}
		if fillKeys && a.NormalizedPath == "" {
			a.NormalizedPath = normalized
		}
		if a.NormalizedPath != normalized {
			return domain.NewValidationError("normalized_path", "invalid_path", "alias key does not match the original address")
		}
		k := key{a.ScopeSource, normalized}
		if seen[k] {
			return domain.NewValidationError("aliases", "alias_conflict", "duplicate alias key")
		}
		seen[k] = true
		addresses[normalized] = true
	}
	for _, a := range entries {
		if addresses[a.Target] {
			return domain.NewValidationError("target", "alias_chain", "an alias cannot target another alias")
		}
		if uid, err := domain.ParseEntityUID(a.Target); err == nil && uid.Type != domain.EntityTypeProject {
			continue
		}
		if uri, err := markdown.ParseScrollsURI(a.Target); err != nil || uri.ViewID == "" || strings.Contains(a.Target, "%") {
			return domain.NewValidationError("target", "invalid_target", "expected an entity UID or a canonical view URI")
		}
	}
	return nil
}

// NormalizeAliasAddress uses the UID as the key for canonical entity URIs.
// Thus a redirect cannot form a chain by switching between UID and URI syntax.
func NormalizeAliasAddress(raw string) (string, error) {
	if strings.HasPrefix(raw, "scrolls://") {
		addr, err := markdown.ParseScrollsURI(raw)
		if err != nil {
			return "", err
		}
		if addr.ViewID != "" {
			return "scrolls://projects/" + addr.Project + "/views/" + addr.ViewID, nil
		}
		uid := domain.EntityUID{Project: addr.Project, Type: addr.Type, LocalID: addr.LocalID}
		return uid.String(), nil
	}
	if strings.Contains(raw, ":") {
		if uid, err := domain.ParseEntityUID(raw); err == nil {
			return uid.String(), nil
		}
	}
	if strings.Contains(raw, "#") {
		return "", domain.NewValidationError("raw", "invalid_path", "alias addresses cannot contain fragments")
	}
	normalized, _, err := markdown.NormalizeLinkPath(raw, "")
	return normalized, err
}
