// Package edge speaks the client-facing formats of the unified API: OpenAI
// Chat Completions (ADR-0004, this file and response.go) and Anthropic
// Messages (ADR-0019, anthropic.go). It parses requests into the canonical
// schema and encodes canonical responses and stream events back.
// See learn/04-translation.md.
package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

type oaRequest struct {
	Model               string          `json:"model"`
	Messages            []oaMessage     `json:"messages"`
	Tools               []oaTool        `json:"tools"`
	ToolChoice          json.RawMessage `json:"tool_choice"`
	MaxTokens           *int            `json:"max_tokens"`
	MaxCompletionTokens *int            `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	Stop                json.RawMessage `json:"stop"`
	Stream              bool            `json:"stream"`
	StreamOptions       *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	ResponseFormat   json.RawMessage `json:"response_format"`
	ReasoningEffort  string          `json:"reasoning_effort"`
	N                *int            `json:"n"`
	IncludeReasoning bool            `json:"include_reasoning"`
}

type oaMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []oaToolCall    `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
	Name       string          `json:"name"`
}

type oaToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type oaPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

// ErrInvalid wraps every request validation error (HTTP 400).
var ErrInvalid = errors.New("invalid request")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// jsonError explains a decoding error in the client's terms. encoding/json
// names Go types ("Go struct field oaRequest.messages of type
// []edge.oaMessage"), which mean nothing to the caller.
func jsonError(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		want := map[reflect.Kind]string{reflect.Slice: "an array", reflect.Array: "an array", reflect.Struct: "an object",
			reflect.Map: "an object", reflect.String: "a string", reflect.Bool: "true or false"}[te.Type.Kind()]
		if want == "" {
			want = "a number"
		}
		if te.Field == "" {
			return invalid("the body must be a JSON object")
		}
		return invalid("%s must be %s, not %s", te.Field, want, te.Value)
	}
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return invalid("body is not valid JSON (at byte %d): %v", se.Offset, err)
	}
	return invalid("body is not valid JSON")
}

// ParseChatRequest decodes an OpenAI chat completion request.
func ParseChatRequest(body []byte) (*schema.ChatRequest, error) {
	var in oaRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, jsonError(err)
	}
	var fields map[string]json.RawMessage
	json.Unmarshal(body, &fields)
	if in.Model == "" {
		return nil, invalid("model is required")
	}
	if len(in.Messages) == 0 {
		return nil, invalid("messages must not be empty")
	}
	r := &schema.ChatRequest{
		Format: schema.FormatOpenAI, Model: in.Model, ToolChoice: in.ToolChoice, MaxTokens: in.MaxCompletionTokens,
		Temperature: in.Temperature, TopP: in.TopP, Stream: in.Stream,
		ResponseFormat: in.ResponseFormat, ReasoningEffort: in.ReasoningEffort,
		IncludeReasoning: in.IncludeReasoning, Raw: body, N: 1,
	}
	if r.MaxTokens == nil {
		r.MaxTokens = in.MaxTokens
	}
	if in.N != nil {
		r.N = *in.N
	}
	if in.StreamOptions != nil {
		r.IncludeUsage = in.StreamOptions.IncludeUsage
	}
	for k := range fields {
		r.Fields = append(r.Fields, k)
	}
	slices.Sort(r.Fields)

	if len(in.Stop) > 0 && !bytes.Equal(in.Stop, []byte("null")) {
		if in.Stop[0] == '"' {
			var s string
			json.Unmarshal(in.Stop, &s)
			r.Stop = []string{s}
		} else if err := json.Unmarshal(in.Stop, &r.Stop); err != nil {
			return nil, invalid("stop must be a string or an array of strings")
		}
	}
	for _, t := range in.Tools {
		if t.Type != "" && t.Type != "function" {
			return nil, invalid("tool type %q is not supported", t.Type)
		}
		if t.Function.Name == "" {
			return nil, invalid("every tool needs a function name")
		}
		r.Tools = append(r.Tools, schema.Tool{Name: t.Function.Name, Description: t.Function.Description, Parameters: t.Function.Parameters})
	}
	for i, m := range in.Messages {
		msg := schema.Message{Role: m.Role, ToolCallID: m.ToolCallID, Name: m.Name}
		switch m.Role {
		case schema.RoleSystem, schema.RoleDeveloper, schema.RoleUser, schema.RoleAssistant, schema.RoleTool:
		default:
			return nil, invalid("messages[%d]: unknown role %q", i, m.Role)
		}
		parts, err := parseContent(m.Content)
		if err != nil {
			return nil, invalid("messages[%d]: %v", i, err)
		}
		msg.Parts = parts
		for _, p := range parts {
			if p.Kind == schema.PartImage {
				r.HasImages = true
			}
		}
		for _, tc := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
		r.Messages = append(r.Messages, msg)
	}
	return r, nil
}

func parseContent(raw json.RawMessage) ([]schema.Part, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []schema.Part{{Kind: schema.PartText, Text: s}}, nil
	}
	var parts []oaPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, errors.New("content must be a string or an array of parts")
	}
	out := make([]schema.Part, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, schema.Part{Kind: schema.PartText, Text: p.Text})
		case "image_url":
			if p.ImageURL == nil || p.ImageURL.URL == "" {
				return nil, errors.New("image_url part without url")
			}
			out = append(out, schema.Part{Kind: schema.PartImage, ImageURL: p.ImageURL.URL})
		default:
			return nil, fmt.Errorf("content part type %q is not supported", p.Type)
		}
	}
	return out, nil
}
