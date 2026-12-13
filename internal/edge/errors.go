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

// ErrorBody is the OpenAI error envelope. The type is one of OpenAI's own
// (SDKs and tools switch on it), chosen from the status; code is a string
// that says more: the gateway's own reason, such as "model_not_found" or
// "unavailable".
func ErrorBody(status int, code, message string) []byte {
	typ := "server_error"
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity, http.StatusMethodNotAllowed:
		typ = "invalid_request_error"
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
		if code == "insufficient_quota" {
			typ = code // what OpenAI sends for a spent quota
		}
	}
	var c any // null when there is nothing more to say
	if code != "" && code != typ {
		c = code
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": typ, "code": c}})
	return b
}

// MessagesErrorBody is the Anthropic error envelope. The error type
// follows from the status, as it does in Anthropic's own API, except that
// a spent budget is a billing_error. requestID, if set, goes in the body
// as Anthropic's does.
func MessagesErrorBody(status int, code, message, requestID string) []byte {
	typ := "api_error"
	switch status {
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity:
		typ = "invalid_request_error"
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusPaymentRequired:
		typ = "billing_error"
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
	if code == "insufficient_quota" {
		typ = "billing_error"
	}
	out := map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": message}}
	if requestID != "" {
		out["request_id"] = requestID
	}
	b, _ := json.Marshal(out)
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
