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
	"strings"

	"scrolls/internal/managed"
	"scrolls/internal/release"
)

const updateHelp = `Usage: scrolls update [--check] [--channel stable|rc]

Check GitHub for signed releases. The default channel is stable. Select
rc to include release candidates. Use --check for a read-only check.
Use the running server's MCP token pair. The installer checks the
signed manifest and verifies the package before switching.
Type yes to back up data and switch versions. A running server stops
during backup and verification and restarts at the same address.
A stopped server stays stopped. Keep backups for rollback.
Repeat update after an interruption to finish local recovery first.
For Homebrew use brew upgrade scrolls. For Chocolatey use choco upgrade scrolls.
Exit codes: 0 success (including no releases) or help, 1 failure or refusal, 2 invalid usage.`

func runUpdate(ctx context.Context, args []string, logger *slog.Logger, out io.Writer, source release.Source) int {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	check := flags.Bool("check", false, "")
	channel := flags.String("channel", "stable", "")
	err := flags.Parse(args)
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "check" && !*check {
			err = errors.New("invalid --check value")
		}
	})
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, updateHelp)
		return 0
	}
	if err != nil || flags.NArg() != 0 || (*channel != "stable" && *channel != "rc") {
		logger.Error("invalid update options (see scrolls update --help)")
		return 2
	}
	var current managed.Current
	report := func(s string) { fmt.Fprintln(out, s) }
	if *check {
		current, err = managed.Load()
	} else {
		loaded, lock, recovered, lockErr := managed.LockUpdate(ctx, report)
		current, err = loaded, lockErr
		if err == nil {
			defer lock.Close()
			if recovered {
				fmt.Fprintf(out, "Recovered %s. Run scrolls update again to check for another release.\n", current.Installation.Tag)
				return 0
			}
		}
	}
	if err != nil {
		logger.Error("cannot read a managed installation. For Homebrew use brew upgrade scrolls. For Chocolatey use choco upgrade scrolls", slog.String("error", err.Error()))
		return 1
	}
	update, err := current.CheckUpdate(ctx, source, *channel)
	if err != nil {
		logger.Error("update check failed", slog.String("error", err.Error()))
		return 1
	}
	fmt.Fprintf(out, "Installed: %s\nAvailable: %s\nChannel: %s\nResult: %s\n",
		current.Installation.Tag, update.Tag(), *channel, update.Result)
	if *check || update.Result != "update available" {
		return 0
	}
	err = current.ApplyUpdate(ctx, update, func(i managed.Instance, backup string) bool {
		fmt.Fprintf(out, "Source: https://github.com/Raxta/scrolls/releases/tag/%s\nData: %q\nBackup: %q\nState: %s on %s\n", update.Tag(), current.Profile.DataDir, backup, i.State, i.Listen)
		fmt.Fprintln(out, "A running server will be offline for the backup, two restore tests and restart. A stopped server stays stopped.")
		fmt.Fprintln(out, "Recovery keeps the original version. Restoring this backup later excludes subsequent writes.")
		fmt.Fprint(out, "Type yes to update: ")
		input := bufio.NewScanner(os.Stdin)
		return input.Scan() && strings.TrimSpace(input.Text()) == "yes"
	}, report)
	if err != nil {
		logger.Error("update failed. Check scrolls status before retrying", slog.String("error", err.Error()))
		return 1
	}
	fmt.Fprintln(out, "Updated to", update.Tag())
	return 0
}
