package managed

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
)

// Instance contains public metadata only. A matching record is not proof
// that the child still owns either its PID or the HTTP address.
type Instance struct {
	Schema        int       `json:"schema"`
	InstanceID    string    `json:"instance_id"`
	InstallID     string    `json:"install_id"`
	PID           int       `json:"pid"`
	StartedAt     time.Time `json:"started_at"`
	Tag           string    `json:"tag"`
	DataDir       string    `json:"data_dir"`
	DataIdentity  string    `json:"data_identity"`
	Listen        string    `json:"listen"`
	Requested     string    `json:"requested_listen"`
	MaxArtifactMB int       `json:"max_artifact_mb"`
	State         string    `json:"state"`
	Control       string    `json:"control"`
}

func (c Current) LogPath() string    { return filepath.Join(c.Root, "logs", "server.log") }
func (c Current) runDir() string     { return filepath.Join(c.Root, "run") }
func (c Current) recordPath() string { return filepath.Join(c.runDir(), "instance.json") }

func (c Current) openLog() (*os.File, error) {
	if err := ensurePrivateDir(filepath.Dir(c.LogPath()), true); err != nil {
		return nil, err
	}
	path := c.LogPath()
	log, err := createServerLog(path)
	if !errors.Is(err, os.ErrExist) {
		return log, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || checkAccess(path, info, true) != nil {
		return nil, errors.New("expected a private server log")
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
}

// The run directory lock lives for the entire child process. In contrast,
// the installation lock only serializes commands which change the selection.
func (c Current) childActive() (bool, error) {
	if err := ensurePrivateDir(c.runDir(), false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return datalock.Busy(c.runDir())
}

func waitLock(ctx context.Context, path string) (*datalock.Lock, error) {
	for {
		lock, err := datalock.Acquire(path)
		if !errors.Is(err, datalock.ErrBusy) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (c Current) readInstance() (Instance, error) {
	var i Instance
	if err := readRecord(c.recordPath(), &i); err != nil {
		return Instance{}, err
	}
	addr, err := netip.ParseAddrPort(i.Control)
	// Package upgrades can replace the executable before the old process exits.
	// Status and stop must still authenticate the previous version.
	validTag := i.Tag == c.Installation.Tag || c.packageBinary != "" && tagPattern.MatchString(i.Tag)
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() == 0 || i.Schema != 1 || i.InstanceID == "" || i.PID <= 0 || i.StartedAt.IsZero() ||
		i.InstallID != c.Installation.InstallID || !validTag || i.DataDir != c.Profile.DataDir || i.DataIdentity != c.Profile.DataIdentity {
		return Instance{}, errors.New("instance does not match this installation")
	}
	return i, nil
}

// Inspect verifies ownership independently of HTTP health. An unhealthy
// instance must remain identifiable for a graceful shutdown.
func (c Current) Inspect(ctx context.Context) (Instance, error) {
	// The lock spans both publication of the first record and process
	// exit after the last record. Share one deadline across all probes.
	ctx, cancel := context.WithTimeout(ctx, controlTimeout)
	defer cancel()
	for delay := 20 * time.Millisecond; ; delay = min(2*delay, 250*time.Millisecond) {
		if err := ctx.Err(); err != nil {
			return Instance{}, err
		}
		active, err := c.childActive()
		if err != nil {
			return Instance{}, err
		}
		i, err := c.readInstance()
		if !active {
			if errors.Is(err, os.ErrNotExist) || (err == nil && i.State == "stopped") {
				return Instance{State: "stopped", Tag: c.Installation.Tag, DataDir: c.Profile.DataDir, Listen: c.Profile.Listen}, nil
			}
			// Startup may have begun between the lock check and record read.
			if busy, lockErr := c.childActive(); lockErr != nil || !busy {
				if err != nil {
					return Instance{}, err
				}
				return Instance{}, errors.New("server exited unexpectedly or has an invalid record")
			}
		} else if err == nil && i.State != "stopped" && i.State != "failed" {
			// A transition during the challenge invalidates its proof.
			// Retry from the lock check, never trust an unsigned record.
			if verified, err := c.control(ctx, i, nil, false); err == nil {
				return verified, nil
			}
		}
		select {
		case <-ctx.Done():
			return Instance{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}

type Child struct {
	current  Current
	dataLock uintptr
	lock     *datalock.Lock
	listener net.Listener
	key      string
	cfg      config.Config
	mu       sync.Mutex
	instance Instance
	stop     chan struct{}
}

// During maintenance both processes hold the same reservation until the
// launch completes. Ordinary starts take a new lock.
func (ch *Child) AcquireData(dir string) (*datalock.Lock, error) {
	if ch != nil && ch.dataLock != 0 {
		return datalock.Adopt(dir, ch.dataLock)
	}
	return datalock.Acquire(dir)
}

func (ch *Child) StopRequested() <-chan struct{} { return ch.stop }

func (ch *Child) setState(state, listen string) error {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if listen != "" {
		ch.instance.Listen = listen
	}
	ch.instance.State = state
	raw, err := json.Marshal(ch.instance)
	if err != nil {
		return err
	}
	return publishWith(ch.current.recordPath(), bytes.NewReader(raw), 0600, "", replaceInstance)
}

// Finish publishes the result after the HTTP server and storage have
// closed. The OS releases the run lock when the child exits.
func (ch *Child) Finish(code int) error {
	state := "stopped"
	if code != 0 {
		state = "failed"
	}
	return errors.Join(ch.setState(state, ""), ch.listener.Close())
}

func (ch *Child) Stopping() error { return ch.setState("stopping", "") }

// A parent which fails or times out before accepting readiness must not
// leave a detached server behind.
func (ch *Child) Ready(addr string) error {
	if err := ch.setState("starting", addr); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		return err
	}
	var ack [1]byte
	if n, err := os.Stdin.Read(ack[:]); err != nil || n != 1 || ack[0] != 1 {
		return errors.New("launcher did not acknowledge readiness")
	}
	return nil
}

func (ch *Child) Running() error { return ch.setState("running", "") }

func (c Current) newChild(ctx context.Context, cfg config.Config, id string) (*Child, error) {
	lock, err := waitLock(ctx, c.runDir())
	if err != nil {
		return nil, err
	}
	key, err := c.controlKey(false)
	if err != nil {
		lock.Close()
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		lock.Close()
		return nil, err
	}
	ch := &Child{current: c, lock: lock, listener: listener, key: key, cfg: cfg, stop: make(chan struct{}, 1), instance: Instance{
		Schema: 1, InstanceID: id, InstallID: c.Installation.InstallID, PID: os.Getpid(), StartedAt: time.Now().UTC(),
		Tag: c.Installation.Tag, DataDir: cfg.DataDir, DataIdentity: c.Profile.DataIdentity, Listen: cfg.Listen,
		Requested: cfg.Listen, MaxArtifactMB: cfg.MaxArtifactMB, Control: listener.Addr().String(),
	}}
	if err := ch.setState("starting", ""); err != nil {
		listener.Close()
		lock.Close()
		return nil, err
	}
	go ch.serveControl()
	return ch, nil
}

var controlKeyPattern = regexp.MustCompile(`^[A-Z2-7]{26,}$`)

func (c Current) controlKey(create bool) (string, error) {
	path := filepath.Join(c.runDir(), "control.key")
	var key string
	err := readRecord(path, &key)
	if errors.Is(err, os.ErrNotExist) && create {
		// Keep ownership identifiable even if startup fails before the
		// child creates its first instance record.
		key = c.Installation.InstallID + "." + rand.Text()
		err = writeRecord(path, key)
	}
	// Earlier installations stored only the random suffix.
	if err != nil || !controlKeyPattern.MatchString(strings.TrimPrefix(key, c.Installation.InstallID+".")) {
		return "", errors.New("invalid private control key")
	}
	return key, nil
}
