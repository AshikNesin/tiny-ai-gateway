package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/sse"
)

// This file is the Anthropic Messages edge (ADR-0019): POST /v1/messages
// for clients such as Claude Code and the Anthropic SDKs. When the model
// behind it is an Anthropic model the body is forwarded as it is; these
// functions are used when it is some other provider.

type anRequest struct {
	Model         string          `json:"model"`
	MaxTokens     *int            `json:"max_tokens"`
	System        json.RawMessage `json:"system"`
	Messages      []anMessage     `json:"messages"`
	Tools         []anTool        `json:"tools"`
	ToolChoice    *anToolChoice   `json:"tool_choice"`
	Temperature   *float64        `json:"temperature"`
	TopP          *float64        `json:"top_p"`
	StopSequences []string        `json:"stop_sequences"`
	Stream        bool            `json:"stream"`
}

type anMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Source *struct {
		Type      string `json:"type"` // base64 | url
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	} `json:"source"`
	ID        string          `json:"id"`          // tool_use
	Name      string          `json:"name"`        // tool_use
	Input     json.RawMessage `json:"input"`       // tool_use
	ToolUseID string          `json:"tool_use_id"` // tool_result
	Content   json.RawMessage `json:"content"`     // tool_result: a string or blocks
}

type anTool struct {
	Type        string          `json:"type"` // empty or "custom"; others are Anthropic's server tools
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anToolChoice struct {
	Type string `json:"type"` // auto | any | tool | none
	Name string `json:"name"`
}

// anFieldNames maps Anthropic top-level fields to the OpenAI names the
// adapters use to report what they could not send. Fields not listed keep
// their own name (metadata, thinking, top_k, ...), so they show up in
// X-Gateway-Dropped-Params when the provider is not Anthropic.
var anFieldNames = map[string]string{"system": "messages", "stop_sequences": "stop"}

// ParseMessagesRequest decodes an Anthropic Messages request.
func ParseMessagesRequest(body []byte) (*schema.ChatRequest, error) {
	var in anRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, invalid("body is not valid JSON: %v", err)
	}
	if in.Model == "" {
		return nil, invalid("model is required")
	}
	if len(in.Messages) == 0 {
		return nil, invalid("messages must not be empty")
	}
	r := &schema.ChatRequest{Format: schema.FormatAnthropic, Model: in.Model, MaxTokens: in.MaxTokens,
		Temperature: in.Temperature, TopP: in.TopP, Stop: in.StopSequences, Stream: in.Stream, Raw: body, N: 1}
	var fields map[string]json.RawMessage
	json.Unmarshal(body, &fields)
	for k := range fields {
		if n, ok := anFieldNames[k]; ok {
			k = n
		}
		if !slices.Contains(r.Fields, k) {
			r.Fields = append(r.Fields, k)
		}
	}

	// The system prompt is a string or a list of text blocks.
	if sys := bytes.TrimSpace(in.System); len(sys) > 0 && !bytes.Equal(sys, []byte("null")) {
		text, err := blocksText(sys)
		if err != nil {
			return nil, invalid("system: %v", err)
		}
		r.Messages = append(r.Messages, schema.Message{Role: schema.RoleSystem, Parts: []schema.Part{{Kind: schema.PartText, Text: text}}})
	}

	serverTools := false
	for _, t := range in.Tools {
		if t.Type != "" && t.Type != "custom" {
			serverTools = true // web search, code execution, ...: only Anthropic runs these
			continue
		}
		if t.Name == "" {
			return nil, invalid("every tool needs a name")
		}
		r.Tools = append(r.Tools, schema.Tool{Name: t.Name, Description: t.Description, Parameters: t.InputSchema})
	}
	if serverTools {
		r.Fields = append(r.Fields, "server_tools")
	}
	if tc := in.ToolChoice; tc != nil {
		switch tc.Type {
		case "any":
			r.ToolChoice = json.RawMessage(`"required"`)
		case "none":
			r.ToolChoice = json.RawMessage(`"none"`)
		case "tool":
			b, _ := json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": tc.Name}})
			r.ToolChoice = b
		default:
			r.ToolChoice = json.RawMessage(`"auto"`)
		}
	}

	for i, m := range in.Messages {
		// Besides user and assistant turns, the Messages API accepts system
		// messages inside the list, and Claude Code sends them.
		if m.Role != schema.RoleUser && m.Role != schema.RoleAssistant && m.Role != schema.RoleSystem {
			return nil, invalid("messages[%d]: role must be user, assistant or system", i)
		}
		blocks, err := parseBlocks(m.Content)
		if err != nil {
			return nil, invalid("messages[%d]: %v", i, err)
		}
		msg := schema.Message{Role: m.Role}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				msg.Parts = append(msg.Parts, schema.Part{Kind: schema.PartText, Text: b.Text})
			case "image":
				u, ok := imageURL(b)
				if !ok {
					return nil, invalid("messages[%d]: image block without a source", i)
				}
				msg.Parts = append(msg.Parts, schema.Part{Kind: schema.PartImage, ImageURL: u})
				r.HasImages = true
			case "tool_use":
				args := string(b.Input)
				if args == "" {
					args = "{}"
				}
				msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{ID: b.ID, Name: b.Name, Arguments: args})
			case "tool_result":
				// A tool result is its own message in the canonical
				// schema, and must come right after the assistant's call,
				// so results go before the rest of this user turn.
				text, err := blocksText(b.Content)
				if err != nil {
					return nil, invalid("messages[%d]: tool_result: %v", i, err)
				}
				r.Messages = append(r.Messages, schema.Message{Role: schema.RoleTool, ToolCallID: b.ToolUseID,
					Parts: []schema.Part{{Kind: schema.PartText, Text: text}}})
			case "thinking", "redacted_thinking":
				// Signed by Anthropic and meaningful only to Anthropic.
			default:
				if !slices.Contains(r.Fields, "content."+b.Type) {
					r.Fields = append(r.Fields, "content."+b.Type) // documents, ...: reported as dropped
				}
			}
		}
		if len(msg.Parts) > 0 || len(msg.ToolCalls) > 0 {
			r.Messages = append(r.Messages, msg)
		}
	}
	slices.Sort(r.Fields)
	return r, nil
}

// parseBlocks reads message content: a string or a list of blocks.
func parseBlocks(raw json.RawMessage) ([]anBlock, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []anBlock{{Type: "text", Text: s}}, nil
	}
	var blocks []anBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, errors.New("content must be a string or a list of blocks")
	}
	return blocks, nil
}

// blocksText joins the text of a string or a list of blocks. Other blocks
// (an image inside a tool result, for example) are left out.
func blocksText(raw json.RawMessage) (string, error) {
	blocks, err := parseBlocks(raw)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(b.Text)
		}
	}
	return sb.String(), nil
}

func imageURL(b anBlock) (string, bool) {
	switch {
	case b.Source == nil:
		return "", false
	case b.Source.Type == "url" && b.Source.URL != "":
		return b.Source.URL, true
	case b.Source.Data != "":
		return "data:" + b.Source.MediaType + ";base64," + b.Source.Data, true
	}
	return "", false
}

// anthropicStop maps a canonical finish reason to a Messages stop_reason.
func anthropicStop(finish string) string {
	switch finish {
	case schema.FinishLength:
		return "max_tokens"
	case schema.FinishToolCalls:
		return "tool_use"
	case schema.FinishContentFilter:
		return "refusal"
	}
	return "end_turn"
}

type anUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
}

// toAnUsage undoes the canonical convention: Anthropic's input_tokens does
// not include cache reads and writes.
func toAnUsage(u schema.Usage) anUsage {
	return anUsage{InputTokens: max(u.Input-u.CachedInput-u.CacheWrite, 0), OutputTokens: u.Output,
		CacheReadInputTokens: u.CachedInput, CacheCreationInputTokens: u.CacheWrite}
}

// toolInput returns tool arguments as a JSON object, which Anthropic
// requires; a model that produced broken JSON gets an empty object.
func toolInput(args string) json.RawMessage {
	if a := json.RawMessage(args); json.Valid(a) && bytes.HasPrefix(bytes.TrimSpace(a), []byte("{")) {
		return a
	}
	return json.RawMessage("{}")
}

// EncodeMessagesResponse renders a complete response as a Messages object.
// Reasoning is left out: a thinking block without Anthropic's signature
// would be rejected if the client sent it back to an Anthropic model.
func EncodeMessagesResponse(r *schema.ChatResponse, model string) []byte {
	type block struct {
		Type  string          `json:"type"`
		Text  *string         `json:"text,omitempty"`
		ID    string          `json:"id,omitempty"`
		Name  string          `json:"name,omitempty"`
		Input json.RawMessage `json:"input,omitempty"`
	}
	content := []block{}
	if r.Text != "" {
		content = append(content, block{Type: "text", Text: &r.Text})
	}
	for _, tc := range r.ToolCalls {
		content = append(content, block{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: toolInput(tc.Arguments)})
	}
	out := struct {
		ID           string  `json:"id"`
		Type         string  `json:"type"`
		Role         string  `json:"role"`
		Model        string  `json:"model"`
		Content      []block `json:"content"`
		StopReason   string  `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
		Usage        anUsage `json:"usage"`
	}{ID: "msg_" + NewID(), Type: "message", Role: "assistant", Model: model, Content: content,
		StopReason: anthropicStop(r.Finish), Usage: toAnUsage(r.Usage)}
	b, _ := json.Marshal(out)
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

// MessagesStreamEncoder turns canonical events into Messages SSE events:
// message_start, then for each content block a start, deltas and a stop,
// then message_delta with the stop reason and usage, then message_stop.
//
// The stop reason and usage arrive in different orders from different
// providers, so they are held until End.
type MessagesStreamEncoder struct {
	model   string
	started bool
	raw     bool        // upstream events are forwarded as they are
	open    int         // index of the open content block, -1 if none
	text    bool        // the open block is a text block
	next    int         // index the next block will get
	tools   map[int]int // canonical tool index -> content block index
	finish  string
	usage   schema.Usage
}

// NewMessagesStreamEncoder prepares an encoder for one response.
func NewMessagesStreamEncoder(model string) *MessagesStreamEncoder {
	return &MessagesStreamEncoder{model: model, open: -1, tools: map[int]int{}}
}

// Encode appends the SSE bytes for ev to dst.
func (e *MessagesStreamEncoder) Encode(dst []byte, ev schema.StreamEvent) []byte {
	switch ev.Kind {
	case schema.EvRaw:
		e.started, e.raw = true, true
		return sse.AppendEvent(dst, ev.Name, ev.Data)
	case schema.EvError:
		return sse.AppendEvent(dst, "error", MessagesErrorBody(ev.Err.Status, ev.Err.Message))
	case schema.EvFinish:
		e.finish = ev.Finish
		return dst
	case schema.EvUsage:
		e.usage = ev.Usage
		return dst
	}
	if e.raw {
		return dst
	}
	dst = e.start(dst)
	switch ev.Kind {
	case schema.EvText:
		if !e.text {
			dst = e.closeBlock(dst)
			dst = e.openBlock(dst, `{"type":"text","text":""}`)
			e.text = true
		}
		dst = e.delta(dst, e.open, `{"type":"text_delta","text":`, string(ev.Data))
	case schema.EvToolStart:
		dst = e.closeBlock(dst)
		e.tools[ev.ToolIndex] = e.next
		b := AppendString([]byte(`{"type":"tool_use","id":`), ev.ToolID)
		b = append(b, `,"name":`...)
		b = AppendString(b, ev.ToolName)
		dst = e.openBlock(dst, string(append(b, `,"input":{}}`...)))
	case schema.EvToolArgs:
		if i, ok := e.tools[ev.ToolIndex]; ok {
			dst = e.delta(dst, i, `{"type":"input_json_delta","partial_json":`, string(ev.Data))
		}
	}
	// EvReasoning is dropped, for the reason given on EncodeMessagesResponse.
	return dst
}

func (e *MessagesStreamEncoder) start(dst []byte) []byte {
	if e.started {
		return dst
	}
	e.started = true
	b := []byte(`{"type":"message_start","message":{"id":"msg_` + NewID() + `","type":"message","role":"assistant","model":`)
	b = AppendString(b, e.model)
	b = append(b, `,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0}}}`...)
	return sse.AppendEvent(dst, "message_start", b)
}

func (e *MessagesStreamEncoder) openBlock(dst []byte, block string) []byte {
	e.open, e.text = e.next, false
	e.next++
	b := []byte(`{"type":"content_block_start","index":` + strconv.Itoa(e.open) + `,"content_block":` + block + `}`)
	return sse.AppendEvent(dst, "content_block_start", b)
}

func (e *MessagesStreamEncoder) closeBlock(dst []byte) []byte {
	if e.open < 0 {
		return dst
	}
	b := []byte(`{"type":"content_block_stop","index":` + strconv.Itoa(e.open) + `}`)
	e.open, e.text = -1, false
	return sse.AppendEvent(dst, "content_block_stop", b)
}

func (e *MessagesStreamEncoder) delta(dst []byte, index int, head, s string) []byte {
	b := []byte(`{"type":"content_block_delta","index":` + strconv.Itoa(index) + `,"delta":` + head)
	b = AppendString(b, s)
	return sse.AppendEvent(dst, "content_block_delta", append(b, "}}"...))
}

// End appends the closing events. A forwarded Anthropic stream already
// carried its own.
func (e *MessagesStreamEncoder) End(dst []byte) []byte {
	if e.raw {
		return dst
	}
	dst = e.start(dst)
	dst = e.closeBlock(dst)
	u, _ := json.Marshal(toAnUsage(e.usage))
	b := fmt.Appendf(nil, `{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":%s}`, anthropicStop(e.finish), u)
	dst = sse.AppendEvent(dst, "message_delta", b)
	return sse.AppendEvent(dst, "message_stop", []byte(`{"type":"message_stop"}`))
}
