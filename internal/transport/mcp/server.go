package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"scrolls/internal/app"
	"scrolls/internal/domain"
)

const (
	// PathHarness is the Streamable HTTP endpoint for the orchestrator (harness) role.
	PathHarness = "/mcp/harness"
	// PathAgent is the Streamable HTTP endpoint for the executor (agent) role.
	PathAgent = "/mcp/agent"

	defaultServerVersion = "0.1.0"
)

// Config holds the dependencies and credentials required to construct the dual-contour MCP servers.
type Config struct {
	Service               *app.AppService
	HarnessToken          string
	AgentToken            string
	Logger                *slog.Logger
	ServerVersion         string
	StreamableHTTPOptions *sdkmcp.StreamableHTTPOptions
}

// Server manages two isolated Streamable HTTP MCP servers (/mcp/harness and /mcp/agent)
// protected by constant-time Bearer token middleware.
type Server struct {
	svc            *app.AppService
	logger         *slog.Logger
	harnessMCP     *sdkmcp.Server
	agentMCP       *sdkmcp.Server
	harnessHandler http.Handler
	agentHandler   http.Handler
	mu             sync.Mutex
	stopping       bool
	active         sync.WaitGroup
}

// MCP can keep processing a request after its HTTP client disconnects.
// Stop admitting calls before HTTP shutdown, then wait before closing SQLite.
func (s *Server) BeginShutdown() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
}

func (s *Server) Wait() { s.active.Wait() }

func (s *Server) track(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
	return func(ctx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			return nil, errors.New("server is stopping")
		}
		s.active.Add(1)
		s.mu.Unlock()
		defer s.active.Done()
		return next(ctx, method, req)
	}
}

// NewServer constructs and wires both isolated MCP servers and their Bearer-protected HTTP handlers.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Service == nil {
		return nil, domain.NewValidationError("service", "nil", "app service must not be nil")
	}
	harnessToken := strings.TrimSpace(cfg.HarnessToken)
	agentToken := strings.TrimSpace(cfg.AgentToken)
	if harnessToken == "" {
		return nil, domain.NewValidationError("harness_token", "empty", "harness token must not be empty")
	}
	if agentToken == "" {
		return nil, domain.NewValidationError("agent_token", "empty", "agent token must not be empty")
	}
	if harnessToken == agentToken {
		return nil, domain.NewValidationError("tokens", "equal", "harness_token and agent_token must not be equal")
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	version := strings.TrimSpace(cfg.ServerVersion)
	if version == "" {
		version = defaultServerVersion
	}

	harnessMCP := sdkmcp.NewServer(
		&sdkmcp.Implementation{
			Name:    "scrolls-harness",
			Version: version,
		},
		&sdkmcp.ServerOptions{
			Logger: logger,
		},
	)
	agentMCP := sdkmcp.NewServer(
		&sdkmcp.Implementation{
			Name:    "scrolls-agent",
			Version: version,
		},
		&sdkmcp.ServerOptions{
			Logger: logger,
		},
	)

	// Register read-only tools on both servers.
	registerReadTools(harnessMCP, cfg.Service)
	registerReadTools(agentMCP, cfg.Service)
	registerLinkTools(harnessMCP, cfg.Service, domain.RoleHarness)
	registerLinkTools(agentMCP, cfg.Service, domain.RoleAgent)

	// Register project, ticket, and artifact tools according to role contour.
	registerProjectTools(harnessMCP, cfg.Service, domain.RoleHarness)
	registerEpicTools(harnessMCP, cfg.Service)
	agentMCP.AddReceivingMiddleware(restrictAgentEpicWrites)
	registerTicketTools(harnessMCP, cfg.Service, domain.RoleHarness)
	registerTicketTools(agentMCP, cfg.Service, domain.RoleAgent)

	// Register ADR, documentation, and batch migration tools according to role contour.
	registerADRTools(harnessMCP, cfg.Service, domain.RoleHarness)
	registerADRTools(agentMCP, cfg.Service, domain.RoleAgent)
	registerDocTools(harnessMCP, cfg.Service, domain.RoleHarness)
	registerDocTools(agentMCP, cfg.Service, domain.RoleAgent)
	registerBatchTools(harnessMCP, cfg.Service, domain.RoleHarness)

	// Register read-only MCP Resource Templates on both servers.
	registerResources(harnessMCP, cfg.Service)
	registerResources(agentMCP, cfg.Service)

	var httpOpts *sdkmcp.StreamableHTTPOptions
	if cfg.StreamableHTTPOptions != nil {
		copied := *cfg.StreamableHTTPOptions
		if copied.Logger == nil {
			copied.Logger = logger
		}
		httpOpts = &copied
	} else {
		httpOpts = &sdkmcp.StreamableHTTPOptions{
			Logger: logger,
		}
	}

	rawHarness := sdkmcp.NewStreamableHTTPHandler(func(_ *http.Request) *sdkmcp.Server {
		return harnessMCP
	}, httpOpts)
	rawAgent := sdkmcp.NewStreamableHTTPHandler(func(_ *http.Request) *sdkmcp.Server {
		return agentMCP
	}, httpOpts)

	harnessAuth := NewBearerAuthMiddleware(AuthConfig{
		ExpectedRole: domain.RoleHarness,
		HarnessToken: harnessToken,
		AgentToken:   agentToken,
	})
	agentAuth := NewBearerAuthMiddleware(AuthConfig{
		ExpectedRole: domain.RoleAgent,
		HarnessToken: harnessToken,
		AgentToken:   agentToken,
	})

	server := &Server{
		svc:            cfg.Service,
		logger:         logger,
		harnessMCP:     harnessMCP,
		agentMCP:       agentMCP,
		harnessHandler: harnessAuth(rawHarness),
		agentHandler:   agentAuth(rawAgent),
	}
	harnessMCP.AddReceivingMiddleware(server.track)
	agentMCP.AddReceivingMiddleware(server.track)
	return server, nil
}

// HarnessHandler returns the Bearer-protected Streamable HTTP handler for /mcp/harness.
func (s *Server) HarnessHandler() http.Handler {
	return s.harnessHandler
}

// AgentHandler returns the Bearer-protected Streamable HTTP handler for /mcp/agent.
func (s *Server) AgentHandler() http.Handler {
	return s.agentHandler
}

// HarnessMCPServer returns the underlying MCP Server instance for the harness role.
func (s *Server) HarnessMCPServer() *sdkmcp.Server {
	return s.harnessMCP
}

// AgentMCPServer returns the underlying MCP Server instance for the agent role.
func (s *Server) AgentMCPServer() *sdkmcp.Server {
	return s.agentMCP
}

// RegisterRoutes mounts /mcp/harness and /mcp/agent on mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle(PathHarness, s.harnessHandler)
	mux.Handle(PathAgent, s.agentHandler)
}

// registerTool registers a typed MCP tool whose JSON Schema is inferred from In, while
// returning all validation and domain errors as structured DomainError JSON with isError: true.
func registerTool[In any](s *sdkmcp.Server, name, description string, fn func(context.Context, In) (any, error)) {
	schema, err := jsonschema.For[In](&jsonschema.ForOptions{
		TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[optionalString](): {Types: []string{"string", "null"}},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("mcp registerTool %q: infer schema: %v", name, err))
	}
	var validate func([]byte) error
	switch domain.Action(name) {
	case domain.ActionStageDocRestore:
		schema.OneOf = []*jsonschema.Schema{
			{Required: []string{"uid", "version_id", "expected_revision"}, Not: &jsonschema.Schema{Required: []string{"source_operation_id"}}},
			{Required: []string{"source_operation_id"}, Not: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
				{Required: []string{"uid"}}, {Required: []string{"version_id"}}, {Required: []string{"expected_revision"}},
			}}},
		}
		validate = docBatchWriteValidator(schema)
	case domain.ActionStageDocBatch, domain.ActionCancelDocBatch, domain.ActionPublishDocBatch:
		validate = docBatchWriteValidator(schema)
	}

	s.AddTool(&sdkmcp.Tool{
		Name:        name,
		Description: description,
		InputSchema: schema,
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		var in In
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 && string(req.Params.Arguments) != "null" {
			if validate != nil {
				if err := validate(req.Params.Arguments); err != nil {
					return toolErrorResult(name, err), nil
				}
			}
			if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
				return toolErrorResult(name, domain.NewValidationError(
					"arguments",
					"invalid_json",
					fmt.Sprintf("failed to parse arguments for %s: %v", name, err),
				)), nil
			}
			// Unknown fields are ignored by json.Unmarshal. Never let a request
			// for maintenance silently run an ordinary write such as unarchiving.
			if schema.Properties["run_id"] != nil && schema.Properties["maintenance"] == nil {
				var flags struct {
					Maintenance bool `json:"maintenance"`
				}
				if err := json.Unmarshal(req.Params.Arguments, &flags); err != nil || flags.Maintenance {
					return toolErrorResult(name, domain.NewValidationError("maintenance", "maintenance_not_allowed", "this tool does not support maintenance")), nil
				}
			}
		}

		out, err := fn(ctx, in)
		if err != nil {
			return toolErrorResult(name, err), nil
		}

		data, err := json.Marshal(out)
		if err != nil {
			return toolErrorResult(name, domain.NewError(
				domain.ErrorCode("INTERNAL_ERROR"),
				fmt.Sprintf("failed to encode response for %s: %v", name, err),
				nil,
			)), nil
		}

		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{
				&sdkmcp.TextContent{Text: string(data)},
			},
		}, nil
	})
}

func toolErrorResult(name string, err error) *sdkmcp.CallToolResult {
	de, ok := domain.AsDomainError(err)
	if !ok {
		de = &domain.DomainError{
			Code:    domain.ErrorCode("INTERNAL_ERROR"),
			Message: err.Error(),
		}
	}
	switch domain.Action(name) {
	case domain.ActionCreateEpic, domain.ActionUpdateEpic, domain.ActionUpdateEpicStatus:
		// A revision conflict or invalid transition can have no blocking entities.
		details := map[string]any{"reason": strings.ToLower(string(de.Code)), "blocking_uids": []string{}}
		maps.Copy(details, de.Details)
		de = domain.NewError(de.Code, de.Message, details)
	}
	payload, marshalErr := json.Marshal(de)
	if marshalErr != nil {
		payload = []byte(fmt.Sprintf(`{"code":"INTERNAL_ERROR","message":%q}`, err.Error()))
	}
	return &sdkmcp.CallToolResult{
		IsError: true,
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: string(payload)},
		},
	}
}

func makeCaller(role domain.Role, actor, runID string) (app.Caller, error) {
	c := app.Caller{
		Role:  role,
		Actor: strings.TrimSpace(actor),
		RunID: strings.TrimSpace(runID),
	}
	if err := c.Validate(); err != nil {
		return app.Caller{}, err
	}
	return c, nil
}

// DryRunEnvelope wraps the preview payload of any mutating MCP tool invoked with dry_run: true
// so orchestrators and automated safety monitors can unambiguously distinguish previews from persisted writes.
type DryRunEnvelope struct {
	DryRun    bool `json:"dry_run"`
	Persisted bool `json:"persisted"`
	Result    any  `json:"result"`
}

func wrapDryRun(dryRun bool, out any, err error) (any, error) {
	if err != nil || !dryRun {
		return out, err
	}
	return DryRunEnvelope{
		DryRun:    true,
		Persisted: false,
		Result:    out,
	}, nil
}

func requireExpectedRevision(expectedRevision string) (string, error) {
	rev := strings.TrimSpace(expectedRevision)
	if rev == "" {
		return "", domain.NewValidationError("expected_revision", "empty", "expected_revision must not be empty")
	}
	return rev, nil
}

func parseOptionalRFC3339(field, raw string) (*time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if ts, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		utc := ts.UTC()
		return &utc, nil
	}
	if ts, err := time.Parse(time.RFC3339, trimmed); err == nil {
		utc := ts.UTC()
		return &utc, nil
	}
	return nil, domain.NewValidationError(field, "invalid_timestamp", fmt.Sprintf("%s %q must be a valid RFC3339 timestamp", field, raw))
}
