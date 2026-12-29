package domain

import (
	"encoding/json"
	"testing"
)

func TestParseEntityUIDValid(t *testing.T) {
	cases := []struct {
		raw     string
		project string
		typ     EntityType
		localID string
	}{
		{
			raw:     "scrolls:project:scrolls",
			project: "scrolls",
			typ:     EntityTypeProject,
			localID: "scrolls",
		},
		{
			raw:     "payments-core:ticket:PAY-042",
			project: "payments-core",
			typ:     EntityTypeTicket,
			localID: "PAY-042",
		},
		{
			raw:     "scrolls:epic:EPIC-001",
			project: "scrolls",
			typ:     EntityTypeEpic,
			localID: "EPIC-001",
		},
		{
			raw:     "payments-core:artifact:art_aB-9_c",
			project: "payments-core",
			typ:     EntityTypeArtifact,
			localID: "art_aB-9_c",
		},
		{
			raw:     "scrolls:adr:ADR-001",
			project: "scrolls",
			typ:     EntityTypeADR,
			localID: "ADR-001",
		},
		{
			raw:     "scrolls:doc:docs/architecture",
			project: "scrolls",
			typ:     EntityTypeDoc,
			localID: "docs/architecture",
		},
		{
			raw:     "scrolls:doc:docs/a/b",
			project: "scrolls",
			typ:     EntityTypeDoc,
			localID: "docs/a/b",
		},
		{
			raw:     "scrolls:doc:docs/api/v1/contract_spec-2",
			project: "scrolls",
			typ:     EntityTypeDoc,
			localID: "docs/api/v1/contract_spec-2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			uid, err := ParseEntityUID(tc.raw)
			if err != nil {
				t.Fatalf("ParseEntityUID(%q) unexpected error: %v", tc.raw, err)
			}
			if uid.Project != tc.project || uid.Type != tc.typ || uid.LocalID != tc.localID {
				t.Fatalf("got %+v, want project=%q type=%q localID=%q", uid, tc.project, tc.typ, tc.localID)
			}
			if uid.String() != tc.raw {
				t.Errorf("String() = %q, want %q", uid.String(), tc.raw)
			}

			text, err := uid.MarshalText()
			if err != nil {
				t.Fatalf("MarshalText failed: %v", err)
			}
			var decoded EntityUID
			if err := decoded.UnmarshalText(text); err != nil {
				t.Fatalf("UnmarshalText failed: %v", err)
			}
			if decoded != uid {
				t.Errorf("UnmarshalText got %+v, want %+v", decoded, uid)
			}
		})
	}
}

func TestParseEntityUIDInvalid(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		" scrolls:ticket:SCROLLS-001",
		"scrolls:ticket:SCROLLS-001 ",
		"scrolls",
		"scrolls:ticket",
		"Scrolls:ticket:SCROLLS-001",
		"scrolls-:ticket:SCROLLS-001",
		"-scrolls:ticket:SCROLLS-001",
		"scrolls--core:ticket:SCROLLS-001",
		"scrolls:unknown:SCROLLS-001",
		"scrolls:project:other-project",
		"scrolls:ticket:scrolls-001",
		"scrolls:ticket:SCROLLS-abc",
		"scrolls:ticket:SCROLLS-001:extra",
		"scrolls:epic:",
		"scrolls:epic:EPIC-",
		"scrolls:epic:epic-1",
		"scrolls:epic:SCROLLS-001",
		"scrolls:epic:ADR-001",
		"scrolls:epic:EPIC-1a",
		"scrolls:epic:EPIC-1.md",
		"scrolls:adr:EPIC-001",
		"scrolls:artifact:art_",
		"scrolls:artifact:ART_file",
		"scrolls:artifact:art_a/b",
		"scrolls:artifact:art_file.png",
		"scrolls:adr:ADR-abc",
		"scrolls:adr:SCROLLS-001",
		"scrolls:doc:architecture",
		"scrolls:doc:docs/",
		"scrolls:doc:docs/a/b.md",
		"scrolls:doc:docs/a//b",
		"scrolls:doc:docs/a/",
		"scrolls:doc:docs/../secret",
		"scrolls:doc:docs/./a",
		"scrolls:doc:docs/a\\b",
		"scrolls:doc:docs/UpperCase",
	}

	for _, raw := range invalid {
		t.Run(raw, func(t *testing.T) {
			_, err := ParseEntityUID(raw)
			if err == nil {
				t.Fatalf("ParseEntityUID(%q) expected error, got nil", raw)
			}
			code, ok := ErrorCodeOf(err)
			if !ok || code != ErrCodeValidationError {
				t.Fatalf("ParseEntityUID(%q) error code = (%q, %v), want VALIDATION_ERROR", raw, code, ok)
			}
		})
	}
}

func TestEpicUIDIndependentOfTicketPrefix(t *testing.T) {
	// Older projects could already use EPIC as a ticket prefix.
	ticket, err := ParseEntityUID("demo:ticket:EPIC-001")
	if err != nil {
		t.Fatal(err)
	}
	epic, err := ParseEntityUID("demo:epic:EPIC-001")
	if err != nil || ticket == epic || ticket.Type != EntityTypeTicket || epic.Type != EntityTypeEpic {
		t.Fatalf("ticket = %v, epic = %v, err = %v", ticket, epic, err)
	}
}

func TestEntityUIDHelpers(t *testing.T) {
	p := Project{ID: "scrolls", Prefix: "SCROLLS", Status: ProjectStatusActive}
	if p.UID().String() != "scrolls:project:scrolls" {
		t.Errorf("Project.UID() = %q", p.UID().String())
	}

	tk := Ticket{ID: "SCROLLS-002", Project: "scrolls", Status: TicketStatusReady}
	if tk.UID().String() != "scrolls:ticket:SCROLLS-002" {
		t.Errorf("Ticket.UID() = %q", tk.UID().String())
	}

	epic := Epic{ID: "EPIC-1", Project: "scrolls"}
	uid, err := NewEntityUID(epic.Project, EntityTypeEpic, epic.ID)
	if err != nil || uid != epic.UID() || uid.String() != "scrolls:epic:EPIC-1" {
		t.Fatalf("epic UID = %v, %v", uid, err)
	}
	art := ArtifactMeta{ProjectID: "scrolls", ArtifactID: "art_aB-9_c", TicketUID: tk.UID().String()}
	uid, err = NewEntityUID(art.ProjectID, EntityTypeArtifact, art.ArtifactID)
	if err != nil || uid != art.UID() || uid.String() != "scrolls:artifact:art_aB-9_c" {
		t.Fatalf("artifact UID = %v, %v", uid, err)
	}
	if art.CanonicalEntityUID() != tk.UID().String() {
		t.Errorf("artifact owner = %q", art.CanonicalEntityUID())
	}

	adr := ADR{ID: "ADR-002", Project: "scrolls", Status: ADRStatusAccepted}
	if adr.UID().String() != "scrolls:adr:ADR-002" {
		t.Errorf("ADR.UID() = %q", adr.UID().String())
	}

	doc := Doc{ID: "docs/a/b", Project: "scrolls", Status: DocStatusActive}
	if doc.UID().String() != "scrolls:doc:docs/a/b" {
		t.Errorf("Doc.UID() = %q", doc.UID().String())
	}

	if err := ValidateProjectPrefix("SCROLLS"); err != nil {
		t.Errorf("ValidateProjectPrefix(SCROLLS) unexpected error: %v", err)
	}
	if err := ValidateProjectPrefix("scrolls"); err == nil {
		t.Errorf("ValidateProjectPrefix(scrolls) expected error")
	}

	if err := ValidateArtifactID("art_20261225_9a1f"); err != nil {
		t.Errorf("ValidateArtifactID unexpected error: %v", err)
	}
	if err := ValidateArtifactID("bad_id"); err == nil {
		t.Errorf("ValidateArtifactID(bad_id) expected error")
	}
}

func TestEpicLinksAndOptionalFields(t *testing.T) {
	for kind, name := range map[LinkType]string{LinkTypeBelongsToEpic: "belongs_to_epic", LinkTypeRelatedDoc: "related_doc"} {
		if !kind.IsValid() || string(kind) != name {
			t.Errorf("invalid link type %q, want %q", kind, name)
		}
	}
	path, id := "docs/original.md", "EPIC-001"
	for _, tc := range []struct {
		entity           any
		wantPath, wantID bool
	}{
		{Ticket{}, false, false}, {ADR{}, false, false}, {Doc{}, false, false}, {Epic{}, false, false},
		{Ticket{SourcePath: &path, EpicID: &id}, true, true}, {ADR{SourcePath: &path}, true, false},
		{Doc{SourcePath: &path}, true, false}, {Epic{SourcePath: &path}, true, false},
	} {
		raw, err := json.Marshal(tc.entity)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if value, ok := fields["source_path"]; ok != tc.wantPath || ok && value != path {
			t.Errorf("%T source_path = %v, present = %t", tc.entity, value, ok)
		}
		if value, ok := fields["epic_id"]; ok != tc.wantID || ok && value != id {
			t.Errorf("%T epic_id = %v, present = %t", tc.entity, value, ok)
		}
	}
}
