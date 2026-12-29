package fsrepo

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scrolls/internal/domain"
	"scrolls/internal/markdown"
)

func historyFixture(t *testing.T, project string) (domain.EntityUID, []byte, DocVersionChange) {
	t.Helper()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	doc := &domain.Doc{Project: project, ID: "docs/validation/ext-067/report", Title: "Протокол",
		CreatedAt: now, UpdatedAt: now, Body: "Исходный текст.\n", Status: domain.DocStatusActive}
	raw, err := markdown.FormatDoc(doc)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("type: doc"), []byte("type: doc # preserve this comment"), 1)
	raw = bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
	return doc.UID(), raw, DocVersionChange{Timestamp: now, Action: domain.ActionReplaceDocBody, Actor: "author", RunID: "run", OperationID: "op"}
}

func TestDocVersionsLegacyAndRoundTrip(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, original, change := historyFixture(t, "demo")
	rel, _ := EntityRelPath(uid)
	if err := repo.WriteFileAtomic(rel, original); err != nil {
		t.Fatal(err)
	}
	versions, err := repo.ListDocVersions(uid)
	if err != nil || len(versions) != 1 {
		t.Fatal(versions, err)
	}
	initial := versions[0]
	if initial.Actor != "" || initial.RunID != "" || initial.OperationID != "" || initial.PreviousVersionID != "" || !initial.Timestamp.Equal(change.Timestamp) {
		t.Fatal(initial)
	}
	verify := func(v DocVersion, expected []byte) {
		t.Helper()
		got, raw, err := repo.ReadDocVersion(uid, v.VersionID)
		if err != nil || got != v || !bytes.Equal(raw, expected) || got.Revision != markdown.ComputeRevision(expected) {
			t.Fatalf("read %s: %v %q %v", v.VersionID, got, raw, err)
		}
	}
	verify(initial, original)
	if exists, err := repo.Exists("projects/demo/_versions"); err != nil || exists {
		t.Fatal("legacy read wrote to disk", err)
	}

	edited := append(bytes.Clone(original), "Правка.\n"...)
	first, err := repo.PrepareDocVersion(uid, original, edited, change)
	if err != nil {
		t.Fatal(err)
	}
	if first.HadManifest || *first.Previous != initial || first.Version.DocVersionChange != change {
		t.Fatal(first)
	}
	if _, _, err = repo.ReadDocVersion(uid, first.Version.VersionID); err == nil {
		t.Fatal("a prepared snapshot is not published")
	}
	if err := repo.InstallDocVersion(first, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(first, false); err != nil {
		t.Fatal(err)
	}
	if manifest, err := repo.readDocManifest(uid); err != nil || manifest != nil {
		t.Fatal("undo created history", manifest, err)
	}
	if err := repo.WriteFileAtomic(rel, edited); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repo.InstallDocVersion(first, true); err != nil {
			t.Fatal(err)
		}
	}
	change.OperationID = "return"
	second, err := repo.PrepareDocVersion(uid, edited, original, change)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(rel, original); err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(second, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(first, false); err == nil {
		t.Fatal("stale recovery removed a newer version")
	}
	// Retirement temporarily removes the page. History remains addressable.
	abs, _ := repo.EntityAbsPath(uid)
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	repo, err = New(repo.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	versions, err = repo.ListDocVersions(uid)
	if err != nil || len(versions) != 3 || versions[0] != initial || versions[1].PreviousVersionID != initial.VersionID ||
		versions[2].PreviousVersionID != versions[1].VersionID || versions[2].VersionID == initial.VersionID {
		t.Fatal(versions, err)
	}
	verify(initial, original)
	verify(first.Version, edited)
	verify(second.Version, original)
}

func TestDocVersionsIsolation(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, raw, change := historyFixture(t, "demo")
	other, foreign, _ := historyFixture(t, "other")
	for _, invalid := range []domain.EntityUID{
		{Project: "../escape", Type: domain.EntityTypeDoc, LocalID: uid.LocalID},
		{Project: "demo", Type: domain.EntityTypeTicket, LocalID: "DEMO-001"},
		{Project: "demo", Type: domain.EntityTypeDoc, LocalID: "docs/a/../escape"},
		{Project: "demo", Type: domain.EntityTypeDoc, LocalID: "docs/a\\b"},
		{Project: "demo", Type: domain.EntityTypeDoc, LocalID: "C:/docs/b"},
	} {
		if _, err := repo.PrepareDocVersion(invalid, nil, raw, change); err == nil {
			t.Fatal(invalid)
		}
		if _, err := repo.ListDocVersions(invalid); err == nil {
			t.Fatal(invalid)
		}
	}
	if _, err := repo.PrepareDocVersion(uid, nil, foreign, change); err == nil {
		t.Fatal("accepted a different UID")
	}
	for _, project := range []string{"demo", "other"} {
		id, data, change := historyFixture(t, project)
		change.Action = domain.ActionCreateDoc
		plan, err := repo.PrepareDocVersion(id, nil, data, change)
		if err != nil || plan.Previous != nil {
			t.Fatal(plan, err)
		}
		if err := repo.InstallDocVersion(plan, true); err != nil {
			t.Fatal(err)
		}
	}
	versions, err := repo.ListDocVersions(uid)
	if err != nil || len(versions) != 1 {
		t.Fatal(versions, err)
	}
	for _, id := range []string{versions[0].VersionID, "../../../demo/manifest.json", "C:\\projects", ""} {
		if _, _, err := repo.ReadDocVersion(other, id); err == nil {
			t.Fatal("accepted a foreign or invalid version", id)
		}
	}
	forged := versions[0]
	forged.VersionID = "../../demo"
	if _, err := repo.ReadDocSnapshot(forged); err == nil {
		t.Fatal("accepted an invalid snapshot path")
	}
	// Even a matching hash does not authorize bytes from another project.
	forged.Revision = markdown.ComputeRevision(foreign)
	forged.VersionID, err = forged.computeID()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := forged.snapshotPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(rel, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReadDocSnapshot(forged); err == nil {
		t.Fatal("accepted a snapshot from another project")
	}
}

func TestDocVersionRejectsInternalSymlinks(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, raw, change := historyFixture(t, "demo")
	if err := repo.EnsureProjectDirs(uid.Project); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(repo.ProjectsDir(), "other", DirDocVersions)
	if err := os.MkdirAll(foreign, defaultDirPerm); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo.ProjectsDir(), uid.Project, DirDocVersions)
	if err := os.Symlink(foreign, link); err != nil {
		t.Skipf("os.Symlink not permitted in this environment: %v", err)
	}
	_, writeErr := repo.PrepareDocVersion(uid, nil, raw, change)
	_, readErr := repo.ListDocVersions(uid)
	for _, err := range []error{writeErr, readErr} {
		if issue, ok := domain.AsDomainError(err); !ok || issue.Details["reason"] != "invalid_history_path" {
			t.Fatal("expected rejection of cross-project history symlink", err)
		}
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 0 {
		t.Fatal("changed another project", entries, err)
	}
}

func TestDocVersionManifestAndSnapshotIntegrity(t *testing.T) {
	repo, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, raw, change := historyFixture(t, "demo")
	plan, err := repo.PrepareDocVersion(uid, nil, raw, change)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.PrepareDocVersion(uid, nil, raw, change); err != nil {
		t.Fatal("identical retry", err)
	}
	if err := repo.InstallDocVersion(plan, true); err != nil {
		t.Fatal(err)
	}
	rel, _ := EntityRelPath(uid)
	if err := repo.WriteFileAtomic(rel, raw); err != nil {
		t.Fatal(err)
	}
	updated := append(bytes.Clone(raw), "updated"...)
	next, err := repo.PrepareDocVersion(uid, raw, updated, change)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(next, true); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var reopened DocVersionPlan
	if err := json.Unmarshal(data, &reopened); err != nil {
		t.Fatal(err)
	}
	if err := repo.InstallDocVersion(&reopened, false); err != nil {
		t.Fatal(err)
	}
	history, err := repo.readDocManifest(uid)
	if err != nil || len(history) != 1 || history[0] != plan.Version {
		t.Fatal("undo lost original author", history, err)
	}

	snapshot, err := next.Version.snapshotPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(snapshot, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.PrepareDocVersion(uid, raw, updated, change); err == nil {
		t.Fatal("replaced different bytes under the same version ID")
	}
	if got, err := repo.ReadFile(snapshot); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("overwrote corrupt snapshot", err)
	}
	if err := repo.InstallDocVersion(next, true); err == nil {
		t.Fatal("published a corrupt snapshot")
	}
	snapshot, err = plan.Version.snapshotPath()
	if err != nil {
		t.Fatal(err)
	}
	abs, err := repo.ResolvePath(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.ReadDocVersion(uid, plan.Version.VersionID); err == nil {
		t.Fatal("fell back to the live page for a missing snapshot")
	}
	if err := repo.InstallDocVersion(plan, true); err == nil {
		t.Fatal("recovery confirmed a version without its snapshot")
	}
	if _, err := repo.PrepareDocVersion(uid, raw, updated, change); err == nil {
		t.Fatal("accepted a missing registered snapshot")
	}

	dir, _ := docHistoryDir(uid)
	history[0].Actor = "someone else"
	data, err = json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.WriteFileAtomic(path.Join(dir, "manifest.json"), data); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ListDocVersions(uid); err == nil || !strings.Contains(err.Error(), history[0].VersionID) {
		t.Fatal("metadata tampering was not reported", err)
	}
	var reported string
	err = repo.CheckDocVersions(t.Context(), uid.Project, func(_ string, versionID, _ string, _ error) {
		reported = versionID
	})
	if err != nil || reported != history[0].VersionID {
		t.Fatal("wrong version in validation report", reported, err)
	}
}
