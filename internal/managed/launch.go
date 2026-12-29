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
	ID, InstallID string
	Config        config.Config
	Tokens        tokenPair
	DataLock      uintptr
}

func (c Current) binary() string {
	return filepath.Join(c.Root, "versions", c.Installation.Tag, executableName())
}

// LockInstallation serializes management commands and loads the selected
// version only after acquiring the lock. The caller must close the lock.
func LockInstallation(ctx context.Context) (Current, *datalock.Lock, error) {
	root, err := RootDir()
	if err != nil {
		return Current{}, nil, err
	}
	wait, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	lock, err := waitLock(wait, root)
	if err != nil {
		return Current{}, nil, err
	}

	current, err := Load()
	if err != nil {
		lock.Close()
		return Current{}, nil, err
	}
	if current.Root != lock.Dir {
		lock.Close()
		return Current{}, nil, errors.New("installation changed")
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
		if err := json.NewEncoder(in).Encode(startup{ID: id, InstallID: c.Installation.InstallID, Config: cfg, Tokens: pair, DataLock: handle}); err != nil {
			ready <- false
			return
		}
		msg, err := bufio.NewReader(io.LimitReader(out, 64)).ReadString('\n')
		ready <- err == nil && msg == "ready\n"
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
func ReceiveStartup(ctx context.Context, tag, revision string) (*Child, config.Config, string, error) {
	var msg startup
	var empty config.Config
	invalid := errors.New("invalid managed launch")
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || json.NewDecoder(os.Stdin).Decode(&msg) != nil || msg.ID == "" {
		return nil, empty, "", invalid
	}
	c, err := Load()
	if err != nil || c.Installation.InstallID != msg.InstallID || c.Installation.Tag != tag || c.Installation.Revision != revision || msg.Config.DataDir != c.Profile.DataDir {
		return nil, empty, "", invalid
	}
	exe, err := os.Executable()
	if err != nil || filepath.Clean(exe) != c.binary() {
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
	return child, cfg, c.Profile.DataIdentity, nil
}
