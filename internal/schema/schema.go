// Package schema holds the canonical request, response and stream types
// that every edge format and every provider adapter converts to and from.
//
// The shape follows OpenAI Chat Completions (ADR-0004). Clients may speak
// OpenAI Chat Completions or Anthropic Messages (ADR-0019); both are
// parsed into these types. This package imports nothing else from the
// module: everything depends on it.
// See learn/04-translation.md.
package schema

import (
	"encoding/json"
	"fmt"
	"time"
)

// Message roles.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// PartKind says what a content part holds.
type PartKind uint8

const (
	PartText PartKind = iota
	PartImage
)

// Part is one piece of message content.
type Part struct {
	Kind     PartKind
	Text     string
	ImageURL string // an https URL or a data: URL
}

// ToolCall is a function call requested by the model. Arguments is JSON
// text: OpenAI carries it as a string, Anthropic and Gemini as an object.
// The gateway never parses it, only quotes or unquotes it.
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// Message is one conversation turn.
type Message struct {
	Role       string
	Parts      []Part
	ToolCalls  []ToolCall // assistant only
	ToolCallID string     // tool only
	Name       string
}

// Text joins the message's text parts.
func (m *Message) Text() string {
	if len(m.Parts) == 1 && m.Parts[0].Kind == PartText {
		return m.Parts[0].Text
	}
	var s string
	for _, p := range m.Parts {
		if p.Kind == PartText {
			s += p.Text
		}
	}
	return s
}

// Tool is a function the model may call.
type Tool struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON Schema
}

// Client formats: the wire format a unified request arrived in, and the
// format its answer must go back in.
const (
	FormatOpenAI    = "openai"    // POST /v1/chat/completions
	FormatAnthropic = "anthropic" // POST /v1/messages
)

// ChatRequest is the canonical chat request.
type ChatRequest struct {
	// Format is the client's wire format (FormatOpenAI or FormatAnthropic).
	Format           string
	Model            string
	Messages         []Message
	Tools            []Tool
	ToolChoice       json.RawMessage // "auto" | "none" | "required" | {"type":"function",...}
	MaxTokens        *int
	Temperature      *float64
	TopP             *float64
	Stop             []string
	Stream           bool
	IncludeUsage     bool // stream_options.include_usage
	IncludeReasoning bool // emit reasoning text as delta.reasoning_content
	ResponseFormat   json.RawMessage
	ReasoningEffort  string // low | medium | high
	N                int

	// Fields lists the top-level JSON keys the client sent, so the gateway
	// can report parameters a provider cannot honor.
	Fields []string
	// Raw is the original body. When the provider speaks the same format
	// as the client, it is forwarded as-is after the model name is swapped.
	Raw []byte
	// Beta is the client's anthropic-beta header, passed on when an
	// Anthropic-format body is forwarded to Anthropic.
	Beta string
	// HasImages is set when any message carries an image part.
	HasImages bool
}

// Usage is token accounting normalized across providers.
//
// Input counts every prompt token, including cache reads and writes
// (OpenAI's convention). Output counts every generated token, including
// reasoning (so Reasoning is a subset of Output).
type Usage struct {
	Input       int  `json:"input"`
	Output      int  `json:"output"`
	CachedInput int  `json:"cached_input,omitempty"`
	CacheWrite  int  `json:"cache_write,omitempty"`
	Reasoning   int  `json:"reasoning,omitempty"`
	Estimated   bool `json:"estimated,omitempty"`
	// CostUSD is what the provider says the request cost, when it says
	// so (OpenRouter does). Zero means "not reported".
	CostUSD float64 `json:"cost_usd,omitempty"`
}

// IsZero reports whether no tokens were counted.
func (u Usage) IsZero() bool { return u.Input == 0 && u.Output == 0 }

// Add sums two usages.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		Input: u.Input + o.Input, Output: u.Output + o.Output,
		CachedInput: u.CachedInput + o.CachedInput, CacheWrite: u.CacheWrite + o.CacheWrite,
		Reasoning: u.Reasoning + o.Reasoning, Estimated: u.Estimated || o.Estimated,
		CostUSD: u.CostUSD + o.CostUSD,
	}
}

// Finish reasons, in OpenAI's vocabulary.
const (
	FinishStop          = "stop"
	FinishLength        = "length"
	FinishToolCalls     = "tool_calls"
	FinishContentFilter = "content_filter"
)

// ChatResponse is a complete (non-streaming) answer.
type ChatResponse struct {
	ID        string
	Model     string
	Text      string
	Reasoning string
	ToolCalls []ToolCall
	Finish    string
	Usage     Usage
	// Raw is the provider's own body. The server forwards it unchanged
	// when the client speaks the provider's format.
	Raw []byte
}

// EventKind says what a StreamEvent carries.
type EventKind uint8

const (
	EvRaw       EventKind = iota // Data is an upstream event already in the client's format
	EvText                       // Data is a text fragment
	EvReasoning                  // Data is a reasoning fragment
	EvToolStart                  // a new tool call: ToolIndex, ToolID, ToolName
	EvToolArgs                   // Data is a fragment of tool arguments JSON
	EvUsage                      // Usage holds cumulative totals so far
	EvFinish                     // Finish holds the reason
	EvError                      // Err describes an in-stream failure
)

// StreamEvent is one canonical streaming event. Data is borrowed from the
// decoder and valid only until the next call to Next.
type StreamEvent struct {
	Kind      EventKind
	Data      []byte
	ToolIndex int
	ToolID    string
	ToolName  string
	Usage     Usage
	Finish    string
	Err       *UpstreamError
	// RawHasUsage is set on EvRaw when that chunk carries the usage the
	// client asked for, so the edge must not add another usage chunk.
	RawHasUsage bool
	// Name is the SSE event name of an EvRaw event ("message_start", ...),
	// empty for formats that send data lines only.
	Name string
}

// ErrClass groups failures by what the gateway should do about them.
type ErrClass uint8

const (
	ClassUnknown       ErrClass = iota
	ClassBadRequest             // 400, 404, 422: never retry
	ClassContextLength          // a 400 that a larger model might accept
	ClassAuth                   // 401, 403 from the provider: our key is broken
	ClassRateLimited            // 429
	ClassUnavailable            // 5xx, Anthropic 529
	ClassTimeout                // header, idle or total timeout
	ClassConnect                // DNS, TCP or TLS failure: provider never saw it
	ClassTruncated              // stream ended without a terminal event
	ClassCanceled               // the client went away
)

var classNames = [...]string{"unknown", "bad_request", "context_length_exceeded", "upstream_auth",
	"rate_limited", "unavailable", "timeout", "connect", "truncated", "client_canceled"}

func (c ErrClass) String() string { return classNames[c] }

// FallbackClasses are the failure classes a route may list in fallback_on:
// the ones where another model may succeed. Config validation and the admin
// page both read this list.
var FallbackClasses = []string{ClassRateLimited.String(), ClassUnavailable.String(), ClassTimeout.String(),
	ClassConnect.String(), ClassAuth.String(), ClassContextLength.String()}

// Retryable reports whether trying again, here or elsewhere, may succeed.
func (c ErrClass) Retryable() bool {
	switch c {
	case ClassRateLimited, ClassUnavailable, ClassTimeout, ClassConnect, ClassAuth:
		return true // ClassAuth: the next key may work; this one is marked bad
	}
	return false
}

// UpstreamError is a normalized provider failure.
type UpstreamError struct {
	Status     int // HTTP status to report to the client
	Class      ErrClass
	Message    string
	RetryAfter time.Duration
	Raw        []byte // the provider's error body, for logs only
	// Final means trying again cannot help until the config changes (a
	// disabled provider): the client is told not to retry.
	Final bool
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream %s (%d): %s", e.Class, e.Status, e.Message)
}

// ClassForStatus maps an HTTP status to a class.
func ClassForStatus(status int) ErrClass {
	switch {
	case status == 429:
		return ClassRateLimited
	case status == 401 || status == 403:
		return ClassAuth
	case status == 408:
		return ClassTimeout
	case status >= 500:
		return ClassUnavailable
	case status >= 400:
		return ClassBadRequest
	}
	return ClassUnknown
}
