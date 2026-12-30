package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"scrolls/internal/managed"
)

const stopHelp = `Usage: scrolls stop

Request a graceful shutdown of the installed server for this user.
Wait up to 10 seconds. No confirmation is needed. Never force an exit.
If the wait times out, check scrolls status and retry before replacing files.
Exit codes: 0 stopped, absent or help, 1 failed or timed out, 2 invalid usage.`

func runStop(ctx context.Context, args []string, logger *slog.Logger, dist managed.Distribution) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Println(stopHelp)
		return 0
	}
	if len(args) != 0 {
		logger.Error("invalid stop options (see scrolls stop --help)")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	current, lock, err := dist.LockInstallation(ctx, false)
	if err == nil {
		defer lock.Close()
		err = current.Stop(ctx)
	} else if dist.Absent() {
		fmt.Println("State: absent")
		return 0
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			logger.Error("stop timed out. Check scrolls status and retry before replacing files")
		} else {
			logger.Error("stop failed. Check scrolls status and the server log", slog.String("error", err.Error()))
		}
		return 1
	}
	fmt.Println("State: stopped")
	return 0
}
