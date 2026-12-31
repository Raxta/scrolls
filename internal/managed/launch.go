package managed

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
)

const startupTimeout = 2 * time.Minute

// This message is sent once through the anonymous stdin pipe. Never log it.
type startup struct {
	ID, InstallID               string
	PackageTag, PackageRevision string
	Config                      config.Config
	Tokens                      tokenPair
	DataLock                    uintptr
}

// Encode ends the startup object with LF. Decode alone can leave that LF
// in the pipe, where it would be mistaken for the launcher's acknowledgement.
func readStartup(input *bufio.Reader, msg *startup) error {
	line, err := input.ReadBytes('\n')
	if err != nil {
		return err
	}
	return json.Unmarshal(line, msg)
}

func readStartupACK(input *bufio.Reader) error {
	ack, err := input.ReadByte()
	if err != nil || ack != 1 {
		return errors.New("launcher did not acknowledge readiness")
	}
	return nil
}

func (c Current) binary() string {
	if c.packageBinary != "" {
		return c.packageBinary
	}
	return filepath.Join(c.Root, "versions", c.Installation.Tag, executableName())
}

// LockInstallation serializes management commands and loads the selected
// version only after acquiring the lock. The caller must close the lock.
func LockInstallation(ctx context.Context) (Current, *datalock.Lock, error) {
	return Distribution{}.LockInstallation(ctx, false)
}

func (d Distribution) LockInstallation(ctx context.Context, create bool) (Current, *datalock.Lock, error) {
	root, err := d.rootDir()
	if err != nil {
		return Current{}, nil, err
	}
	if d.Manager != "" {
		if create {
			if err := os.MkdirAll(filepath.Dir(root), 0700); err != nil {
				return Current{}, nil, err
			}
		}
		if err := ensurePrivateDir(root, create); err != nil {
			return Current{}, nil, err
		}
	}
	wait, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	lock, err := waitLock(wait, root)
	if err != nil {
		return Current{}, nil, err
	}

	if root != lock.Dir {
		lock.Close()
		return Current{}, nil, errors.New("installation changed")
	}
	current, err := d.load(lock.Dir, create)
	if err != nil {
		lock.Close()
		return Current{}, nil, err
	}
	return current, lock, nil
}

// Start requires the installation lock through the readiness handshake.
func (current Current) Start(ctx context.Context, opts config.StartOptions, lookup config.LookupEnvFunc, prompt func(string) (string, error)) (Instance, error) {
	if err := checkMaintenance(current.Root); err != nil {
		return Instance{}, err
	}
	active, err := current.childActive()
	if err != nil {
		return Instance{}, err
	}
	if active {
		if opts.SetTokens {
			return Instance{}, errors.New("stop the server before replacing tokens")
		}
		var pair *tokenPair
		if lookup != nil {
			_, h := lookup(config.EnvHarnessToken)
			_, a := lookup(config.EnvAgentToken)
			if h || a {
				p, err := current.tokens(false, lookup, nil)
				if err != nil {
					return Instance{}, err
				}
				pair = &p
			}
		}
		instance, err := current.probe(ctx, pair)
		if err != nil || instance.State != "running" || (opts.Listen != "" && opts.Listen != instance.Requested) ||
			(opts.MaxArtifactMB != 0 && opts.MaxArtifactMB != instance.MaxArtifactMB) {
			return Instance{}, errors.New("cannot confirm an identical running instance. Check scrolls status")
		}
		if instance.Tag != current.Installation.Tag {
			return Instance{}, errors.New("run scrolls stop before starting the new package version")
		}
		if err := CheckReadiness(ctx, instance.Listen); err != nil {
			return Instance{}, errors.New("the current server is not ready. Check scrolls status")
		}
		return instance, nil
	}
	if err := ensurePrivateDir(current.runDir(), true); err != nil {
		return Instance{}, err
	}
	if _, err := current.controlKey(true); err != nil {
		return Instance{}, err
	}
	if _, err := current.readInstance(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Instance{}, errors.New("invalid instance record. Check the installation")
	}
	cfg, err := current.StartConfig(opts, lookup, prompt)
	if err != nil {
		return Instance{}, err
	}
	launch, cancelLaunch := context.WithTimeout(ctx, startupTimeout)
	defer cancelLaunch()
	return current.launch(launch, cfg, nil, nil)
}

func (c Current) launch(ctx context.Context, cfg config.Config, lock *datalock.Lock, admit func() error) (Instance, error) {
	log, err := c.openLog()
	if err != nil {
		return Instance{}, err
	}
	defer log.Close()
	cmd := exec.Command(c.binary(), "_managed")
	cmd.Dir = c.Root
	cmd.Stderr = log
	cmd.SysProcAttr = detached()
	var handle uintptr
	if lock != nil {
		handle, err = lock.Inherit(cmd)
		if err != nil {
			return Instance{}, err
		}
	}
	cmd.Env = []string{}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "SCROLLS_") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return Instance{}, err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return Instance{}, err
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return Instance{}, err
	}
	// Kill only through the handle returned by this launch, never a saved PID.
	accepted := false
	defer func() {
		if !accepted {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	id := rand.Text()
	pair := tokenPair{Schema: 1, Harness: cfg.HarnessToken, Agent: cfg.AgentToken}
	ready := make(chan bool, 1)
	go func() {
		msg := startup{ID: id, InstallID: c.Installation.InstallID, Config: cfg, Tokens: pair, DataLock: handle}
		if c.packageBinary != "" {
			msg.PackageTag, msg.PackageRevision = c.Installation.Tag, c.Installation.Revision
		}
		if err := json.NewEncoder(in).Encode(msg); err != nil {
			ready <- false
			return
		}
		line, err := bufio.NewReader(io.LimitReader(out, 64)).ReadString('\n')
		ready <- err == nil && line == "ready\n"
	}()
	select {
	case <-ctx.Done():
		return Instance{}, ctx.Err()
	case ok := <-ready:
		if !ok {
			return Instance{}, fmt.Errorf("startup failed. Check %q", c.LogPath())
		}
	}
	instance, err := c.probe(ctx, &pair)
	if err != nil || instance.InstanceID != id || instance.PID != cmd.Process.Pid || instance.State != "starting" || ctx.Err() != nil {
		return Instance{}, fmt.Errorf("cannot verify startup. Check %q", c.LogPath())
	}
	if admit != nil {
		if err := admit(); err != nil {
			return Instance{}, err
		}
	}
	if _, err := in.Write([]byte{1}); err != nil {
		return Instance{}, errors.New("child did not accept startup")
	}
	accepted = true
	_ = cmd.Process.Release()
	// Status must remain starting until the child opens its HTTP gate. A
	// challenge can race the transition, so retry until it proves running.
	for {
		running, err := c.probe(ctx, &pair)
		if err == nil && running.InstanceID == id && running.PID == instance.PID && running.State == "running" {
			return running, nil
		}
		if busy, err := c.childActive(); err != nil || !busy {
			return Instance{}, errors.New("child exited during startup")
		}
		select {
		case <-ctx.Done():
			return Instance{}, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// ReceiveStartup runs in the installed child, before opening the store.
func (d Distribution) ReceiveStartup(ctx context.Context) (*Child, config.Config, string, error) {
	var msg startup
	var empty config.Config
	invalid := errors.New("invalid managed launch")
	info, err := os.Stdin.Stat()
	input := bufio.NewReader(os.Stdin)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || readStartup(input, &msg) != nil || msg.ID == "" {
		return nil, empty, "", invalid
	}
	if d.Manager != "" && (msg.PackageTag != d.tag || msg.PackageRevision != d.revision || msg.DataLock != 0) {
		return nil, empty, "", invalid
	}
	c, err := d.Load()
	if err != nil || c.Installation.InstallID != msg.InstallID || c.Installation.Tag != d.tag || c.Installation.Revision != d.revision ||
		msg.Config.DataDir != c.Profile.DataDir || d.executable != c.binary() {
		return nil, empty, "", invalid
	}
	cfg := msg.Config
	pair, err := checkedPair(msg.Tokens.Harness, msg.Tokens.Agent)
	if err != nil {
		return nil, empty, "", invalid
	}
	cfg.HarnessToken, cfg.AgentToken = pair.Harness, pair.Agent
	if _, err := net.ResolveTCPAddr("tcp", cfg.Listen); err != nil || cfg.ValidateServe() != nil {
		return nil, empty, "", invalid
	}
	wait, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	child, err := c.newChild(wait, cfg, msg.ID)
	if err != nil {
		return nil, empty, "", err
	}
	child.dataLock = msg.DataLock
	child.startupInput = input
	return child, cfg, c.Profile.DataIdentity, nil
}
