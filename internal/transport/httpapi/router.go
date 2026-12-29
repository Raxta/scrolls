package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

const (
	defaultSSEHeartbeatInterval = 25 * time.Second
	maxAdminBodyBytes           = 64 * 1024
)

// Config holds dependencies and settings for the Read-Only REST API, SSE stream,
// admin reindex endpoint, and embedded SPA server.
type Config struct {
	Service              *app.AppService
	HarnessToken         string
	AgentToken           string
	StaticFS             fs.FS
	Logger               *slog.Logger
	SSEHeartbeatInterval time.Duration
}

// Router serves /api/v1/*, /admin/reindex, and optional SPA fallback routes.
type Router struct {
	svc               *app.AppService
	harnessToken      string
	agentToken        string
	staticFS          fs.FS
	logger            *slog.Logger
	heartbeatInterval time.Duration
	mux               *http.ServeMux
}

// NewRouter constructs a Router and registers all HTTP API, SSE, admin, and SPA routes.
func NewRouter(cfg Config) (*Router, error) {
	if cfg.Service == nil {
		return nil, domain.NewValidationError("service", "nil", "app service must not be nil")
	}
	harnessToken := strings.TrimSpace(cfg.HarnessToken)
	if harnessToken == "" {
		return nil, domain.NewValidationError("harness_token", "empty", "harness token must not be empty")
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	heartbeat := cfg.SSEHeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = defaultSSEHeartbeatInterval
	}

	r := &Router{
		svc:               cfg.Service,
		harnessToken:      harnessToken,
		agentToken:        strings.TrimSpace(cfg.AgentToken),
		staticFS:          cfg.StaticFS,
		logger:            logger,
		heartbeatInterval: heartbeat,
		mux:               http.NewServeMux(),
	}
	r.RegisterRoutes(r.mux)
	return r, nil
}

// ServeHTTP implements http.Handler.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt.mux.ServeHTTP(w, r)
}

// RegisterRoutes mounts all REST API, artifact, SSE, admin, and SPA routes on mux.
func (rt *Router) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/projects", rt.handleListProjects)
	mux.HandleFunc("GET /api/v1/projects/{id}/entities", rt.handleListProjectEntities)
	mux.HandleFunc("GET /api/v1/projects/{id}/doc-versions", rt.handleListDocVersions)
	mux.HandleFunc("GET /api/v1/projects/{id}/doc-versions/{version_id}", rt.handleGetDocVersion)
	mux.HandleFunc("GET /api/v1/projects/{id}/doc-versions/diff", rt.handleDiffDocVersions)
	mux.HandleFunc("GET /api/v1/projects/{id}/epics", rt.handleListEpics)
	mux.HandleFunc("GET /api/v1/projects/{id}/epics/{epic_id}/context", rt.handleGetEpicContext)
	mux.HandleFunc("GET /api/v1/projects/{id}/aliases", rt.handleListAliases)
	mux.HandleFunc("GET /api/v1/projects/{id}/broken-links", rt.handleListBrokenLinks)
	mux.HandleFunc("POST /api/v1/resolve", rt.handleResolveLinks)
	mux.HandleFunc("GET /api/v1/entities/{uid...}", rt.handleGetEntity)
	mux.HandleFunc("GET /api/v1/artifacts/{artifact_id}", rt.handleGetArtifact)
	mux.HandleFunc("GET /api/v1/artifacts/{artifact_id}/content", rt.handleGetArtifactContent)
	mux.HandleFunc("GET /api/v1/search", rt.handleSearch)
	mux.HandleFunc("GET /api/v1/audit", rt.handleListAudit)
	mux.HandleFunc("GET /api/v1/health", rt.handleHealth)
	mux.HandleFunc("GET /api/v1/events", rt.handleEvents)

	mux.Handle("POST /admin/reindex", rt.requireHarnessBearer(http.HandlerFunc(rt.handleAdminReindex)))

	if rt.staticFS != nil {
		mux.Handle("/", newSPAHandler(rt.staticFS))
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusNotFound, errorResponse{
				Code:    string(domain.ErrCodeNotFound),
				Message: "endpoint not found",
			})
		})
	}
}

type adminReindexRequest struct {
	Actor string `json:"actor,omitempty"`
	RunID string `json:"run_id,omitempty"`
}

type adminReindexResponse struct {
	Status              string `json:"status"`
	Indexed             int    `json:"indexed"`
	SkippedUnchanged    int    `json:"skipped_unchanged"`
	Deleted             int    `json:"deleted"`
	ArtifactsIndexed    int    `json:"artifacts_indexed"`
	AuditEventsReplayed int    `json:"audit_events_replayed"`
	ValidationErrors    int    `json:"validation_errors"`
	DurationMS          int64  `json:"duration_ms"`
}

func (rt *Router) handleAdminReindex(w http.ResponseWriter, r *http.Request) {
	actor := "admin"
	runID := "admin-reindex"

	if r.Body != nil {
		limited := io.LimitReader(r.Body, maxAdminBodyBytes)
		body, err := io.ReadAll(limited)
		if err != nil {
			rt.writeError(w, domain.NewValidationError("body", "read_failed", fmt.Sprintf("failed to read request body: %v", err)))
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			var req adminReindexRequest
			if err := json.Unmarshal(body, &req); err != nil {
				rt.writeError(w, domain.NewValidationError("body", "invalid_json", fmt.Sprintf("invalid JSON body: %v", err)))
				return
			}
			if a := strings.TrimSpace(req.Actor); a != "" {
				actor = a
			}
			if rid := strings.TrimSpace(req.RunID); rid != "" {
				runID = rid
			}
		}
	}

	res, err := rt.svc.FullReindex(r.Context(), app.Caller{
		Role:  domain.RoleHarness,
		Actor: actor,
		RunID: runID,
	})
	if err != nil {
		rt.writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, adminReindexResponse{
		Status:              "ok",
		Indexed:             res.Indexed,
		SkippedUnchanged:    res.SkippedUnchanged,
		Deleted:             res.Deleted,
		ArtifactsIndexed:    res.ArtifactsIndexed,
		AuditEventsReplayed: res.AuditEventsReplayed,
		ValidationErrors:    res.ValidationErrors,
		DurationMS:          res.Duration.Milliseconds(),
	})
}

func (rt *Router) requireHarnessBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := extractBearerToken(r.Header.Get("Authorization"))
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="scrolls-admin"`)
			writeJSON(w, http.StatusUnauthorized, errorResponse{
				Code:    "UNAUTHORIZED",
				Message: "missing or malformed Authorization Bearer token",
			})
			return
		}

		if constantTimeTokenEqual(token, rt.harnessToken) {
			next.ServeHTTP(w, r)
			return
		}

		if rt.agentToken != "" && constantTimeTokenEqual(token, rt.agentToken) {
			de := domain.NewForbiddenError(
				domain.RoleAgent,
				"admin_reindex",
				"token for role \"agent\" is not authorized for admin endpoints",
			)
			writeJSON(w, http.StatusForbidden, errorResponse{
				Code:    string(de.Code),
				Message: de.Message,
				Details: de.Details,
			})
			return
		}

		w.Header().Set("WWW-Authenticate", `Bearer realm="scrolls-admin"`)
		writeJSON(w, http.StatusUnauthorized, errorResponse{
			Code:    "UNAUTHORIZED",
			Message: "invalid Bearer token",
		})
	})
}

func extractBearerToken(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", false
	}
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	return token, true
}

func constantTimeTokenEqual(provided, expected string) bool {
	if provided == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

type errorResponse struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (rt *Router) writeError(w http.ResponseWriter, err error) {
	if de, ok := domain.AsDomainError(err); ok {
		writeJSON(w, statusCodeForDomainError(de.Code), errorResponse{
			Code:    string(de.Code),
			Message: de.Message,
			Details: de.Details,
		})
		return
	}

	if errors.Is(err, context.Canceled) {
		return
	}

	rt.logger.Error("httpapi internal error", slog.String("error", err.Error()))
	writeJSON(w, http.StatusInternalServerError, errorResponse{
		Code:    "INTERNAL_ERROR",
		Message: "internal server error",
	})
}

func statusCodeForDomainError(code domain.ErrorCode) int {
	switch code {
	case domain.ErrCodeValidationError:
		return http.StatusBadRequest
	case domain.ErrCodeForbidden:
		return http.StatusForbidden
	case domain.ErrCodeNotFound:
		return http.StatusNotFound
	case domain.ErrCodeConflict,
		domain.ErrCodeAmbiguousSection,
		domain.ErrCodeInvalidTransition,
		domain.ErrCodeImmutableEntity:
		return http.StatusConflict
	case domain.ErrCodePreconditionFailed:
		return http.StatusPreconditionFailed
	case domain.ErrCodeIndexDirty:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func parseOptionalIntQuery(r *http.Request, key string) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0, nil
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return 0, domain.NewValidationError(key, "invalid_integer", fmt.Sprintf("query parameter %q must be an integer", key))
	}
	if val < 0 {
		return 0, domain.NewValidationError(key, "negative", fmt.Sprintf("query parameter %q must be non-negative", key))
	}
	return val, nil
}

func parseOptionalInt64Query(r *http.Request, key string) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0, nil
	}
	val, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, domain.NewValidationError(key, "invalid_integer", fmt.Sprintf("query parameter %q must be an integer", key))
	}
	if val < 0 {
		return 0, domain.NewValidationError(key, "negative", fmt.Sprintf("query parameter %q must be non-negative", key))
	}
	return val, nil
}
