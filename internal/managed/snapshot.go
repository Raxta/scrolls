package managed

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"scrolls/internal/storage/datalock"
	"scrolls/internal/storage/fsrepo"
)

type Snapshot struct {
	Schema       int          `json:"schema"`
	SnapshotID   string       `json:"snapshot_id"`
	CreatedAt    time.Time    `json:"created_at"`
	Installation Installation `json:"installation"`
	Profile      Profile      `json:"profile"`
	Inventory
	Verified bool `json:"verified"`
}

// PrepareSnapshot requires the installation lock, user approval and an
// authenticated candidate. It never switches versions. On success the
// caller owns the data lock until maintenance ends. After an error the
// caller can restart the original server under the installation lock.
func (c Current) PrepareSnapshot(ctx context.Context, candidate, candidateSHA256 string) (Snapshot, *datalock.Lock, error) {
	return c.prepareSnapshot(ctx, candidate, candidateSHA256, rand.Text())
}

func (c Current) prepareSnapshot(ctx context.Context, candidate, candidateSHA256, id string) (Snapshot, *datalock.Lock, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, nil, err
	}
	if !filepath.IsAbs(candidate) {
		return Snapshot{}, nil, errors.New("expected an absolute candidate path")
	}
	if err := verifyProgram(candidate, candidateSHA256); err != nil {
		return Snapshot{}, nil, err
	}
	instance, err := c.Inspect(ctx)
	if err != nil {
		return Snapshot{}, nil, err
	}
	if instance.State != "running" && instance.State != "stopped" {
		return Snapshot{}, nil, errors.New("server is changing state")
	}
	dir := filepath.Join(c.Root, "backups")
	if err := ensurePrivateDir(dir, true); err != nil {
		return Snapshot{}, nil, err
	}
	backup := filepath.Join(dir, id)
	if err := makePrivateDir(backup); err != nil {
		return Snapshot{}, nil, err
	}
	if instance.State == "running" {
		// A live estimate checks metadata and read access. Repeat it under
		// the writer lock because accepted operations may still add files.
		if err := c.preflight(ctx, dir); err != nil {
			return Snapshot{}, nil, err
		}
		if err := ctx.Err(); err != nil {
			return Snapshot{}, nil, err
		}
		stop, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := c.Stop(stop)
		cancel()
		if err != nil {
			return Snapshot{}, nil, err
		}
		// Stop also succeeds for an already absent process. An unexpected
		// exit between inspection and shutdown must not pass this check.
		stopped, err := c.Inspect(ctx)
		if err != nil || stopped.State != "stopped" {
			return Snapshot{}, nil, errors.New("cannot confirm a clean shutdown")
		}
	}
	lock, err := datalock.Acquire(c.Profile.DataDir)
	if err != nil {
		return Snapshot{}, nil, err
	}
	snapshot, err := c.createSnapshot(ctx, backup, candidate, candidateSHA256)
	if err != nil {
		return Snapshot{}, nil, errors.Join(err, lock.Close())
	}
	return snapshot, lock, nil
}

func (c Current) preflight(ctx context.Context, dir string) error {
	if err := validSelection(c.Root, c.Profile, Options{}); err != nil {
		return err
	}
	free, err := availableBytes(dir)
	if err != nil {
		return err
	}
	return checkSpace(ctx, c.Profile.DataDir, c.binary(), free)
}

func (c Current) createSnapshot(ctx context.Context, backup, candidate, candidateSHA256 string) (Snapshot, error) {
	if err := c.preflight(ctx, backup); err != nil {
		return Snapshot{}, err
	}
	if err := ensurePrivateDir(backup, false); err != nil {
		return Snapshot{}, err
	}
	old := filepath.Join(backup, executableName())
	if err := copyFile(c.binary(), old, c.Installation.BinarySHA256, 0700); err != nil {
		return Snapshot{}, err
	}
	data := filepath.Join(backup, "data")
	if err := makePrivateDir(data); err != nil {
		return Snapshot{}, err
	}
	saved, err := inventory(ctx, c.Profile.DataDir, data, false)
	if err != nil {
		return Snapshot{}, err
	}
	if err := verifyTree(ctx, data, saved, false); err != nil {
		return Snapshot{}, err
	}

	canonical := saved.canonical()
	baseline, err := rehearse(ctx, data, old, c.Installation.BinarySHA256, canonical, false, nil)
	if err != nil {
		return Snapshot{}, fmt.Errorf("previous version restore failed: %w", err)
	}
	trial, err := rehearse(ctx, data, candidate, candidateSHA256, canonical, true, nil)
	if err != nil {
		return Snapshot{}, fmt.Errorf("candidate restore failed: %w", err)
	}
	if trial != baseline {
		return Snapshot{}, errors.New("candidate returned different store totals")
	}
	if err := verifyTree(ctx, c.Profile.DataDir, saved, false); err != nil {
		return Snapshot{}, err
	}
	if err := verifyTree(ctx, data, saved, false); err != nil {
		return Snapshot{}, err
	}
	if err := verifyProgram(old, c.Installation.BinarySHA256); err != nil {
		return Snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}

	// No manifest means an incomplete snapshot, even after a process crash.
	snapshot := Snapshot{
		Schema: 1, SnapshotID: filepath.Base(backup), CreatedAt: time.Now().UTC(),
		Installation: c.Installation, Profile: c.Profile, Inventory: saved, Verified: true,
	}
	if err := writeRecord(filepath.Join(backup, "manifest.json"), snapshot); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func verifyTree(ctx context.Context, dir string, want Inventory, skipIndex bool) error {
	got, err := inventory(ctx, dir, "", skipIndex)
	if err != nil {
		return err
	}
	if !got.equal(want) {
		return errors.New("data inventory or checksum changed")
	}
	return nil
}

func verifyProgram(path, expected string) error {
	hash, err := fileHash(path, false)
	if err != nil || hash != expected {
		return errors.New("cannot verify maintenance executable")
	}
	return nil
}

var validateResult = regexp.MustCompile(`^OK: validated ([0-9]+ entities, [0-9]+ artifacts, [0-9]+ audit events) \(0 issues\)\r?\n$`)
var reindexResult = regexp.MustCompile(`^Reindex completed in [^:]+: ([0-9]+ entities, [0-9]+ artifacts, [0-9]+ audit events), 0 validation error\(s\)\r?\n$`)

type restoredCopy struct {
	dir         string
	beforeStart Inventory
	afterStart  Inventory
}

func rehearse(ctx context.Context, data, exe, expected string, canonical Inventory, probe bool, destination *restoredCopy) (totals string, err error) {
	// Use separate directories even when the two programs are identical.
	work := filepath.Join(filepath.Dir(filepath.Dir(data)), ".restore-"+rand.Text())
	if err := makePrivateDir(work); err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	copied, err := inventory(ctx, data, work, true)
	if err != nil {
		return "", err
	}
	if !copied.equal(canonical) {
		return "", errors.New("snapshot changed during restore")
	}
	if err := makePrivateDir(filepath.Join(work, fsrepo.DirIndex)); err != nil {
		return "", err
	}
	if err := verifyTree(ctx, work, canonical, true); err != nil {
		return "", err
	}
	if err := verifyProgram(exe, expected); err != nil {
		return "", err
	}
	for _, command := range []string{"validate", "reindex", "validate"} {
		cmd := exec.CommandContext(ctx, exe, command, "--data-dir", work)
		cmd.Dir = work
		cmd.Env = []string{}
		output, err := cmd.Output()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			return "", fmt.Errorf("%s failed on the restored copy", command)
		}
		// Reindex can succeed with validation errors. Compare the totals as
		// well as the exit status. Never forward data or diagnostics to logs.
		format := validateResult
		if command == "reindex" {
			format = reindexResult
		}
		match := format.FindSubmatch(output)
		if match == nil || (totals != "" && string(match[1]) != totals) {
			return "", fmt.Errorf("unexpected %s result on the restored copy", command)
		}
		totals = string(match[1])
	}
	index, err := os.Lstat(filepath.Join(work, fsrepo.DirIndex, "index.db"))
	if err != nil || !index.Mode().IsRegular() || index.Size() == 0 {
		return "", errors.New("missing rebuilt index")
	}
	if err := verifyTree(ctx, work, canonical, true); err != nil {
		return "", err
	}
	// Keep the validated tree and rebuilt SQLite together. The caller
	// holds the destination lock throughout the copy and first launch.
	if destination != nil {
		tree, err := inventory(ctx, work, destination.dir, false)
		if err != nil {
			return "", err
		}
		if err := verifyTree(ctx, destination.dir, tree, false); err != nil {
			return "", err
		}
		destination.beforeStart, destination.afterStart = tree, canonical
	}
	if probe {
		// A fresh store may initialize its counters here. Only the
		// disposable trial copy may change during this process.
		test, cancel := context.WithTimeout(ctx, startupTimeout)
		defer cancel()
		cmd := exec.CommandContext(test, exe, "_trial")
		cmd.Dir, cmd.Env = work, []string{}
		output, err := cmd.Output()
		if err != nil || string(output) != "ready\n" {
			return "", errors.New("candidate failed the isolated readiness, UI or MCP check")
		}
		// A snapshot from before the first start has no repository files.
		// Require the exact initialization performed by this same release
		// on the trial copy. Never relax a populated snapshot's checksums.
		if destination != nil && len(canonical.Files) == 0 && len(canonical.Directories) == 0 {
			destination.afterStart, err = inventory(ctx, work, "", true)
			if err != nil {
				return "", err
			}
		}
	}
	return totals, nil
}
