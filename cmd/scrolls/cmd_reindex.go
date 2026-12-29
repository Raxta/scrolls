package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"scrolls/internal/config"
	"scrolls/internal/storage/datalock"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
)

func runReindex(ctx context.Context, args []string, lookupEnv config.LookupEnvFunc, logger *slog.Logger) int {
	return runReindexWithOutput(ctx, args, lookupEnv, logger, os.Stdout)
}

func runReindexWithOutput(
	ctx context.Context,
	args []string,
	lookupEnv config.LookupEnvFunc,
	logger *slog.Logger,
	out io.Writer,
) int {
	cfg, err := config.ParseDataDirCommand("reindex", args, lookupEnv)
	if err != nil {
		logger.Error("invalid configuration", slog.String("command", "reindex"), slog.String("error", err.Error()))
		return 1
	}
	if ctx.Err() != nil {
		logger.Warn("command canceled", slog.String("command", "reindex"))
		return 1
	}

	lock, err := datalock.Acquire(cfg.DataDir)
	if err != nil {
		logger.Error("failed to lock data directory", slog.String("command", "reindex"), slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}
	defer lock.Close()
	cfg.DataDir = lock.Dir

	dbPath := filepath.Join(cfg.DataDir, fsrepo.DirIndex, "index.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		logger.Error("failed to open sqlite index", slog.String("command", "reindex"), slog.String("db_path", dbPath), slog.String("error", err.Error()))
		return 1
	}
	defer func() {
		_ = db.Close()
	}()

	idx, err := sqlite.NewIndexer(db, cfg.DataDir, sqlite.WithLogger(logger))
	if err != nil {
		logger.Error("failed to initialize indexer", slog.String("command", "reindex"), slog.String("error", err.Error()))
		return 1
	}

	res, err := idx.FullReindex(ctx)
	if err != nil {
		logger.Error("reindex failed", slog.String("command", "reindex"), slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}

	logger.Info("reindex completed",
		slog.String("data_dir", cfg.DataDir),
		slog.Int("entities", res.Indexed),
		slog.Int("artifacts", res.ArtifactsIndexed),
		slog.Int("audit_events", res.AuditEventsReplayed),
		slog.Int("validation_errors", res.ValidationErrors),
		slog.Int64("duration_ms", res.Duration.Milliseconds()),
	)

	if out != nil {
		_, _ = fmt.Fprintf(
			out,
			"Reindex completed in %s: %d entities, %d artifacts, %d audit events, %d validation error(s)\n",
			res.Duration.Round(1e6),
			res.Indexed,
			res.ArtifactsIndexed,
			res.AuditEventsReplayed,
			res.ValidationErrors,
		)
	}
	return 0
}

func ensureDataDirExists(dataDir string) error {
	info, err := os.Stat(dataDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a directory", dataDir)
	}
	return nil
}
