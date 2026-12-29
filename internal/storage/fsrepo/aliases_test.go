package fsrepo

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"scrolls/internal/domain"
)

func aliasEntry(raw, target string) Alias {
	return Alias{ScopeSource: "*", Raw: raw, Kind: "path", RegisteredBy: "import", Target: target}
}

func TestAliasesCanonicalOrderAndRevision(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.EnsureProjectDirs("demo"); err != nil {
		t.Fatal(err)
	}
	registry, data, err := repo.ReadAliases("demo")
	if err != nil || len(registry.Aliases) != 0 || registry.Revision != "" || data != nil {
		t.Fatalf("missing registry: %+v, %v", registry, err)
	}
	filename := filepath.Join(repo.ProjectsDir(), "demo", "aliases.yaml")
	if _, err := os.Stat(filename); !os.IsNotExist(err) {
		t.Fatalf("read should not create a registry: %v", err)
	}
	registry.Aliases = []Alias{
		aliasEntry(`Docs\.\Отчёт%20A.json.gz`, "other:artifact:art_file-1"),
		aliasEntry("tickets/old.md", "demo:ticket:D-001"),
		aliasEntry("api.md", "demo:doc:docs/api"),
		aliasEntry("ADR-005", "demo:adr:ADR-001"),
		aliasEntry("epic.md", "demo:epic:EPIC-003"),
		aliasEntry("api.md", "scrolls://projects/other/views/api-list"),
	}
	registry.Aliases[0].ScopeSource = "z"
	registry.Aliases[5].ScopeSource = "legacy"
	rev, rel, err := repo.WriteAliases("demo", registry)
	if err != nil || rel != "projects/demo/aliases.yaml" || registry.Revision != rev {
		t.Fatalf("write: %s %s %v", rev, rel, err)
	}
	got, raw, err := repo.ReadAliases("demo")
	if err != nil {
		t.Fatal(err)
	}
	if rev != fmt.Sprintf("%x", sha256.Sum256(raw)) || got.Revision != rev || bytes.ContainsRune(raw, '\r') {
		t.Fatalf("bad revision or line endings: %s\n%s", rev, raw)
	}
	const prefix = "version: 1\naliases:\n  - scope_source: '*'\n    normalized_path: ADR-005\n    raw: ADR-005\n    kind: path\n    registered_by: import\n    target: demo:adr:ADR-001\n"
	if !strings.HasPrefix(string(raw), prefix) || len(got.Aliases) != 6 || got.Aliases[5].NormalizedPath != "Docs/Отчёт A.json.gz" || got.Aliases[5].Raw != registry.Aliases[0].Raw {
		t.Fatalf("unexpected registry:\n%s", raw)
	}
	slices.Reverse(registry.Aliases)
	rev2, _, err := repo.WriteAliases("demo", registry)
	if err != nil || rev2 != rev {
		t.Fatalf("reverse order: %s != %s, %v", rev2, rev, err)
	}
	data, err = os.ReadFile(filename)
	if err != nil || !bytes.Equal(data, raw) {
		t.Fatalf("bytes changed: %s\n%v", data, err)
	}
}

func TestAliasesRejectBadEntriesBeforeWrite(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	valid := aliasEntry("a.md", "p:doc:docs/a")
	rev, _, err := repo.WriteAliases("p", &AliasRegistry{Aliases: []Alias{valid}})
	if err != nil {
		t.Fatal(err)
	}
	cases := [][]Alias{
		{valid, aliasEntry("./a.md", "p:doc:docs/b")},
		{valid, aliasEntry("p:doc:docs/a", "p:doc:docs/b")},
		{valid, aliasEntry("scrolls://projects/p/docs/a", "p:doc:docs/b")},
		{aliasEntry("p:doc:docs/a", "p:doc:docs/b"), aliasEntry("p:doc:docs/b", "p:doc:docs/a")},
		{aliasEntry("p:doc:docs/a", "p:doc:docs/a")},
		{aliasEntry("%2e%2e/x", "p:doc:docs/b")},
		{aliasEntry("a#frag", "p:doc:docs/b")},
	}
	for _, target := range []string{"", " ", "a.md", "ADR-001", "p:project:p", "p:unknown:x", "p:artifact:bad", "scrolls://projects/p/docs/a", "scrolls://projects/p/views/", "scrolls://projects/p/views/..", "scrolls://projects/p/views/a/b", "scrolls://projects/p/views/v#f"} {
		cases = append(cases, []Alias{aliasEntry("b", target)})
	}
	for _, field := range []string{"scope", "kind", "registered_by", "key"} {
		a := valid
		switch field {
		case "scope":
			a.ScopeSource = ""
		case "kind":
			a.Kind = ""
		case "registered_by":
			a.RegisteredBy = "\n"
		case "key":
			a.NormalizedPath = "mismatch"
		}
		cases = append(cases, []Alias{a})
	}
	for _, entries := range cases {
		_, _, err := repo.WriteAliases("p", &AliasRegistry{Aliases: entries})
		if code, _ := domain.ErrorCodeOf(err); code != domain.ErrCodeValidationError {
			t.Errorf("expected validation error for %+v, got %v", entries, err)
		}
	}
	got, _, err := repo.ReadAliases("p")
	if err != nil || got.Revision != rev {
		t.Fatalf("failed validation changed registry: %+v, %v", got, err)
	}
	if _, _, err := repo.ReadAliases("../p"); err == nil {
		t.Fatal("accepted invalid project")
	}
}

func TestReadAliasesStrictYAML(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "version: 2\naliases: []", "version: 1\naliases: []\nextra: true", "version: 1\naliases: []\n---\nother: 1", "version: 1\naliases: [{}]"} {
		if err := repo.WriteFileAtomic("projects/p/aliases.yaml", []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := repo.ReadAliases("p"); err == nil {
			t.Errorf("accepted invalid registry: %s", raw)
		}
	}
}
