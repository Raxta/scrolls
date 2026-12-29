package managed

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"

	"scrolls/internal/config"
	"scrolls/internal/release"
	"scrolls/internal/storage/datalock"
)

// The canonical encoding also detects omitted booleans. In particular,
// absence of writes_allowed is never evidence that no writes occurred.
func matchesRecord(path string, value any) bool {
	expected, err := recordBytes(value)
	hash, readErr := fileHash(path, true)
	return err == nil && readErr == nil && hash == fmt.Sprintf("%x", sha256.Sum256(expected))
}

func (m *maintenance) readOperation() error {
	path := filepath.Join(m.root, recoveryRecord)
	var op operation
	if err := readRecord(path, &op); err != nil {
		return errors.New("cannot read private recovery record")
	}
	old, target := op.Old.Installation, op.Target.Installation
	addr, addrErr := net.ResolveTCPAddr("tcp", op.Listen)
	order, tagErr := release.CompareTags(target.Tag, old.Tag)
	validPair := op.Kind == "update" && order > 0 && op.Old.Profile == op.Target.Profile && op.CandidateID != "" &&
		len(op.Snapshots) == 1 && target.PreviousSnapshot == op.Snapshots[0]
	if op.Kind == "rollback" {
		p := op.Old.Profile
		p.DataDir, p.DataIdentity = restoreDir(m.root, op.ID), op.CandidateID
		validPair = order < 0 && op.Target.Profile == p && op.CandidateID != "" && p.DataIdentity != op.Old.Profile.DataIdentity &&
			len(op.Snapshots) == 2 && target.PreservedSnapshot == op.Snapshots[0] && target.RestoredSnapshot == op.Snapshots[1] &&
			controlKeyPattern.MatchString(op.Snapshots[1]) && op.Snapshots[0] != op.Snapshots[1]
	}
	if !matchesRecord(path, op) || !validPair || !controlKeyPattern.MatchString(op.Snapshots[0]) ||
		op.Schema != 1 || !controlKeyPattern.MatchString(op.ID) ||
		!slices.Contains([]string{"prepare", "backup", "switch", "verify", "resume", "complete"}, op.Phase) ||
		op.WasRunning != (len(op.TokenProof) == sha256.Size) ||
		op.WritesAllowed && (!op.WasRunning || op.Phase != "resume" && op.Phase != "complete") ||
		op.Phase == "complete" && !op.Restoring && op.WasRunning != op.WritesAllowed ||
		addrErr != nil || op.Listen == "" || op.WasRunning && addr.Port == 0 || !config.ValidArtifactMB(op.MaxArtifactMB) ||
		tagErr != nil || !revisionPattern.MatchString(old.Revision) || !revisionPattern.MatchString(target.Revision) ||
		old.InstallID != target.InstallID || old.ProfileID != target.ProfileID || !validProfile(op.Old.Profile) {
		return errors.New("inconsistent recovery record")
	}
	m.op = op
	return nil
}

func (m *maintenance) recover(ctx context.Context) (err error) {
	backup := filepath.Join(m.root, "backups")
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w. Keep %q and %q. Check scrolls status, the original MCP environment and data access. Retry scrolls update before starting or changing data", err, filepath.Join(m.root, recoveryRecord), backup)
		}
	}()
	if err := m.readOperation(); err != nil {
		return err
	}
	backup = m.backup()
	if m.op.Kind == "rollback" {
		m.report("Rollback backup location: " + backup)
	}
	forward := !m.op.Restoring && (m.op.WritesAllowed || m.op.Phase == "complete")
	plan := m.op.Old
	if forward {
		plan = m.op.Target
	} else if m.op.Kind == "update" {
		// A crash can happen between the directory rename and the next
		// journal record. The staging identity distinguishes our files
		// from a matching directory that existed before the operation.
		dir := filepath.Dir(m.selected(m.op.Target).binary())
		if id, err := DataIdentity(dir); err == nil && id == m.op.CandidateID {
			plan.Installation.Retained = retainedFiles(m.op.Target.Installation, m.op.Old.Installation)
		}
	}
	c := m.selected(plan)
	if err := verifyVersion(c); err != nil {
		return err
	}
	if forward || m.op.WritesAllowed {
		current, err := Load()
		if err != nil || !reflect.DeepEqual(current, c) {
			return errors.New("cannot verify the selected release after the write boundary")
		}
	}
	if !forward && !m.op.Restoring {
		m.op.Restoring = true
		if err := m.save(m.op.Phase); err != nil {
			return err
		}
	}
	m.report("Recovering " + plan.Installation.Tag)
	active, err := c.childActive()
	if err != nil {
		return err
	}
	if active {
		// A crash can occur after acknowledgment but before journal cleanup.
		instance, err := c.Inspect(ctx)
		loaded, loadErr := Load()
		if err != nil || loadErr != nil || !m.op.WasRunning ||
			instance.State != "running" || instance.Listen != m.op.Listen || instance.MaxArtifactMB != m.op.MaxArtifactMB ||
			CheckReadiness(ctx, instance.Listen) != nil {
			return errors.New("cannot confirm a ready instance or a clean exit")
		}
		if !reflect.DeepEqual(loaded, c) {
			if !m.op.Restoring || !reflect.DeepEqual(loaded, m.selected(m.op.Old)) {
				return errors.New("unexpected running installation")
			}
			if err := replaceRecord(filepath.Join(m.root, installedRecord), c.Installation); err != nil {
				return err
			}
		}
		return m.finish()
	}
	// An error after recording permission to write can require an
	// immediate restart on the restored directory in this same process.
	lock := m.lock
	if forward && m.op.Kind == "rollback" {
		lock = m.restored
	}
	if lock == nil {
		lock, err = datalock.Acquire(c.Profile.DataDir)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	if !forward && !m.op.WritesAllowed && m.op.Phase != "prepare" && m.op.Phase != "backup" && m.op.Phase != "complete" {
		if err := m.verifyOriginal(ctx); err != nil {
			return err
		}
	}
	if err := m.selectVersion(ctx, plan); err != nil {
		return err
	}
	if m.op.WasRunning {
		if err := m.resume(ctx, c, lock, nil); err != nil {
			return err
		}
	}
	return m.finish()
}

func (m *maintenance) verifyOriginal(ctx context.Context) error {
	saved, err := m.selected(m.op.Old).verifiedSnapshot(ctx, m.op.Snapshots[0])
	if err != nil || saved.Profile != m.op.Old.Profile || !reflect.DeepEqual(saved.Installation, m.op.Old.Installation) {
		return errors.New("cannot confirm the pre-maintenance snapshot")
	}
	// The first launch may have rebuilt its disposable index. Never copy
	// an old snapshot over divergent canonical files.
	if err := verifyTree(ctx, saved.Profile.DataDir, saved.canonical(), true); err != nil {
		return fmt.Errorf("data changed. Validate a separate copy of %q before manual recovery: %w", saved.Profile.DataDir, err)
	}
	return nil
}

// Reconcile each complete file independently. Both the old and target
// version directories stay intact across a crash at either rename.
func (m *maintenance) selectVersion(ctx context.Context, plan installPlan) error {
	c := m.selected(plan)
	if err := verifyVersion(c); err != nil {
		return err
	}
	var installed Installation
	var profile Profile
	record := filepath.Join(m.root, installedRecord)
	settings := filepath.Join(m.root, "config", "profile.json")
	if readRecord(record, &installed) != nil || readRecord(settings, &profile) != nil ||
		profile != m.op.Old.Profile && profile != m.op.Target.Profile ||
		!reflect.DeepEqual(installed, plan.Installation) && !reflect.DeepEqual(installed, m.op.Old.Installation) && !reflect.DeepEqual(installed, m.op.Target.Installation) {
		return errors.New("installation no longer matches the operation")
	}
	if busy, err := c.childActive(); err != nil || busy {
		return errors.New("cannot confirm server exit")
	}
	if err := ensurePrivateDir(c.runDir(), false); err == nil {
		if _, err := c.readInstance(); err != nil && !errors.Is(err, os.ErrNotExist) {
			other := m.selected(m.op.Old)
			if c.Installation.Tag == other.Installation.Tag {
				other = m.selected(m.op.Target)
			}
			if _, err := other.readInstance(); err != nil {
				return errors.New("cannot identify the previous process record")
			}
			if err := os.Remove(c.recordPath()); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entry := filepath.Join(m.root, "bin", executableName())
	current, err := fileHash(entry, true)
	if runtime.GOOS == "windows" && errors.Is(err, os.ErrNotExist) && (m.op.Phase == "switch" || m.op.Restoring) {
		if err := copyFile(c.binary(), entry, plan.Installation.BinarySHA256, 0700); err != nil {
			return err
		}
		current, err = fileHash(entry, true)
	}
	if err != nil || current != m.op.Old.Installation.BinarySHA256 && current != m.op.Target.Installation.BinarySHA256 {
		return errors.New("cannot verify the stable executable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if current != plan.Installation.BinarySHA256 {
		src, err := openRegular(c.binary(), true)
		if err != nil {
			return err
		}
		defer src.Close()
		previous := m.selected(m.op.Old)
		if current == m.op.Target.Installation.BinarySHA256 {
			previous = m.selected(m.op.Target)
		}
		if err := publishWith(entry, src, 0700, plan.Installation.BinarySHA256, func(temp, target string) error {
			return m.replaceEntry(temp, target, previous)
		}); err != nil {
			return err
		}
	}
	m.report("Selected the stable executable")
	if profile != plan.Profile {
		if err := replaceRecord(settings, plan.Profile); err != nil {
			return err
		}
		m.report("Selected the data profile")
	}
	if !reflect.DeepEqual(installed, plan.Installation) {
		if err := replaceRecord(record, plan.Installation); err != nil {
			return err
		}
	}
	m.report("Selected the installation record")
	loaded, err := Load()
	if err != nil || !reflect.DeepEqual(loaded, c) {
		return errors.New("cannot verify the selected installation")
	}
	return checkVersion(ctx, entry, plan.Installation.Tag, plan.Installation.Revision)
}
