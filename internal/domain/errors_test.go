package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestAllNineDomainErrorCodes(t *testing.T) {
	expected := []ErrorCode{
		ErrCodeConflict,
		ErrCodeNotFound,
		ErrCodeAmbiguousSection,
		ErrCodeForbidden,
		ErrCodeInvalidTransition,
		ErrCodeImmutableEntity,
		ErrCodePreconditionFailed,
		ErrCodeValidationError,
		ErrCodeIndexDirty,
	}

	got := AllErrorCodes()
	if len(got) != 9 {
		t.Fatalf("expected 9 error codes, got %d", len(got))
	}

	for i, code := range expected {
		if got[i] != code {
			t.Errorf("code[%d] = %q, want %q", i, got[i], code)
		}
		if !code.IsValid() {
			t.Errorf("expected %q to be valid", code)
		}
	}

	if ErrorCode("UNKNOWN").IsValid() {
		t.Errorf("expected UNKNOWN error code to be invalid")
	}
}

func TestDomainErrorConstructorsAndJSON(t *testing.T) {
	cases := []struct {
		name         string
		err          *DomainError
		wantCode     ErrorCode
		requiredKeys []string
	}{
		{
			name:         "CONFLICT",
			err:          NewConflictError("scrolls:ticket:SCROLLS-001", "rev123", ""),
			wantCode:     ErrCodeConflict,
			requiredKeys: []string{"entity_uid", "current_revision"},
		},
		{
			name:         "NOT_FOUND",
			err:          NewNotFoundError("scrolls:ticket:SCROLLS-999", ""),
			wantCode:     ErrCodeNotFound,
			requiredKeys: []string{"target"},
		},
		{
			name:         "AMBIGUOUS_SECTION",
			err:          NewAmbiguousSectionError("Overview", 2, ""),
			wantCode:     ErrCodeAmbiguousSection,
			requiredKeys: []string{"heading", "occurrences"},
		},
		{
			name:         "FORBIDDEN",
			err:          NewForbiddenError(RoleAgent, "accept_adr", ""),
			wantCode:     ErrCodeForbidden,
			requiredKeys: []string{"role", "action"},
		},
		{
			name:         "INVALID_TRANSITION",
			err:          NewInvalidTransitionError("accepted", "proposed", []string{"superseded"}, ""),
			wantCode:     ErrCodeInvalidTransition,
			requiredKeys: []string{"from", "to", "allowed"},
		},
		{
			name:         "IMMUTABLE_ENTITY",
			err:          NewImmutableEntityError("scrolls:adr:ADR-001", "accepted", ""),
			wantCode:     ErrCodeImmutableEntity,
			requiredKeys: []string{"entity_uid", "status"},
		},
		{
			name:         "PRECONDITION_FAILED",
			err:          NewPreconditionFailedError("unmet_dependencies", map[string]any{"blocking_uids": []string{"scrolls:ticket:SCROLLS-001"}}, ""),
			wantCode:     ErrCodePreconditionFailed,
			requiredKeys: []string{"reason", "blocking_uids"},
		},
		{
			name:         "VALIDATION_ERROR",
			err:          NewValidationError("depends_on", "dependency_cycle", ""),
			wantCode:     ErrCodeValidationError,
			requiredKeys: []string{"field", "reason"},
		},
		{
			name:         "INDEX_DIRTY",
			err:          NewIndexDirtyError("sha256abc", ""),
			wantCode:     ErrCodeIndexDirty,
			requiredKeys: []string{"new_revision", "disk_saved"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q", tc.err.Code, tc.wantCode)
			}
			if tc.err.Error() == "" {
				t.Fatalf("Error() returned empty string")
			}

			for _, key := range tc.requiredKeys {
				if _, ok := tc.err.Details[key]; !ok {
					t.Errorf("missing expected detail key %q in %v", key, tc.err.Details)
				}
			}

			wrapped := fmt.Errorf("wrap: %w", tc.err)
			if !errors.Is(wrapped, &DomainError{Code: tc.wantCode}) {
				t.Errorf("errors.Is failed for code %q", tc.wantCode)
			}
			if errors.Is(wrapped, &DomainError{Code: ErrorCode("OTHER")}) {
				t.Errorf("errors.Is unexpectedly matched OTHER")
			}

			extracted, ok := AsDomainError(wrapped)
			if !ok || extracted.Code != tc.wantCode {
				t.Fatalf("AsDomainError failed: got (%v, %v)", extracted, ok)
			}
			if code, ok := ErrorCodeOf(wrapped); !ok || code != tc.wantCode {
				t.Fatalf("ErrorCodeOf = (%q, %v), want (%q, true)", code, ok, tc.wantCode)
			}

			raw, err := json.Marshal(tc.err)
			if err != nil {
				t.Fatalf("json.Marshal failed: %v", err)
			}
			var decoded DomainError
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("json.Unmarshal failed: %v", err)
			}
			if decoded.Code != tc.wantCode || decoded.Message != tc.err.Message {
				t.Errorf("JSON round-trip mismatch: got %+v", decoded)
			}
		})
	}
}

func TestErrorCodeOfNonDomainError(t *testing.T) {
	if _, ok := AsDomainError(errors.New("plain")); ok {
		t.Fatalf("expected false for non-domain error")
	}
	if _, ok := ErrorCodeOf(errors.New("plain")); ok {
		t.Fatalf("expected false for non-domain error")
	}
}
