package managed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// Absent distinguishes an uninstalled application from an incomplete
// installation or a profile that can no longer be loaded.
func Absent() bool {
	return Distribution{}.Absent()
}

func (d Distribution) Absent() bool {
	root, err := d.rootDir()
	if err != nil {
		return false
	}
	records := []string{installedRecord, installingRecord, removingRecord}
	if d.Manager != "" {
		records = []string{filepath.Join("config", "profile.json")}
	}
	for _, name := range records {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	active, err := (Current{Root: root}).childActive()
	return err == nil && !active
}

// Stop requires the installation lock. Keep it through the exit check so
// a concurrent start cannot replace the instance we are waiting for.
func (c Current) Stop(ctx context.Context) error {
	active, err := c.childActive()
	if err != nil || !active {
		return err
	}
	i, err := c.readInstance()
	if err != nil {
		return errors.New("cannot identify the running instance")
	}
	switch i.State {
	case "running":
		if _, err := c.control(ctx, i, nil, true); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
				return context.DeadlineExceeded
			}
			return errors.New("cannot verify the server or request shutdown")
		}
	case "stopping", "stopped":
		// Another shutdown may already be draining requests or exiting.
	default:
		return errors.New("server is not ready for shutdown")
	}
	lock, err := waitLock(ctx, c.runDir())
	if err != nil {
		return err
	}
	defer lock.Close()
	final, err := c.readInstance()
	if err != nil || final.InstanceID != i.InstanceID || final.State != "stopped" {
		return errors.New("cannot confirm clean shutdown")
	}
	return nil
}
