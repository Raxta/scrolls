package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"scrolls/internal/config"
	"scrolls/internal/release"
)

const shutdownTimeout = 10 * time.Second

// Release builds set both values with -ldflags. Local builds need no Git checkout.
var (
	version  = "dev"
	revision string
)

// The offline acceptance overlay supplies a local transport.
var updateSource release.Source

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(run(ctx, os.Args[1:], os.LookupEnv, logger))
}

func run(ctx context.Context, args []string, lookupEnv config.LookupEnvFunc, logger *slog.Logger) int {
	development := version == "dev" && revision == ""
	releaseBuild := version != "" && version != "dev" && revision != ""
	if !development && !releaseBuild {
		logger.Error("invalid build metadata: set both version and revision for a release")
		return 1
	}
	if len(args) == 0 {
		printUsage()
		return 2
	}

	cmd := args[0]
	cmdArgs := args[1:]

	switch cmd {
	case "install":
		return runInstall(ctx, cmdArgs, lookupEnv, logger)
	case "uninstall":
		return runUninstall(ctx, cmdArgs, logger)
	case "update":
		return runUpdate(ctx, cmdArgs, logger, os.Stdout, updateSource)
	case "rollback":
		return runRollback(ctx, cmdArgs, logger, os.Stdout)
	case "start":
		return runStart(ctx, cmdArgs, lookupEnv, logger)
	case "status":
		return runStatus(ctx, cmdArgs, logger)
	case "stop":
		return runStop(ctx, cmdArgs, logger)
	case "_managed":
		if len(cmdArgs) != 0 {
			return 2
		}
		return runChild(ctx, logger)
	case "_trial":
		if len(cmdArgs) != 0 {
			return 2
		}
		return runTrial(ctx, logger)
	case "serve":
		return runServe(ctx, cmdArgs, lookupEnv, logger)
	case "reindex":
		return runReindex(ctx, cmdArgs, lookupEnv, logger)
	case "validate":
		return runValidate(ctx, cmdArgs, lookupEnv, logger)
	case "--version":
		if len(cmdArgs) != 0 {
			printUsage()
			return 2
		}
		_, _ = fmt.Fprintln(os.Stdout, versionLine())
		return 0
	case "-h", "--help", "help":
		printUsage()
		return 0
	default:
		logger.Error("unknown command")
		printUsage()
		return 2
	}
}

func versionLine() string {
	if revision == "" {
		return "scrolls " + version
	}
	return fmt.Sprintf("scrolls %s (revision %s)", version, revision)
}

func printUsage() {
	_, _ = fmt.Fprintln(os.Stderr, `Usage: scrolls <command> [flags]
       scrolls --version
       scrolls --help

Commands:
  install   Install a verified release for this user (see scrolls install --help)
  uninstall Remove the stopped application and keep user data and settings
  update    Update the managed installation or check releases with --check
  rollback  Restore an earlier release and data, saving later writes separately
  start     Start the installed server in the background
  status    Check the installed server without reading MCP tokens
  stop      Stop only this user's managed server and wait for exit
  serve     Run a portable server in this terminal with the read-only web UI
  reindex   Rebuild the SQLite index from disk
  validate  Validate Markdown entities, links, and artifact manifests

Managed installation:
  Read docs/first-run.md or docs/first-run.ru.md in the verified ZIP.
  Use the extracted program for install and uninstall. Use the installed
  path for start, status, stop, update and rollback. PATH stays unchanged.
  Run scrolls <command> --help for options and exit codes.

Access:
  Anyone who can reach the HTTP port can read projects, audit logs, SSE events
  and attachments without a token. Keep --listen on loopback for local use.
  HTTP is unencrypted. Use separate environment tokens for the two MCP roles.
  Only the harness token permits POST /admin/reindex.

Serve flags (override SCROLLS_* environment variables):
  --listen           HTTP listen address (env: SCROLLS_LISTEN, default: 127.0.0.1:8080)
  --data-dir         Path to data directory (env: SCROLLS_DATA_DIR, default: ./scrolls-data)
  --harness-token    Bearer token for harness role (env: SCROLLS_HARNESS_TOKEN, required)
  --agent-token      Bearer token for agent role (env: SCROLLS_AGENT_TOKEN, required)
  --max-artifact-mb  Max artifact size in MiB (env: SCROLLS_MAX_ARTIFACT_MB, default: 50)`)
}
