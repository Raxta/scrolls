package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"scrolls/internal/config"
	"scrolls/internal/managed"
	"scrolls/internal/release"
)

var installKey = release.TrustedKey

const installHelp = `Usage: scrolls install [--data-dir DIR] [--listen ADDR]

Verify the ZIP before extraction. Keep it, SHA256SUMS, manifest.json and
manifest.json.sig beside the extracted executable. Install for the current user without
starting the server, changing PATH, moving data or configuring tokens.
Flags override SCROLLS_DATA_DIR and SCROLLS_LISTEN, then saved settings.
Defaults: the installation's data directory and 127.0.0.1:8080.
Confirm an existing directory by typing yes. Repeat with the same release
and settings to finish an interrupted installation or check an existing one.
Exit codes: 0 success or help, 1 failure or refusal, 2 invalid usage.`

func runInstall(ctx context.Context, args []string, env config.LookupEnvFunc, logger *slog.Logger) int {
	cfg, err := config.ParseInstall(args, env)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(installHelp)
		return 0
	}
	if err != nil {
		logger.Error("invalid install options (see scrolls install --help)")
		return 2
	}
	if cfg.Listen != "" {
		addr, err := net.ResolveTCPAddr("tcp", cfg.Listen)
		if err != nil {
			logger.Error("invalid listen address")
			return 2
		}
		warnNetworkAccess(logger, addr)
	}
	exe, err := os.Executable()
	if err != nil {
		logger.Error("cannot locate the release executable")
		return 1
	}
	key, err := installKey(version)
	if err != nil {
		logger.Error("cannot verify the release key", slog.String("error", err.Error()))
		return 1
	}
	files, err := release.VerifyDownload(key, version, revision, runtime.GOOS+"-"+runtime.GOARCH, filepath.Dir(exe))
	if err != nil {
		logger.Error("release verification failed", slog.String("error", err.Error()))
		return 1
	}
	entry, err := managed.Install(ctx, managed.Options{
		FileHashes: files,
		Executable: exe, Tag: version, Revision: revision, DataDir: cfg.DataDir, Listen: cfg.Listen,
		Confirm: func(dir string) bool {
			fmt.Fprintf(os.Stderr, "Use existing data directory %q without moving it? Type yes to confirm: ", dir)
			input := bufio.NewScanner(os.Stdin)
			return input.Scan() && strings.TrimSpace(input.Text()) == "yes"
		},
		Validate: func(dir string) bool {
			return runValidateWithOutput(ctx, []string{"--data-dir", dir}, nil, logger, io.Discard) == 0
		},
	})
	if err != nil {
		logger.Error("installation failed", slog.String("error", err.Error()))
		return 1
	}
	if runtime.GOOS == "windows" {
		fmt.Printf("Installed %s. In a new PowerShell terminal run:\n& '%s' --version\n", version, strings.ReplaceAll(entry, "'", "''"))
	} else {
		fmt.Printf("Installed %s. In a new terminal run:\n'%s' --version\n", version, strings.ReplaceAll(entry, "'", "'\\''"))
	}
	return 0
}
