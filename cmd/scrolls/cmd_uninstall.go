package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"scrolls/internal/managed"
)

const uninstallHelp = `Usage: scrolls uninstall

Stop the installed server first. On Windows run this command from an
extracted release. Check the list and type yes to remove the application.
Keep data, backups, logs, settings and tokens. To revoke stored credentials,
remove only config/tokens.json and replace both tokens in your MCP clients.
Repeat from the extracted release to finish an interrupted removal.
Exit codes: 0 removed, absent or help, 1 failure or refusal, 2 invalid usage.`

func runUninstall(ctx context.Context, args []string, logger *slog.Logger) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(uninstallHelp)
		return 0
	}
	if len(args) != 0 {
		logger.Error("invalid uninstall options (see scrolls uninstall --help)")
		return 2
	}
	err := managed.Uninstall(ctx, func(c managed.Current, files []string) bool {
		fmt.Printf("Remove Scrolls %s and these files:\n", c.Installation.Tag)
		for _, name := range files {
			fmt.Printf("  %q\n", filepath.Join(c.Root, name))
		}
		fmt.Printf("Keep data: %q\nBackups: %q\nLogs: %q\nSettings and tokens: %q\n",
			c.Profile.DataDir, filepath.Join(c.Root, "backups"), filepath.Join(c.Root, "logs"), filepath.Join(c.Root, "config"))
		fmt.Fprintln(os.Stdout, "To revoke stored credentials separately, remove only config/tokens.json and replace both tokens in your MCP clients.")
		fmt.Fprint(os.Stderr, "Type yes to uninstall: ")
		input := bufio.NewScanner(os.Stdin)
		return input.Scan() && strings.TrimSpace(input.Text()) == "yes"
	})
	if errors.Is(err, managed.ErrNotInstalled) {
		fmt.Println("State: absent")
		return 0
	}
	if err != nil {
		logger.Error("uninstall failed. Retry from the extracted release", slog.String("error", err.Error()))
		return 1
	}
	fmt.Println("Removed Scrolls. To reinstall, use install --data-dir with the retained directory and confirm.")
	return 0
}
