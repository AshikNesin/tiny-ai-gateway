// Package provider converts between the canonical schema and each upstream
// API. There are three adapters, one per wire format: OpenAI-compatible
// (OpenAI, OpenRouter, Ollama, vLLM, ...), Anthropic Messages and Gemini.
// See learn/04-translation.md and ADR-0004.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
)

// Adapter is one upstream wire format.
type Adapter interface {
	// Chat builds the upstream request. dropped lists client parameters
	// the provider cannot honor; they are reported, not silently lost.
	Chat(ctx context.Context, m *config.Model, key secret.Secret, req *schema.ChatRequest) (r *http.Request, dropped []string, err error)
	// ParseChat decodes a complete (non-stream) success body.
	ParseChat(body []byte) (*schema.ChatResponse, error)
	// Stream decodes an upstream event stream into canonical events.
	Stream(body io.Reader, req *schema.ChatRequest) Decoder
	// Embeddings builds an upstream request from an OpenAI embeddings body.
	Embeddings(ctx context.Context, m *config.Model, key secret.Secret, body []byte) (*http.Request, error)
	// ParseEmbeddings returns an OpenAI-shaped embeddings body and usage.
	ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, schema.Usage, error)
	// Authorize sets the provider's credential header (passthrough mode).
	Authorize(h http.Header, key secret.Secret)
	// ParseError turns a non-2xx response into a normalized error.
	ParseError(status int, h http.Header, body []byte) *schema.UpstreamError
}

// Decoder yields canonical events. It returns io.EOF after the terminal
// event, or an *schema.UpstreamError with ClassTruncated if the stream
// ended early.
type Decoder interface {
	Next() (schema.StreamEvent, error)
}

// For returns the adapter for a provider kind.
func For(kind string) Adapter {
	switch kind {
	case config.KindAnthropic:
		return Anthropic{}
	case config.KindGemini:
		return Gemini{}
	}
	return OpenAI{}
}

// Format returns the wire format a provider kind speaks, in the terms of
// schema.ChatRequest.Format. When it matches the client's format, bodies
// and events are forwarded instead of translated.
func Format(kind string) string {
	switch kind {
	case config.KindAnthropic:
		return schema.FormatAnthropic
	case config.KindGemini:
		return "gemini" // no client speaks it on the unified API
	}
	return schema.FormatOpenAI
}

// ErrUnsupported is returned when a provider cannot do what was asked.
var ErrUnsupported = errors.New("not supported by this provider")

// ErrTruncated is the error a decoder returns when the stream ends early.
var ErrTruncated = &schema.UpstreamError{Status: 502, Class: schema.ClassTruncated, Message: "upstream stream ended before completion"}

// RetryAfter reads Retry-After (seconds or an HTTP date).
func RetryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 {
		return time.Duration(s * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// newError builds an UpstreamError with the class from the status and
// message, and the provider's text shortened for logs.
func newError(status int, h http.Header, message string, body []byte) *schema.UpstreamError {
	e := &schema.UpstreamError{Status: status, Class: schema.ClassForStatus(status), Message: message, RetryAfter: RetryAfter(h), Raw: body}
	if e.Message == "" {
		e.Message = http.StatusText(status)
	}
	if len(e.Message) > 500 {
		e.Message = e.Message[:500]
	}
	low := strings.ToLower(e.Message)
	if e.Class == schema.ClassBadRequest && (strings.Contains(low, "context length") || strings.Contains(low, "context_length") ||
		strings.Contains(low, "too long") || strings.Contains(low, "maximum context") || strings.Contains(low, "too many tokens")) {
		e.Class = schema.ClassContextLength
	}
	return e
}

// dropped returns the client fields not in supported, in sorted order.
func dropped(fields []string, supported map[string]bool) []string {
	var out []string
	for _, f := range fields {
		if !supported[f] {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// newRequest builds a JSON POST.
func newRequest(ctx context.Context, url string, body []byte) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	return r, nil
}

// queue is a tiny FIFO decoders use when one upstream event yields several
// canonical events.
type queue struct {
	evs []schema.StreamEvent
	pos int
}

func (q *queue) push(e schema.StreamEvent) { q.evs = append(q.evs, e) }

func (q *queue) pop() (schema.StreamEvent, bool) {
	if q.pos < len(q.evs) {
		e := q.evs[q.pos]
		q.pos++
		if q.pos == len(q.evs) {
			q.evs, q.pos = q.evs[:0], 0
		}
		return e, true
	}
	return schema.StreamEvent{}, false
}

// estimateEmbeddingUsage guesses input tokens when a provider reports none.
func estimateEmbeddingUsage(inputBytes int) schema.Usage {
	return schema.Usage{Input: max(inputBytes/4, 1), Estimated: true}
}

// embeddingInputs reads "input" from an OpenAI embeddings body.
func embeddingInputs(body []byte) (model string, inputs []string, err error) {
	var in struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return "", nil, err
	}
	if len(in.Input) > 0 && in.Input[0] == '"' {
		var s string
		err = json.Unmarshal(in.Input, &s)
		return in.Model, []string{s}, err
	}
	if err := json.Unmarshal(in.Input, &inputs); err != nil {
		return "", nil, errors.New("input must be a string or an array of strings")
	}
	return in.Model, inputs, nil
}
