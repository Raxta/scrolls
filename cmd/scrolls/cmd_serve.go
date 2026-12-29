package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/audit"
	"scrolls/internal/config"
	"scrolls/internal/lockmgr"
	"scrolls/internal/managed"
	"scrolls/internal/storage/artifacts"
	"scrolls/internal/storage/fsrepo"
	"scrolls/internal/storage/sqlite"
	"scrolls/internal/transport/httpapi"
	"scrolls/internal/transport/mcp"
	"scrolls/web"
)

func runServe(ctx context.Context, args []string, lookupEnv config.LookupEnvFunc, logger *slog.Logger) int {
	cfg, err := config.ParseServe(args, lookupEnv)
	if err != nil {
		logger.Error("invalid configuration", slog.String("command", "serve"), slog.String("error", err.Error()))
		return 1
	}

	// MkdirAll can create components that a later ".." would discard.
	cfg.DataDir, err = filepath.Abs(cfg.DataDir)
	if err != nil {
		logger.Error("failed to resolve data directory", slog.String("error", err.Error()))
		return 1
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		logger.Error("failed to create data directory", slog.String("error", err.Error()))
		return 1
	}
	return serveConfigured(ctx, cfg, "", logger, nil)
}

// Only the portable CLI may create the data directory. Managed starts must
// still match the selected directory after acquiring the writer lock.
func serveConfigured(ctx context.Context, cfg config.Config, dataIdentity string, logger *slog.Logger, child *managed.Child) (code int) {
	return serve(ctx, cfg, dataIdentity, logger, child, false)
}

func serve(ctx context.Context, cfg config.Config, dataIdentity string, logger *slog.Logger, child *managed.Child, trial bool) (code int) {
	lock, err := child.AcquireData(cfg.DataDir)
	if err != nil {
		logger.Error("failed to lock data directory", slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}
	defer func() {
		if err := lock.Close(); err != nil {
			logger.Error("failed to release data lock", slog.String("error", err.Error()))
			code = 1
		}
	}()
	cfg.DataDir = lock.Dir
	if dataIdentity != "" {
		id, err := managed.DataIdentity(lock.Dir)
		if err != nil || id != dataIdentity {
			logger.Error("the selected data directory is unavailable or has changed")
			return 1
		}
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		logger.Error("failed to bind listen address", slog.String("listen", cfg.Listen), slog.String("error", err.Error()))
		return 1
	}
	defer ln.Close()
	warnNetworkAccess(logger, ln.Addr())

	repo, err := fsrepo.New(cfg.DataDir)
	if err != nil {
		logger.Error("failed to initialize fs repository", slog.String("error", err.Error()))
		return 1
	}
	if err := repo.Init(); err != nil {
		logger.Error("failed to prepare data directory", slog.String("data_dir", cfg.DataDir), slog.String("error", err.Error()))
		return 1
	}

	vault, err := artifacts.NewVault(cfg.DataDir, cfg.MaxArtifactBytes())
	if err != nil {
		logger.Error("failed to initialize artifact vault", slog.String("error", err.Error()))
		return 1
	}

	dbPath := filepath.Join(cfg.DataDir, fsrepo.DirIndex, "index.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		logger.Error("failed to open sqlite index", slog.String("db_path", dbPath), slog.String("error", err.Error()))
		return 1
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Error("failed to close sqlite index", slog.String("error", err.Error()))
			code = 1
		}
	}()

	indexer, err := sqlite.NewIndexer(db, cfg.DataDir, sqlite.WithLogger(logger))
	if err != nil {
		logger.Error("failed to initialize indexer", slog.String("error", err.Error()))
		return 1
	}

	syncRes, err := indexer.SyncOnStartup(ctx)
	if err != nil {
		logger.Error("startup index sync failed", slog.String("error", err.Error()))
		return 1
	}
	logger.Info("startup index sync completed",
		slog.Int("indexed", syncRes.Indexed),
		slog.Int("skipped_unchanged", syncRes.SkippedUnchanged),
		slog.Int("deleted", syncRes.Deleted),
		slog.Int("artifacts", syncRes.ArtifactsIndexed),
		slog.Int("audit_events", syncRes.AuditEventsReplayed),
		slog.Int("validation_errors", syncRes.ValidationErrors),
		slog.Int64("duration_ms", syncRes.Duration.Milliseconds()),
	)

	if child != nil && syncRes.ValidationErrors != 0 {
		logger.Error("managed startup requires a valid data directory. Run scrolls validate")
		return 1
	}
	if err := repo.InitCounters(); err != nil {
		logger.Error("failed to initialize entity sequence counters", slog.String("error", err.Error()))
		return 1
	}

	auditLog, err := audit.NewLogger(ctx, cfg.DataDir, db)
	if err != nil {
		logger.Error("failed to initialize audit logger", slog.String("error", err.Error()))
		return 1
	}

	eventBus := audit.NewEventBus(0)
	defer eventBus.Close()

	svc, err := app.NewService(app.Config{
		Repo:     repo,
		Vault:    vault,
		DB:       db,
		Indexer:  indexer,
		Locks:    lockmgr.New(),
		AuditLog: auditLog,
		Events:   eventBus,
		Logger:   logger,
	})
	if err != nil {
		logger.Error("failed to initialize application service", slog.String("error", err.Error()))
		return 1
	}

	indexer.StartDirtyWorker(ctx)
	defer indexer.StopDirtyWorker()

	mcpServer, err := mcp.NewServer(mcp.Config{
		Service:       svc,
		ServerVersion: version,
		HarnessToken:  cfg.HarnessToken,
		AgentToken:    cfg.AgentToken,
		Logger:        logger,
	})
	if err != nil {
		logger.Error("failed to initialize MCP server", slog.String("error", err.Error()))
		return 1
	}

	staticFS, err := web.DistFS()
	if err != nil {
		logger.Error("failed to load embedded web assets", slog.String("error", err.Error()))
		return 1
	}

	apiRouter, err := httpapi.NewRouter(httpapi.Config{
		Service:      svc,
		HarnessToken: cfg.HarnessToken,
		AgentToken:   cfg.AgentToken,
		StaticFS:     staticFS,
		Logger:       logger,
	})
	if err != nil {
		logger.Error("failed to initialize HTTP API router", slog.String("error", err.Error()))
		return 1
	}

	mux := http.NewServeMux()
	mcpServer.RegisterRoutes(mux)
	apiRouter.RegisterRoutes(mux)
	if trial {
		defer mcpServer.Wait()
		defer mcpServer.BeginShutdown()
		return checkTrial(ctx, mux, cfg)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	var stop <-chan struct{}
	var admitted atomic.Bool
	streams, endStreams := context.WithCancel(ctx)
	defer endStreams()
	if child != nil {
		stop = child.StopRequested()
		// The SDK's standalone GET stream can outlive every request.
		// Disconnect streams without canceling accepted writes.
		srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !admitted.Load() && (r.Method != http.MethodGet || r.URL.Path != "/api/v1/health") {
				http.Error(w, "server is starting", http.StatusServiceUnavailable)
				return
			}
			if streams.Err() != nil {
				http.Error(w, "server is stopping", http.StatusServiceUnavailable)
				return
			}
			if r.Method == http.MethodGet && (r.URL.Path == mcp.PathAgent || r.URL.Path == mcp.PathHarness) {
				stream, cancel := context.WithCancel(r.Context())
				defer cancel()
				defer context.AfterFunc(streams, cancel)()
				r = r.WithContext(stream)
			}
			mux.ServeHTTP(w, r)
		})
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting scrolls server",
			slog.String("listen", ln.Addr().String()),
			slog.String("data_dir", cfg.DataDir),
			slog.Int("max_artifact_mb", cfg.MaxArtifactMB),
		)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	if child != nil {
		if err := managed.CheckReadiness(ctx, ln.Addr().String()); err != nil {
			logger.Error("managed server readiness check failed")
			_ = srv.Close()
			return 1
		}
		if err := child.Ready(ln.Addr().String()); err != nil {
			logger.Error("managed startup was not acknowledged")
			_ = srv.Close()
			return 1
		}
		admitted.Store(true)
		if err := child.Running(); err != nil {
			logger.Error("cannot publish running state")
			_ = srv.Close()
			return 1
		}
	}
	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			logger.Error("server stopped with error", slog.String("error", serveErr.Error()))
			return 1
		}
		return 0
	case <-ctx.Done():
	case <-stop:
	}
	logger.Info("shutdown signal received, stopping server")
	shutdownCtx := context.Background()
	if child != nil {
		// Only the stop command times out. Keep the data and process locks
		// until every operation is finished, even if the caller goes away.
		endStreams()
		mcpServer.BeginShutdown()
		defer mcpServer.Wait()
		if err := child.Stopping(); err != nil {
			logger.Error("cannot publish stopping state")
		}
	} else {
		var cancel context.CancelFunc
		shutdownCtx, cancel = context.WithTimeout(shutdownCtx, shutdownTimeout)
		defer cancel()
	}
	eventBus.Close()
	if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
		logger.Error("graceful shutdown failed", slog.String("error", shutdownErr.Error()))
		return 1
	}
	if serveErr := <-errCh; serveErr != nil {
		logger.Error("server exited with error", slog.String("error", serveErr.Error()))
		return 1
	}
	logger.Info("server stopped cleanly")
	return 0
}

// Inspect the bound address so hostnames and wildcard listeners use the actual IP.
func warnNetworkAccess(logger *slog.Logger, addr net.Addr) {
	if tcp, ok := addr.(*net.TCPAddr); ok && tcp.IP.IsLoopback() {
		return
	}
	logger.Warn("non-loopback HTTP listener: anyone who can reach this port can read the Web UI, REST API, audit log, SSE events and attachments without a token. HTTP is unencrypted. Use --listen 127.0.0.1:8080 for local access.",
		slog.String("listen", addr.String()))
}
