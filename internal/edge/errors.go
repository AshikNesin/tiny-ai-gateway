package edge

import (
	"encoding/json"
	"net/http"
)

// Errors the gateway raises itself, in each wire format a client may speak:
// OpenAI's (the unified API), Anthropic's (/v1/messages and the Anthropic
// passthrough) and Google's (the Gemini passthrough). Each SDK parses only
// its own shape, so an error in the wrong one reaches the user as a parse
// failure instead of the message (ADR-0023).

// ErrorBody is the OpenAI error envelope.
func ErrorBody(status int, typ, message string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": typ, "code": status}})
	return b
}

// MessagesErrorBody is the Anthropic error envelope. The error type
// follows from the status, as it does in Anthropic's own API.
func MessagesErrorBody(status int, message string) []byte {
	typ := "api_error"
	switch status {
	case http.StatusBadRequest:
		typ = "invalid_request_error"
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		typ = "request_too_large"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		typ = "overloaded_error"
	}
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": message}})
	return b
}

// GeminiErrorBody is Google's error envelope, for errors the gateway
// raises on the Gemini passthrough route. The status string follows from
// the HTTP status, as in Google's APIs.
func GeminiErrorBody(status int, message string) []byte {
	gs := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND",
		413: "INVALID_ARGUMENT", 429: "RESOURCE_EXHAUSTED", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED"}[status]
	if gs == "" {
		gs = "INTERNAL"
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": status, "message": message, "status": gs}})
	return b
}
