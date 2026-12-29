package mcp

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"scrolls/internal/domain"
)

// AuthConfig configures constant-time Bearer token validation for an MCP endpoint.
type AuthConfig struct {
	ExpectedRole domain.Role
	HarnessToken string
	AgentToken   string
}

type authErrorResponse struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// NewBearerAuthMiddleware enforces Bearer token authentication on all interfaces (including 127.0.0.1).
//
// Status code behavior:
//   - Missing, malformed, or unknown token -> 401 Unauthorized.
//   - Valid token belonging to the opposite role -> 403 Forbidden.
//   - Valid token matching ExpectedRole -> forwards to next.
func NewBearerAuthMiddleware(cfg AuthConfig) func(http.Handler) http.Handler {
	expectedToken := cfg.HarnessToken
	otherToken := cfg.AgentToken
	otherRole := domain.RoleAgent
	if cfg.ExpectedRole == domain.RoleAgent {
		expectedToken = cfg.AgentToken
		otherToken = cfg.HarnessToken
		otherRole = domain.RoleHarness
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := extractBearerToken(r.Header.Get("Authorization"))
			if !ok {
				writeAuthError(w, http.StatusUnauthorized, true, authErrorResponse{
					Code:    "UNAUTHORIZED",
					Message: "missing or malformed Authorization Bearer token",
				})
				return
			}

			matchesExpected := constantTimeTokenEqual(token, expectedToken)
			matchesOther := constantTimeTokenEqual(token, otherToken)

			if matchesExpected {
				next.ServeHTTP(w, r)
				return
			}
			if matchesOther {
				de := domain.NewForbiddenError(
					otherRole,
					"mcp_endpoint",
					fmt.Sprintf("token for role %q is not authorized for the %s MCP endpoint", otherRole, cfg.ExpectedRole),
				)
				writeAuthError(w, http.StatusForbidden, false, authErrorResponse{
					Code:    string(de.Code),
					Message: de.Message,
					Details: de.Details,
				})
				return
			}

			writeAuthError(w, http.StatusUnauthorized, true, authErrorResponse{
				Code:    "UNAUTHORIZED",
				Message: "invalid Bearer token",
			})
		})
	}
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
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func writeAuthError(w http.ResponseWriter, status int, includeChallenge bool, payload authErrorResponse) {
	if includeChallenge {
		w.Header().Set("WWW-Authenticate", `Bearer realm="scrolls-mcp"`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
