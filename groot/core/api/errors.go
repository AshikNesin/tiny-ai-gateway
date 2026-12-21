package api

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

// Error is an HTTP error with a machine-readable code: groot's HttpError
// (Boom). A handler returns one and Handle writes the error envelope:
//
//	{"success": false, "error": {"code": "NOT_FOUND", "message": "...", "details": ...}}
type Error struct {
	Status  int
	Code    string
	Message string
	Details any
	Err     error // the cause, logged for 5xx, never sent
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%d %s: %s: %v", e.Status, e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// Codes shared across groot's packages. Feature packages add their own strings
// ("JOB_NOT_FOUND").
const (
	CodeValidation        = "VALIDATION_ERROR"
	CodeUnauthorized      = "UNAUTHORIZED"
	CodeConflict          = "CONFLICT"
	CodeRateLimitExceeded = "RATE_LIMIT_EXCEEDED"
	CodePayloadTooLarge   = "PAYLOAD_TOO_LARGE"
)

// NewError builds an Error; an empty code is derived from the status
// (404 → NOT_FOUND), as groot does.
func NewError(status int, code, message string) *Error {
	if code == "" {
		code = statusCode(status)
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return &Error{Status: status, Code: code, Message: message}
}

func statusCode(status int) string {
	text := http.StatusText(status)
	if text == "" {
		return fmt.Sprintf("HTTP_%d", status)
	}
	var b strings.Builder
	under := false
	for _, r := range strings.ToUpper(text) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			under = false
		} else if !under {
			b.WriteByte('_')
			under = true
		}
	}
	return strings.Trim(b.String(), "_")
}

// WithDetails returns e with details attached.
func (e *Error) WithDetails(d any) *Error { e.Details = d; return e }

// The Boom factories.

func BadRequest(msg string) *Error   { return NewError(http.StatusBadRequest, "", msg) }
func Unauthorized(msg string) *Error { return NewError(http.StatusUnauthorized, "", msg) }
func Forbidden(msg string) *Error    { return NewError(http.StatusForbidden, "", msg) }
func NotFound(msg string) *Error     { return NewError(http.StatusNotFound, "", msg) }
func Conflict(msg string) *Error     { return NewError(http.StatusConflict, "", msg) }
func Validation(msg string, details any) *Error {
	return NewError(http.StatusBadRequest, CodeValidation, msg).WithDetails(details)
}
func TooManyRequests(msg string) *Error {
	return NewError(http.StatusTooManyRequests, CodeRateLimitExceeded, msg)
}

// Internal wraps an unexpected error. Its message is never sent.
func Internal(err error) *Error {
	return &Error{Status: http.StatusInternalServerError, Code: CodeInternal, Message: "Internal server error", Err: err}
}

// AsError turns anything a handler returned into an *Error: an *Error as
// it is, sql.ErrNoRows as a 404, a SQLite UNIQUE violation as a 409, and
// anything else as a 500.
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, sql.ErrNoRows) {
		return NotFound("Not found")
	}
	if msg := err.Error(); strings.Contains(msg, "UNIQUE constraint failed") {
		return &Error{Status: http.StatusConflict, Code: CodeConflict, Message: "Already exists", Err: err}
	}
	return Internal(err)
}

// ErrorHook is called with every 5xx error (an error reporter such as
// Sentry can be plugged in here).
var ErrorHook func(r *http.Request, err *Error)

// WriteError writes err as the error envelope and logs it: 5xx at error
// level with the cause, 4xx at debug.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	e := AsError(err)
	if e.Status >= 500 {
		slog.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "status", e.Status, "err", e)
		if ErrorHook != nil {
			ErrorHook(r, e)
		}
	} else {
		slog.DebugContext(r.Context(), "request refused", "method", r.Method, "path", r.URL.Path, "status", e.Status, "code", e.Code)
	}
	body := map[string]any{"code": e.Code, "message": e.Message}
	if e.Details != nil {
		body["details"] = e.Details
	}
	write(w, e.Status, map[string]any{"success": false, "error": body})
}
