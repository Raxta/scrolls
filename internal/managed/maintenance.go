package managed

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
)

const recoveryRecord = "state/recovery.json"

type operation struct {
	Schema        int         `json:"schema"`
	ID            string      `json:"operation_id"`
	Kind          string      `json:"kind"`
	Phase         string      `json:"phase"`
	Old           installPlan `json:"old"`
	Target        installPlan `json:"target"`
	Snapshots     []string    `json:"snapshot_ids"`
	Listen        string      `json:"listen"`
	MaxArtifactMB int         `json:"max_artifact_mb"`
	WasRunning    bool        `json:"was_running"`
	WritesAllowed bool        `json:"writes_allowed"`
	Restoring     bool        `json:"restoring"`
	TokenProof    []byte      `json:"token_proof,omitempty"`
	CandidateID   string      `json:"candidate_directory_id"`
}

type maintenance struct {
	root     string
	op       operation
	report   func(string)
	lock     *datalock.Lock
	restored *datalock.Lock
}

func checkMaintenance(root string) error {
	if _, err := os.Lstat(filepath.Join(root, recoveryRecord)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("resolve pending maintenance with scrolls update first")
	}
	return nil
}

func (m *maintenance) save(phase string) error {
	create := m.op.Phase == ""
	m.op.Phase = phase
	path := filepath.Join(m.root, recoveryRecord)
	if create {
		return writeRecord(path, m.op)
	}
	return replaceRecord(path, m.op)
}

func replaceRecord(path string, value any) error {
	data, err := recordBytes(value)
	if err != nil {
		return err
	}
	return publishWith(path, bytes.NewReader(data), 0600, "", replaceInstance)
}

func (m *maintenance) selected(plan installPlan) Current {
	return Current{Root: m.root, Installation: plan.Installation, Profile: plan.Profile}
}

func (m *maintenance) backup() string {
	return filepath.Join(m.root, "backups", m.op.Snapshots[0])
}

// Bind the pair verified against the live instance to this operation.
// A retry must not silently fall back to different saved credentials.
func (m *maintenance) tokenProof(c Current, pair tokenPair) ([]byte, error) {
	key, err := c.controlKey(false)
	if err != nil {
		return nil, err
	}
	return proof(key, "update-tokens", challenge{Server: m.op.ID, Client: c.Installation.InstallID}, pair), nil
}

// LockUpdate also handles the interval when the stable command and
// install.json disagree. Resolve it locally before any network requests.
func LockUpdate(ctx context.Context, report func(string)) (Current, *datalock.Lock, bool, error) {
	root, err := RootDir()
	if err != nil {
		return Current{}, nil, false, err
	}
	lock, err := datalock.Acquire(root)
	if err != nil {
		return Current{}, nil, false, err
	}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	for _, sub := range []string{"", "state", "config", "bin", "versions"} {
		if err := ensurePrivateDir(filepath.Join(root, sub), false); err != nil {
			return Current{}, nil, false, err
		}
	}
	for _, name := range []string{installingRecord, removingRecord} {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			return Current{}, nil, false, errors.New("finish the pending installation or removal first")
		}
	}
	m := maintenance{root: root, report: report}
	pending := checkMaintenance(root) != nil
	if pending {
		if err := m.recover(ctx); err != nil {
			return Current{}, nil, false, err
		}
	}
	c, err := loadInstallation(root, false)
	if err != nil {
		return Current{}, nil, false, err
	}
	ok = true
	return c, lock, pending, nil
}

func (c Current) beginMaintenance(ctx context.Context, kind string, report func(string)) (*maintenance, Instance, error) {
	instance, err := c.Inspect(ctx)
	if err != nil || (instance.State != "running" && instance.State != "stopped") {
		return nil, Instance{}, errors.New("check scrolls status and wait for a stable server state")
	}
	m := maintenance{root: c.Root, report: report, op: operation{
		Schema: 1, ID: rand.Text(), Kind: kind, Old: installPlan{c.Installation, c.Profile}, Snapshots: []string{rand.Text()},
		WasRunning: instance.State == "running", Listen: instance.Listen, MaxArtifactMB: c.Profile.MaxArtifactMB,
	}}
	if m.op.WasRunning {
		m.op.MaxArtifactMB = instance.MaxArtifactMB
		pair, err := c.tokens(false, os.LookupEnv, nil)
		if err != nil {
			return nil, Instance{}, err
		}
		if _, err := c.control(ctx, instance, &pair, false); err != nil {
			return nil, Instance{}, errors.New("set the same two MCP tokens as the running server before maintenance")
		}
		m.op.TokenProof, err = m.tokenProof(c, pair)
		if err != nil {
			return nil, Instance{}, err
		}
	}
	return &m, instance, nil
}

// ApplyUpdate requires the installation lock held since CheckUpdate.
func (c Current) ApplyUpdate(ctx context.Context, u Update, confirm func(Instance, string) bool, report func(string)) error {
	if u.versions != filepath.Join(c.Root, "versions") || u.manifest.WriteFormat != c.Installation.DataFormat {
		return errors.New("this updater requires a verified release with the same writable data format")
	}
	m, instance, err := c.beginMaintenance(ctx, "update", report)
	if err != nil {
		return err
	}
	if confirm == nil || !confirm(instance, m.backup()) {
		return errors.New("update canceled")
	}
	prepared, err := u.Prepare(ctx)
	if err != nil {
		return err
	}
	defer prepared.Close()
	target := c.Installation
	target.Tag, target.Revision = prepared.Manifest.Tag, prepared.Manifest.Revision
	target.BinarySHA256 = prepared.FileHashes[executableName()]
	// The immutable snapshot contains the previous selection, including
	// its own recovery point. Updating the same tag again gets a fresh ID.
	target.PreviousSnapshot = m.op.Snapshots[0]
	target.RestoredSnapshot, target.PreservedSnapshot = "", ""
	target.Files = map[string]string{"bin/" + executableName(): target.BinarySHA256}
	for file, hash := range prepared.FileHashes {
		name := "versions/" + target.Tag + "/" + file
		target.Files[name] = hash
	}
	target.Retained = retainedFiles(c.Installation, target)
	m.op.Target = installPlan{target, c.Profile}
	m.op.CandidateID, err = DataIdentity(prepared.dir)
	if err != nil {
		return err
	}
	return m.execute(ctx, func() error { return m.apply(ctx, prepared) })
}

func (m *maintenance) execute(ctx context.Context, apply func() error) error {
	checked, err := Load()
	if err != nil || !reflect.DeepEqual(m.selected(m.op.Old), checked) {
		return errors.New("installation changed before maintenance")
	}
	if err := m.save("prepare"); err != nil {
		return err
	}
	defer func() {
		if m.lock != nil {
			m.lock.Close()
		}
		if m.restored != nil {
			m.restored.Close()
		}
	}()
	if err := apply(); err != nil {
		if checkMaintenance(m.root) == nil {
			return err
		}
		repair, cancel := context.WithTimeout(context.WithoutCancel(ctx), startupTimeout)
		defer cancel()
		return errors.Join(err, m.recover(repair))
	}
	return nil
}

func retainedFiles(previous, selected Installation) map[string]string {
	files := make(map[string]string)
	maps.Copy(files, previous.Retained)
	for name, hash := range previous.Files {
		if strings.HasPrefix(name, "versions/") {
			files[name] = hash
		}
	}
	for name := range selected.Files {
		delete(files, name)
	}
	return files
}

// Promote the whole authenticated directory at once. Content equality
// alone never establishes ownership of a pre-existing file.
func (m *maintenance) publishVersion(p *PreparedUpdate, target Current) error {
	dir := filepath.Dir(target.binary())
	if err := ensurePrivateDir(dir, false); err == nil {
		owned := true
		for name, hash := range target.Installation.Files {
			if strings.HasPrefix(name, "versions/") && m.op.Old.Installation.Retained[name] != hash {
				owned = false
				break
			}
		}
		if owned {
			return verifyVersion(target)
		}
		// Uninstall can leave empty private directories. Never merge the
		// new version with unknown contents, even matching release files.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(entries) == 1 && entries[0].Name() == "docs" {
			docs := filepath.Join(dir, "docs")
			if err := ensurePrivateDir(docs, false); err != nil {
				return err
			}
			if err := os.Remove(docs); err != nil {
				return errors.New("refusing an unowned version directory")
			}
		} else if len(entries) != 0 {
			return errors.New("refusing an unowned version directory")
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(p.dir, dir); err != nil {
		return err
	}
	p.dir = ""
	m.report("Published the candidate directory")
	return verifyVersion(target)
}

func (m *maintenance) apply(ctx context.Context, p *PreparedUpdate) error {
	old, target := m.selected(m.op.Old), m.selected(m.op.Target)
	m.report("Preparing the version directory")
	if err := m.publishVersion(p, target); err != nil {
		return err
	}
	if err := m.save("backup"); err != nil {
		return err
	}
	m.report("Saving and testing the backup")
	snap, lock, err := old.prepareSnapshot(ctx, target.binary(), target.Installation.BinarySHA256, m.op.Snapshots[0])
	if err != nil {
		return err
	}
	m.lock = lock
	return m.switchPair(ctx, lock, snap.Inventory, snap.canonical())
}

func (m *maintenance) switchPair(ctx context.Context, lock *datalock.Lock, beforeStart, afterStart Inventory) error {
	target := m.selected(m.op.Target)
	if err := m.save("switch"); err != nil {
		return err
	}
	m.report("Switching the installation")
	if err := m.selectVersion(ctx, m.op.Target); err != nil {
		return err
	}
	if err := m.save("verify"); err != nil {
		return err
	}
	m.report("Verifying the selected release and data")
	if err := verifyTree(ctx, target.Profile.DataDir, beforeStart, false); err != nil {
		return err
	}
	if err := m.save("resume"); err != nil {
		return err
	}
	if m.op.WasRunning {
		if err := m.resume(ctx, target, lock, func() error {
			m.report("Checking the first startup before admitting clients")
			if err := verifyTree(ctx, target.Profile.DataDir, afterStart, true); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return m.finish()
}

func (m *maintenance) resume(ctx context.Context, c Current, lock *datalock.Lock, admit func() error) error {
	if lock == nil || lock.Dir != c.Profile.DataDir {
		return errors.New("missing lock for the selected data directory")
	}
	cfg, err := c.StartConfig(config.StartOptions{Listen: m.op.Listen, MaxArtifactMB: m.op.MaxArtifactMB}, os.LookupEnv, nil)
	if err != nil {
		return err
	}
	pair := tokenPair{Schema: 1, Harness: cfg.HarnessToken, Agent: cfg.AgentToken}
	got, err := m.tokenProof(c, pair)
	if err != nil || !hmac.Equal(got, m.op.TokenProof) {
		return errors.New("supply the original MCP tokens and retry maintenance")
	}
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	m.report("Starting " + c.Installation.Tag + " on " + m.op.Listen)
	_, err = c.launch(ctx, cfg, lock, func() error {
		if admit != nil {
			if err := admit(); err != nil {
				return err
			}
		}
		// Restoring identifies which selection may now receive writes.
		m.op.WritesAllowed = true
		if err := m.save("resume"); err != nil {
			return err
		}
		m.report("Allowing client writes")
		return nil
	})
	if err == nil && m.op.Restoring {
		m.report("Resumed the previous version")
	}
	return err
}

func (m *maintenance) finish() error {
	if err := m.save("complete"); err != nil {
		return err
	}
	m.report("Finalizing maintenance")
	return os.Remove(filepath.Join(m.root, recoveryRecord))
}
