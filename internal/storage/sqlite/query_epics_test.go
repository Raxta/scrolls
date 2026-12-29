package sqlite

import (
	"reflect"
	"testing"

	"scrolls/internal/domain"
	"scrolls/internal/storage/fsrepo"
)

func TestEpicIndexMembershipAndValidation(t *testing.T) {
	ctx := t.Context()
	idx, repo := graphFixture(t, "alpha", "beta")
	epic := domain.Epic{ID: "EPIC-001", Project: "alpha", Title: "First", Status: domain.EpicStatusPlanned, CreatedAt: graphTime, UpdatedAt: graphTime}
	second := epic
	second.ID = "EPIC-002"
	foreign := epic
	foreign.Project = "beta"
	for _, e := range []*domain.Epic{&epic, &second, &foreign} {
		if _, _, err := repo.WriteEpic(e); err != nil {
			t.Fatal(err)
		}
	}
	member := graphTicket("alpha", "ALPHA-001")
	member.EpicID = &epic.ID
	member.Body = second.ID
	other := graphTicket("beta", "BETA-001")
	other.EpicID = &foreign.ID
	mention := graphTicket("alpha", "ALPHA-002")
	mention.Body = epic.ID
	for _, ticket := range []*domain.Ticket{member, other, mention} {
		if _, _, err := repo.WriteTicket(ticket); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := idx.SyncOnStartup(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(e domain.Epic, want ...string) *EpicContext {
		t.Helper()
		got, err := idx.db.GetEpicContext(ctx, EpicContextOptions{ProjectID: e.Project, EpicID: e.ID})
		if err != nil {
			t.Fatal(err)
		}
		if got.Epic.Total != len(want) || got.Tickets.Total != len(want) {
			t.Fatalf("unexpected members: %+v", got)
		}
		for i, uid := range want {
			if got.Tickets.Items[i].UID != uid {
				t.Fatalf("unexpected members: %+v", got.Tickets)
			}
		}
		return got
	}
	read(epic, member.UID().String())
	read(second)
	read(foreign, other.UID().String())
	graphReport(t, idx, "alpha", true)

	member.EpicID = &second.ID
	_, path, err := repo.WriteTicket(member)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ReindexFile(ctx, path); err != nil {
		t.Fatal(err)
	}
	read(epic)
	before := read(second, member.UID().String())
	checkRebuild(t, idx)
	if got := read(second, member.UID().String()); !reflect.DeepEqual(got, before) {
		t.Fatalf("context changed on rebuild: %+v", got)
	}

	// A redirect can resolve a textual address, but cannot assign a ticket.
	missing := "EPIC-099"
	member.EpicID = &missing
	if _, _, err := repo.WriteTicket(member); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.WriteAliases("alpha", &fsrepo.AliasRegistry{Aliases: []fsrepo.Alias{
		graphAlias("*", "alpha:epic:"+missing, second.UID().String()),
	}}); err != nil {
		t.Fatal(err)
	}
	epic.DependsOn = []string{second.ID, second.ID, foreign.UID().String()}
	epic.RelatedDocs = []string{"docs/missing"}
	epic.RelatedADRs = []string{"ADR-099"}
	second.DependsOn = []string{epic.ID}
	for _, e := range []*domain.Epic{&epic, &second} {
		if _, _, err := repo.WriteEpic(e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := idx.FullReindex(ctx); err != nil {
		t.Fatal(err)
	}
	read(second)
	graphReport(t, idx, "beta", true)
	issues := graphReport(t, idx, "alpha", false).Issues
	got := make(map[string]bool)
	for _, issue := range issues {
		got[issue.LinkType+"/"+issue.Code] = true
	}
	for _, want := range []string{"belongs_to_epic/missing_target", "depends_on/duplicate_dependency", "depends_on/invalid_path", "/dependency_cycle", "related_doc/missing_target", "related_adr/missing_target"} {
		if !got[want] {
			t.Fatalf("missing %s: %+v", want, issues)
		}
	}
}
