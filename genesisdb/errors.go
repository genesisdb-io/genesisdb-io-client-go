package genesisdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Error is a non-2xx answer from GenesisDB.
type Error struct {
	// Operation names the client method, for example "commit".
	Operation string
	// Status is the HTTP status code.
	Status int
	// Body is the response body, usually a one-line message.
	Body string
}

func (e *Error) Error() string {
	body := strings.TrimSpace(e.Body)
	if body == "" {
		body = http.StatusText(e.Status)
	}
	return fmt.Sprintf("genesisdb %s: %d %s", e.Operation, e.Status, body)
}

// PreconditionFailedError reports a commit that was rejected because a
// precondition did not hold (412). Nothing was written.
type PreconditionFailedError struct {
	// Response is the underlying HTTP error with status 412.
	Response Error
	// Type is the precondition type that failed, for example "isSubjectNew".
	Type string
	// Reason is the server's explanation.
	Reason string
}

func (e *PreconditionFailedError) Error() string {
	if e.Type != "" {
		return fmt.Sprintf("genesisdb %s: precondition %s failed: %s", e.Response.Operation, e.Type, e.Reason)
	}
	return e.Response.Error()
}

func newPreconditionFailedError(base Error) *PreconditionFailedError {
	failed := &PreconditionFailedError{Response: base, Reason: strings.TrimSpace(base.Body)}
	var parsed struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(base.Body), &parsed) == nil {
		failed.Type = parsed.Type
		if parsed.Message != "" {
			failed.Reason = parsed.Message
		}
	}
	return failed
}

// Unwrap lets errors.As find the underlying *Error and errors.Is match
// ErrPreconditionFailed.
func (e *PreconditionFailedError) Unwrap() error { return &e.Response }

// Sentinel errors for errors.Is. Every *Error with the matching status
// reports true for the corresponding sentinel.
var (
	// ErrUnauthorized is a missing or wrong token (401).
	ErrUnauthorized = errors.New("genesisdb: unauthorized")
	// ErrForbidden is a valid token without permission for the operation (403).
	ErrForbidden = errors.New("genesisdb: forbidden")
	// ErrNotFound is a subject without events (404, erase).
	ErrNotFound = errors.New("genesisdb: not found")
	// ErrConflict is a schema that already exists (409).
	ErrConflict = errors.New("genesisdb: conflict")
	// ErrPreconditionFailed is a failed commit precondition (412).
	ErrPreconditionFailed = errors.New("genesisdb: precondition failed")
	// ErrUnprocessable is a read budget hit or an erase without reference data (422).
	ErrUnprocessable = errors.New("genesisdb: unprocessable")
	// ErrNotReady is a store that is rebuilding or recovering (503).
	ErrNotReady = errors.New("genesisdb: not ready")
)

// Is maps the status code to the sentinel errors.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrConflict:
		return e.Status == http.StatusConflict
	case ErrPreconditionFailed:
		return e.Status == http.StatusPreconditionFailed
	case ErrUnprocessable:
		return e.Status == http.StatusUnprocessableEntity
	case ErrNotReady:
		return e.Status == http.StatusServiceUnavailable
	}
	return false
}

func errorForResponse(operation string, status int, body []byte) error {
	base := Error{Operation: operation, Status: status, Body: string(body)}
	if status == http.StatusPreconditionFailed {
		return newPreconditionFailedError(base)
	}
	return &base
}
