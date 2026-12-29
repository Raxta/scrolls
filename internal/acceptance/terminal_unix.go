//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

// Run in a real pseudo-terminal. Wait for script to close the master
// before invoking status from a separate process.
func (t trial) terminal() *exec.Cmd {
	if runtime.GOOS == "darwin" {
		return t.command("/usr/bin/script", "-q", "/dev/null", t.entry, "start")
	}
	cmd := t.command("/usr/bin/script", "-qec", "\"$ENTRY\" start", "/dev/null")
	cmd.Env = append(cmd.Env, "ENTRY="+t.entry)
	return cmd
}
