package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"runtime"

	"scrolls/internal/config"
	"scrolls/internal/managed"
)

const startHelp = `Usage: scrolls start [--listen ADDR] [--max-artifact-mb N] [--set-tokens]

Start the installed server in the background. Repeat with the same options
to check the running instance. Flags override SCROLLS_LISTEN and
SCROLLS_MAX_ARTIFACT_MB, then the installed settings (127.0.0.1:8080, 50 MiB).
The server survives terminal close. It does not restart at login.
SCROLLS_HARNESS_TOKEN and SCROLLS_AGENT_TOKEN override the saved pair
for one run. Otherwise use saved tokens or enter both at hidden prompts.
Prompted tokens are saved in the private plaintext file config/tokens.json.
Use --set-tokens while stopped to replace both saved tokens by hidden input.
Exit codes: 0 ready or help, 1 failed or conflicting, 2 invalid usage.`

const statusHelp = `Usage: scrolls status

Check the selected installation and its live server without making changes.
Exit codes: 0 ready or help, 1 failed or unknown, 2 invalid usage, 3 stopped,
4 starting or stopping, 5 not installed.`

func showInstance(i managed.Instance, logPath string) {
	fmt.Printf("State: %s\nVersion: %s\nListen: %s\nData: %s\nLog: %s\n", i.State, i.Tag, i.Listen, i.DataDir, logPath)
}

func runStart(ctx context.Context, args []string, lookup config.LookupEnvFunc, logger *slog.Logger, dist managed.Distribution) int {
	opts, err := config.ParseStart(args, lookup)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(startHelp)
		return 0
	}
	if err != nil {
		logger.Error("invalid start options (see scrolls start --help)")
		return 2
	}
	current, lock, err := dist.LockInstallation(ctx, true)
	if err != nil {
		logger.Error("cannot load the installation. Check scrolls status and the saved data path")
		return 1
	}
	defer lock.Close()
	listen := opts.Listen
	if listen == "" {
		listen = current.Profile.Listen
	}
	addr, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		logger.Error("invalid listen address")
		return 1
	}
	warnNetworkAccess(logger, addr)
	instance, err := current.Start(ctx, opts, lookup, managed.PromptToken)
	if err != nil {
		logger.Error("start failed", slog.String("error", err.Error()), slog.String("log", current.LogPath()))
		return 1
	}
	showInstance(instance, current.LogPath())
	return 0
}

func runStatus(ctx context.Context, args []string, logger *slog.Logger, dist managed.Distribution) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Println(statusHelp)
		return 0
	}
	if len(args) != 0 {
		logger.Error("invalid status options (see scrolls status --help)")
		return 2
	}
	current, err := dist.Load()
	if err != nil {
		if dist.Absent() {
			if dist.Manager != "" {
				fmt.Println("State: absent. Run scrolls start to initialize the package profile.")
			} else {
				fmt.Println("State: absent. Run scrolls install from an extracted release.")
			}
			return 5
		}
		logger.Error("State: unknown. Check the installation, profile and data directory")
		return 1
	}
	i, err := current.Inspect(ctx)
	if err != nil {
		showInstance(managed.Instance{State: "failed or unknown", Tag: current.Installation.Tag, Listen: current.Profile.Listen, DataDir: current.Profile.DataDir}, current.LogPath())
		logger.Error("cannot verify the instance. Check the server log")
		return 1
	}
	if i.State == "running" && managed.CheckReadiness(ctx, i.Listen) != nil {
		i.State = "degraded or unavailable"
		showInstance(i, current.LogPath())
		logger.Error("server is not ready. Check the server log and data directory")
		return 1
	}
	showInstance(i, current.LogPath())
	switch i.State {
	case "running":
		return 0
	case "stopped":
		return 3
	case "starting", "stopping":
		return 4
	default:
		return 1
	}
}

func runChild(ctx context.Context, logger *slog.Logger, dist managed.Distribution) int {
	child, cfg, id, err := dist.ReceiveStartup(ctx)
	if err != nil {
		logger.Error("invalid background startup")
		return 1
	}
	// Keep the run lock reachable until main exits. A waiter must not
	// replace the installed files while the child is still shutting down.
	defer runtime.KeepAlive(child)
	unpin, err := dist.PinPackage()
	if err != nil {
		logger.Error("cannot reserve the running package")
		_ = child.Finish(1)
		return 1
	}
	defer unpin()
	code := serveConfigured(ctx, cfg, id, logger, child)
	if err := child.Finish(code); err != nil {
		logger.Error("failed to finalize instance state")
		return 1
	}
	return code
}
