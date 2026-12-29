package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"scrolls/internal/config"
	"scrolls/internal/storage/sqlite"
)

func runValidate(ctx context.Context, args []string, lookupEnv config.LookupEnvFunc, logger *slog.Logger) int {
	return runValidateWithOutput(ctx, args, lookupEnv, logger, os.Stdout)
}

func runValidateWithOutput(
	ctx context.Context,
	args []string,
	lookupEnv config.LookupEnvFunc,
	logger *slog.Logger,
	out io.Writer,
) int {
	cfg, err := config.ParseDataDirCommand("validate", args, lookupEnv)
	if err != nil {
		logger.Error("invalid configuration", slog.String("command", "validate"), slog.String("error", err.Error()))
		return 1
	}
	if ctx.Err() != nil {
		logger.Warn("command canceled", slog.String("command", "validate"))
		return 1
	}

	if err := ensureDataDirExists(cfg.DataDir); err != nil {
		logger.Error("invalid data directory", slog.String("command", "validate"), slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}

	// Validate against an in-memory SQLite index so we never mutate or lock _index/index.db.
	db, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		logger.Error("failed to open in-memory sqlite index", slog.String("command", "validate"), slog.String("error", err.Error()))
		return 1
	}
	defer func() {
		_ = db.Close()
	}()

	idx, err := sqlite.NewIndexer(db, cfg.DataDir, sqlite.WithLogger(logger))
	if err != nil {
		logger.Error("failed to initialize indexer", slog.String("command", "validate"), slog.String("error", err.Error()))
		return 1
	}

	if _, err := idx.FullReindex(ctx); err != nil {
		logger.Error("failed to scan data directory", slog.String("command", "validate"), slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}

	report, err := idx.Validate(ctx)
	if err != nil {
		logger.Error("validation failed with internal error", slog.String("command", "validate"), slog.String("error", err.Error()))
		return 1
	}

	if report.Valid() {
		logger.Info("validation passed",
			slog.String("data_dir", cfg.DataDir),
			slog.Int("entities", report.TotalEntities),
			slog.Int("artifacts", report.TotalArtifacts),
			slog.Int("audit_events", report.TotalAuditEvents),
		)
		if out != nil {
			_, _ = fmt.Fprintf(
				out,
				"OK: validated %d entities, %d artifacts, %d audit events (0 issues)\n",
				report.TotalEntities,
				report.TotalArtifacts,
				report.TotalAuditEvents,
			)
		}
		return 0
	}

	logger.Error("validation failed",
		slog.String("data_dir", cfg.DataDir),
		slog.Int("entities", report.TotalEntities),
		slog.Int("artifacts", report.TotalArtifacts),
		slog.Int("audit_events", report.TotalAuditEvents),
		slog.Int("issues", len(report.Issues)),
	)

	if out != nil {
		_, _ = fmt.Fprintf(
			out,
			"FAILED: found %d validation issue(s) across %d entities, %d artifacts, %d audit events:\n",
			len(report.Issues),
			report.TotalEntities,
			report.TotalArtifacts,
			report.TotalAuditEvents,
		)
		for _, iss := range report.Issues {
			loc := iss.FilePath
			if loc == "" {
				loc = iss.UID
			}
			if loc != "" {
				_, _ = fmt.Fprintf(out, "  - [%s] %s (%s): %s\n", iss.Category, loc, iss.Code, iss.Message)
			} else {
				_, _ = fmt.Fprintf(out, "  - [%s] (%s): %s\n", iss.Category, iss.Code, iss.Message)
			}
		}
	}

	return 1
}
