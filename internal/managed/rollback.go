package managed

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"scrolls/internal/release"
	"scrolls/internal/storage/datalock"
)

func (c Current) verifiedSnapshot(ctx context.Context, id string) (Snapshot, error) {
	if !controlKeyPattern.MatchString(id) {
		return Snapshot{}, errors.New("missing or invalid snapshot ID")
	}
	dir := filepath.Join(c.Root, "backups", id)
	for _, path := range []string{filepath.Dir(dir), dir, filepath.Join(dir, "data")} {
		if err := ensurePrivateDir(path, false); err != nil {
			return Snapshot{}, err
		}
	}
	path := filepath.Join(dir, "manifest.json")
	var s Snapshot
	if readRecord(path, &s) != nil || !matchesRecord(path, s) || s.Schema != 1 || s.SnapshotID != id ||
		!s.Verified || s.CreatedAt.IsZero() || s.CreatedAt.Location() != time.UTC || !validProfile(s.Profile) ||
		s.Profile.ProfileID != c.Profile.ProfileID || s.Profile.DataIdentity == "" ||
		s.Installation.ProfileID != c.Profile.ProfileID || s.Installation.InstallID != c.Installation.InstallID ||
		s.Installation.Platform != c.Installation.Platform || s.Installation.DataFormat != c.Installation.DataFormat ||
		!revisionPattern.MatchString(s.Installation.Revision) || !tagPattern.MatchString(s.Installation.Tag) {
		return Snapshot{}, errors.New("expected a verified, compatible snapshot from this installation")
	}
	if err := verifyProgram(filepath.Join(dir, executableName()), s.Installation.BinarySHA256); err != nil {
		return Snapshot{}, err
	}
	if err := verifyTree(ctx, filepath.Join(dir, "data"), s.Inventory, false); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

// A sibling of the application tree is valid even for an older binary
// that only accepts the default directory or a separate portable store.
func restoreDir(root, id string) string {
	return filepath.Join(filepath.Dir(root), "scrolls-restore-"+id)
}

type RollbackPlan struct {
	Instance Instance
	Snapshot Snapshot
	DataDir  string
	Backup   string
}

// Rollback requires the installation lock. Repeating a completed rollback
// must not discard writes made since that rollback.
func (c Current) Rollback(ctx context.Context, id string, confirm func(RollbackPlan) bool, report func(string)) error {
	i := c.Installation
	if id == "" {
		id = i.RestoredSnapshot
		if id == "" {
			id = i.PreviousSnapshot
		}
	}
	s, err := c.verifiedSnapshot(ctx, id)
	if err != nil {
		return err
	}
	target := s.Installation
	if id == i.RestoredSnapshot {
		if target.Tag != i.Tag || target.Revision != i.Revision || target.BinarySHA256 != i.BinarySHA256 {
			return errors.New("snapshot no longer matches the restored release")
		}
		if _, err := c.verifiedSnapshot(ctx, i.PreservedSnapshot); err != nil {
			return fmt.Errorf("check the preserved snapshot: %w", err)
		}
		report("Already restored " + id + ". Later writes were saved in " + filepath.Join(c.Root, "backups", i.PreservedSnapshot))
		return nil
	}
	order, err := release.CompareTags(target.Tag, i.Tag)
	if err != nil || order >= 0 {
		return errors.New("select a snapshot of an older version")
	}
	// The current installation is authoritative for ownership. Do not
	// adopt arbitrary files or a version supplied only by the backup.
	for name, hash := range target.Files {
		if strings.HasPrefix(name, "versions/") && i.Retained[name] != hash {
			return errors.New("snapshot does not match a retained release")
		}
	}
	target.Retained = retainedFiles(i, target)
	previous := Current{Root: c.Root, Installation: target, Profile: c.Profile}
	if err := verifyVersion(previous); err != nil {
		return fmt.Errorf("check the retained release: %w", err)
	}
	if err := checkVersion(ctx, previous.binary(), target.Tag, target.Revision); err != nil {
		return err
	}
	m, instance, err := c.beginMaintenance(ctx, "rollback", report)
	if err != nil {
		return err
	}
	data := restoreDir(c.Root, m.op.ID)
	if confirm == nil || !confirm(RollbackPlan{instance, s, data, m.backup()}) {
		return errors.New("rollback canceled")
	}
	// A user can spend an arbitrary time at the prompt.
	again, err := c.verifiedSnapshot(ctx, id)
	if err != nil || !reflect.DeepEqual(again, s) {
		return errors.New("snapshot changed before rollback")
	}
	free, err := availableBytes(filepath.Dir(data))
	if err != nil {
		return err
	}
	if err := c.checkRollbackSpace(ctx, s.Inventory, free); err != nil {
		return err
	}
	if err := makePrivateDir(data); err != nil {
		return err
	}
	p := c.Profile
	p.DataDir = data
	p.DataIdentity, err = DataIdentity(data)
	if err != nil {
		return err
	}
	target.RestoredSnapshot, target.PreservedSnapshot = id, m.op.Snapshots[0]
	m.op.Snapshots = append(m.op.Snapshots, id)
	m.op.CandidateID = p.DataIdentity
	m.op.Target = installPlan{target, p}
	return m.execute(ctx, func() error { return m.applyRollback(ctx, s) })
}

func (c Current) checkRollbackSpace(ctx context.Context, snapshot Inventory, free uint64) error {
	// Reserve both the trial and the restored copy in addition to the
	// pre-rollback backup. Reindex or concurrent writes can still grow.
	for _, f := range snapshot.Files {
		if uint64(f.Size) > free/2 {
			return errors.New("insufficient space for the restored data")
		}
		free -= 2 * uint64(f.Size)
	}
	return checkSpace(ctx, c.Profile.DataDir, c.binary(), free)
}

func (m *maintenance) applyRollback(ctx context.Context, snapshot Snapshot) error {
	old, target := m.selected(m.op.Old), m.selected(m.op.Target)
	restored, err := datalock.Acquire(target.Profile.DataDir)
	if err != nil {
		return err
	}
	m.restored = restored
	if err := verifyVersion(target); err != nil {
		return err
	}
	if err := m.save("backup"); err != nil {
		return err
	}
	m.report("Saving later writes with the current version")
	// Never test an older executable with the newer store, even on a copy.
	saved, lock, err := old.prepareSnapshot(ctx, old.binary(), old.Installation.BinarySHA256, m.op.Snapshots[0])
	if err != nil {
		return err
	}
	m.lock = lock
	m.report("Saved later writes in " + m.backup())
	source := filepath.Join(m.root, "backups", snapshot.SnapshotID, "data")
	canonical := snapshot.canonical()
	dir := target.Profile.DataDir
	m.report("Rebuilding the restored index")
	if err := validSelection(m.root, target.Profile, Options{}); err != nil {
		return err
	}
	result := restoredCopy{dir: dir}
	if _, err := rehearse(ctx, source, target.binary(), target.Installation.BinarySHA256, canonical, true, &result); err != nil {
		return err
	}
	if err := verifyTree(ctx, old.Profile.DataDir, saved.Inventory, false); err != nil {
		return err
	}
	if err := verifyTree(ctx, dir, canonical, true); err != nil {
		return err
	}
	return m.switchPair(ctx, restored, result.beforeStart, result.afterStart)
}
