package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"scrolls/internal/managed"
)

const rollbackHelp = `Usage: scrolls rollback [--snapshot ID]

Restore the verified snapshot from the last successful update, or select
an older snapshot by ID. Use the running server's MCP token pair.
Type yes to save later writes separately under backups, restore
into a new directory and switch versions. A running server stops for the
backup and restore, then restarts at the same address. A stopped server
stays stopped. Repeat after interruption to finish local recovery first.
Repeating a completed rollback keeps all subsequent writes.
Exit codes: 0 success or help, 1 failure or refusal, 2 invalid usage.`

func runRollback(ctx context.Context, args []string, logger *slog.Logger, out io.Writer) int {
	flags := flag.NewFlagSet("rollback", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	id := flags.String("snapshot", "", "")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, rollbackHelp)
		return 0
	}
	if err != nil || flags.NArg() != 0 || flags.NFlag() > 0 && strings.TrimSpace(*id) == "" {
		logger.Error("invalid rollback options (see scrolls rollback --help)")
		return 2
	}
	report := func(s string) { fmt.Fprintln(out, s) }
	current, lock, recovered, err := managed.LockUpdate(ctx, report)
	if err != nil {
		logger.Error("cannot read the managed installation. Check scrolls status", slog.String("error", err.Error()))
		return 1
	}
	defer lock.Close()
	if recovered {
		fmt.Fprintf(out, "Recovered %s. Run scrolls rollback again to request another restore.\n", current.Installation.Tag)
		return 0
	}
	err = current.Rollback(ctx, *id, func(p managed.RollbackPlan) bool {
		s := p.Snapshot
		fmt.Fprintf(out, "Installed: %s\nTarget: %s\nSnapshot: %s at %s\nSource: %q\n",
			current.Installation.Tag, s.Installation.Tag, s.SnapshotID, s.CreatedAt.Format(time.RFC3339),
			filepath.Join(current.Root, "backups", s.SnapshotID))
		fmt.Fprintf(out, "State: %s on %s\nCurrent data: %q\nRestored data: %q\nBackup: %q\n",
			p.Instance.State, p.Instance.Listen, current.Profile.DataDir, p.DataDir, p.Backup)
		fmt.Fprintln(out, "The restored data will exclude later writes. They stay in the current directory and a separate verified backup.")
		fmt.Fprintln(out, "A running server will be offline during backup and restore. A stopped server stays stopped.")
		fmt.Fprint(out, "Type yes to roll back: ")
		input := bufio.NewScanner(os.Stdin)
		return input.Scan() && strings.TrimSpace(input.Text()) == "yes"
	}, report)
	if err != nil {
		logger.Error("rollback failed. Check scrolls status and the snapshot before retrying", slog.String("error", err.Error()))
		return 1
	}
	fmt.Fprintln(out, "Rollback complete")
	return 0
}
