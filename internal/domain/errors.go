package domain

import (
	"errors"
	"fmt"
)

// ErrorCode represents a standardized machine-readable Scrolls domain error code.
type ErrorCode string

const (
	ErrCodeConflict           ErrorCode = "CONFLICT"
	ErrCodeNotFound           ErrorCode = "NOT_FOUND"
	ErrCodeAmbiguousSection   ErrorCode = "AMBIGUOUS_SECTION"
	ErrCodeForbidden          ErrorCode = "FORBIDDEN"
	ErrCodeInvalidTransition  ErrorCode = "INVALID_TRANSITION"
	ErrCodeImmutableEntity    ErrorCode = "IMMUTABLE_ENTITY"
	ErrCodePreconditionFailed ErrorCode = "PRECONDITION_FAILED"
	ErrCodeValidationError    ErrorCode = "VALIDATION_ERROR"
	ErrCodeIndexDirty         ErrorCode = "INDEX_DIRTY"
)

// AllErrorCodes returns all 9 standardized domain error codes.
func AllErrorCodes() []ErrorCode {
	return []ErrorCode{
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
}

// IsValid reports whether the error code is one of the 9 known domain error codes.
func (c ErrorCode) IsValid() bool {
	switch c {
	case ErrCodeConflict,
		ErrCodeNotFound,
		ErrCodeAmbiguousSection,
		ErrCodeForbidden,
		ErrCodeInvalidTransition,
		ErrCodeImmutableEntity,
		ErrCodePreconditionFailed,
		ErrCodeValidationError,
		ErrCodeIndexDirty:
		return true
	default:
		return false
	}
}

// DomainError is the unified typed error returned by domain, storage, and application layers
// and serialized into MCP and HTTP API responses.
type DomainError struct {
	Code    ErrorCode      `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Error implements the standard error interface.
func (e *DomainError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Is allows errors.Is comparisons against another *DomainError by Code.
func (e *DomainError) Is(target error) bool {
	if e == nil {
		return target == nil
	}
	t, ok := target.(*DomainError)
	if !ok || t == nil {
		return false
	}
	return e.Code == t.Code
}

// NewError creates a DomainError with the given code, message, and optional details.
func NewError(code ErrorCode, message string, details map[string]any) *DomainError {
	return &DomainError{
		Code:    code,
		Message: message,
		Details: details,
	}
}

// AsDomainError extracts a *DomainError from an error chain.
func AsDomainError(err error) (*DomainError, bool) {
	var de *DomainError
	if errors.As(err, &de) {
		return de, true
	}
	return nil, false
}

// ErrorCodeOf returns the ErrorCode if err wraps a *DomainError.
func ErrorCodeOf(err error) (ErrorCode, bool) {
	de, ok := AsDomainError(err)
	if !ok {
		return "", false
	}
	return de.Code, true
}

// NewConflictError builds a CONFLICT error for optimistic locking revision mismatches.
func NewConflictError(entityUID, currentRevision, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("revision conflict for %s", entityUID)
	}
	return NewError(ErrCodeConflict, message, map[string]any{
		"entity_uid":       entityUID,
		"current_revision": currentRevision,
	})
}

// NewNotFoundError builds a NOT_FOUND error for missing projects, entities, sections, or artifacts.
func NewNotFoundError(target, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("target not found: %s", target)
	}
	return NewError(ErrCodeNotFound, message, map[string]any{
		"target": target,
	})
}

// NewAmbiguousSectionError builds an AMBIGUOUS_SECTION error when multiple document headings match.
func NewAmbiguousSectionError(heading string, occurrences int, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("heading %q matched %d sections", heading, occurrences)
	}
	return NewError(ErrCodeAmbiguousSection, message, map[string]any{
		"heading":     heading,
		"occurrences": occurrences,
	})
}

// NewForbiddenError builds a FORBIDDEN error when a role is not permitted to perform an action.
func NewForbiddenError(role Role, action, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("role %q is not allowed to perform %s", role, action)
	}
	return NewError(ErrCodeForbidden, message, map[string]any{
		"role":   string(role),
		"action": action,
		"reason": "role_not_allowed",
	})
}

// NewInvalidTransitionError builds an INVALID_TRANSITION error for disallowed FSM transitions.
func NewInvalidTransitionError(from, to string, allowed []string, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("transition from %q to %q is not allowed", from, to)
	}
	allowedCopy := make([]string, len(allowed))
	copy(allowedCopy, allowed)
	return NewError(ErrCodeInvalidTransition, message, map[string]any{
		"from":    from,
		"to":      to,
		"allowed": allowedCopy,
	})
}

// NewImmutableEntityError builds an IMMUTABLE_ENTITY error when attempting to modify a frozen entity.
func NewImmutableEntityError(entityUID, status, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("entity %s in status %q is immutable", entityUID, status)
	}
	return NewError(ErrCodeImmutableEntity, message, map[string]any{
		"entity_uid": entityUID,
		"status":     status,
	})
}

// NewPreconditionFailedError builds a PRECONDITION_FAILED error with a reason and optional details.
func NewPreconditionFailedError(reason string, details map[string]any, message string) *DomainError {
	merged := make(map[string]any, len(details)+1)
	for k, v := range details {
		merged[k] = v
	}
	merged["reason"] = reason
	if message == "" {
		message = fmt.Sprintf("precondition failed: %s", reason)
	}
	return NewError(ErrCodePreconditionFailed, message, merged)
}

// NewValidationError builds a VALIDATION_ERROR for invalid fields, cycles, slugs, or paths.
func NewValidationError(field, reason, message string) *DomainError {
	if message == "" {
		message = fmt.Sprintf("validation error on %s: %s", field, reason)
	}
	return NewError(ErrCodeValidationError, message, map[string]any{
		"field":  field,
		"reason": reason,
	})
}

// NewIndexDirtyError builds an INDEX_DIRTY error when a file was saved to disk but SQLite indexing failed.
func NewIndexDirtyError(newRevision, message string) *DomainError {
	if message == "" {
		message = "file saved to disk, but index update is pending background retry"
	}
	return NewError(ErrCodeIndexDirty, message, map[string]any{
		"new_revision": newRevision,
		"disk_saved":   true,
	})
}
