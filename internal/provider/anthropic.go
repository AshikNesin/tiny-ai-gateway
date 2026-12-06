package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
	"github.com/ashiknesin/tiny-ai-gateway/internal/sse"
)

// Anthropic translates to and from the Messages API. A client that already
// speaks Messages (POST /v1/messages) has its body forwarded with only the
// model name changed, so prompt caching, thinking and beta features work
// exactly as they do against Anthropic directly.
type Anthropic struct{}

// AnthropicVersion is the API version header the gateway speaks.
const AnthropicVersion = "2023-06-01"

// Default thinking budgets for reasoning_effort, overridable per model.
var defaultBudgets = map[string]int{"minimal": 512, "low": 1024, "medium": 4096, "high": 16384}

var anthropicSupported = map[string]bool{
	"model": true, "messages": true, "tools": true, "tool_choice": true, "max_tokens": true,
	"max_completion_tokens": true, "temperature": true, "top_p": true, "stop": true, "stream": true,
	"stream_options": true, "reasoning_effort": true, "n": true, "include_reasoning": true,
	"parallel_tool_calls": true,
}

// Authorize sets x-api-key and the version header.
func (Anthropic) Authorize(h http.Header, key secret.Secret) {
	h.Set("x-api-key", key.Reveal())
	if h.Get("anthropic-version") == "" {
		h.Set("anthropic-version", AnthropicVersion)
	}
}

type aBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Source    *aSource        `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type aSource struct {
	Type      string `json:"type"` // base64 | url
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type aMessage struct {
	Role    string   `json:"role"`
	Content []aBlock `json:"content"`
}

type aTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type aRequest struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	System        string          `json:"system,omitempty"`
	Messages      []aMessage      `json:"messages"`
	Tools         []aTool         `json:"tools,omitempty"`
	ToolChoice    json.RawMessage `json:"tool_choice,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Stream        bool            `json:"stream,omitempty"`
	Thinking      *struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
	} `json:"thinking,omitempty"`
}

// Chat translates an OpenAI-shaped request into a Messages request.
//
// The main differences: the system prompt is a top-level field; roles must
// alternate, so consecutive same-role turns are merged; a tool result is a
// block inside a user turn; tool arguments are a JSON object, not a string;
// max_tokens is required.
func (a Anthropic) Chat(ctx context.Context, m *config.Model, key secret.Secret, req *schema.ChatRequest) (*http.Request, []string, error) {
	if req.Format == schema.FormatAnthropic {
		return a.forward(ctx, m, key, req)
	}
	if req.N > 1 {
		return nil, nil, fmt.Errorf("%w: n > 1", ErrUnsupported)
	}
	out := aRequest{Model: m.Upstream, Temperature: req.Temperature, TopP: req.TopP, StopSequences: req.Stop, Stream: req.Stream}
	var system []string
	for _, msg := range req.Messages {
		switch msg.Role {
		case schema.RoleSystem, schema.RoleDeveloper:
			system = append(system, msg.Text())
			continue
		}
		var role string
		var blocks []aBlock
		switch msg.Role {
		case schema.RoleUser:
			role = "user"
			for _, p := range msg.Parts {
				if p.Kind == schema.PartImage {
					blocks = append(blocks, aBlock{Type: "image", Source: imageSource(p.ImageURL)})
				} else if p.Text != "" {
					blocks = append(blocks, aBlock{Type: "text", Text: p.Text})
				}
			}
		case schema.RoleTool:
			role = "user"
			blocks = []aBlock{{Type: "tool_result", ToolUseID: msg.ToolCallID, Content: msg.Text()}}
		case schema.RoleAssistant:
			role = "assistant"
			if t := msg.Text(); t != "" {
				blocks = append(blocks, aBlock{Type: "text", Text: t})
			}
			for _, tc := range msg.ToolCalls {
				input := json.RawMessage(tc.Arguments)
				if len(bytes.TrimSpace(input)) == 0 || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, aBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: input})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == role {
			out.Messages[n-1].Content = append(out.Messages[n-1].Content, blocks...)
		} else {
			out.Messages = append(out.Messages, aMessage{Role: role, Content: blocks})
		}
	}
	out.System = strings.Join(system, "\n\n")
	for _, t := range req.Tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, aTool{Name: t.Name, Description: t.Description, InputSchema: params})
	}
	out.ToolChoice = anthropicToolChoice(req.ToolChoice)
	if string(out.ToolChoice) == `{"type":"none"}` {
		out.Tools = nil
		out.ToolChoice = nil
	}

	out.MaxTokens = m.DefaultMaxTokens
	if req.MaxTokens != nil {
		out.MaxTokens = *req.MaxTokens
	}
	if out.MaxTokens <= 0 {
		out.MaxTokens = 4096
	}
	if req.ReasoningEffort != "" && req.ReasoningEffort != "none" && m.Caps.Reasoning {
		budget := m.ReasoningBudgets[req.ReasoningEffort]
		if budget == 0 {
			budget = defaultBudgets[req.ReasoningEffort]
		}
		if budget > 0 {
			budget = max(budget, 1024) // the API minimum
			out.Thinking = &struct {
				Type         string `json:"type"`
				BudgetTokens int    `json:"budget_tokens"`
			}{"enabled", budget}
			if out.MaxTokens <= budget {
				out.MaxTokens = budget + 1024 // the budget counts toward max_tokens
			}
			out.Temperature, out.TopP = nil, nil // not allowed with thinking
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, nil, err
	}
	r, err := newRequest(ctx, m.Provider.BaseURL+"/v1/messages", b)
	if err != nil {
		return nil, nil, err
	}
	a.Authorize(r.Header, key)
	return r, dropped(req.Fields, anthropicSupported), nil
}

// forward sends an Anthropic-format body as it is, with the model swapped.
func (a Anthropic) forward(ctx context.Context, m *config.Model, key secret.Secret, req *schema.ChatRequest) (*http.Request, []string, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Raw, &body); err != nil {
		return nil, nil, err
	}
	body["model"], _ = json.Marshal(m.Upstream)
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	r, err := newRequest(ctx, m.Provider.BaseURL+"/v1/messages", b)
	if err != nil {
		return nil, nil, err
	}
	a.Authorize(r.Header, key)
	if req.Beta != "" {
		r.Header.Set("anthropic-beta", req.Beta)
	}
	return r, nil, nil
}

func imageSource(u string) *aSource {
	if mt, data, ok := parseDataURL(u); ok {
		return &aSource{Type: "base64", MediaType: mt, Data: data}
	}
	return &aSource{Type: "url", URL: u}
}

func parseDataURL(u string) (mediaType, data string, ok bool) {
	rest, found := strings.CutPrefix(u, "data:")
	if !found {
		return "", "", false
	}
	meta, data, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	mediaType, isB64 := strings.CutSuffix(meta, ";base64")
	return mediaType, data, isB64
}

// anthropicToolChoice maps "auto" | "none" | "required" | {"function":...}.
func anthropicToolChoice(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none":
			return json.RawMessage(`{"type":"none"}`)
		case "required":
			return json.RawMessage(`{"type":"any"}`)
		}
		return json.RawMessage(`{"type":"auto"}`)
	}
	var obj struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Function.Name != "" {
		b, _ := json.Marshal(map[string]string{"type": "tool", "name": obj.Function.Name})
		return b
	}
	return nil
}

type aUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// canonical normalizes: Anthropic's input_tokens excludes cache reads and
// writes, while the canonical Input includes them.
func (u aUsage) canonical() schema.Usage {
	return schema.Usage{
		Input:       u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens,
		Output:      u.OutputTokens,
		CachedInput: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens,
	}
}

func anthropicFinish(reason string, sawTools bool) string {
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return schema.FinishLength
	case "tool_use":
		return schema.FinishToolCalls
	case "refusal":
		return schema.FinishContentFilter
	}
	if sawTools {
		return schema.FinishToolCalls
	}
	return schema.FinishStop
}

// ParseChat translates a complete Messages response.
func (Anthropic) ParseChat(body []byte) (*schema.ChatResponse, error) {
	var in struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      aUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	r := &schema.ChatResponse{ID: in.ID, Model: in.Model, Usage: in.Usage.canonical(), Raw: body}
	var text, reasoning strings.Builder
	for _, c := range in.Content {
		switch c.Type {
		case "text":
			text.WriteString(c.Text)
		case "thinking":
			reasoning.WriteString(c.Thinking)
		case "tool_use":
			r.ToolCalls = append(r.ToolCalls, schema.ToolCall{ID: c.ID, Name: c.Name, Arguments: string(c.Input)})
		}
	}
	r.Text, r.Reasoning = text.String(), reasoning.String()
	r.Finish = anthropicFinish(in.StopReason, len(r.ToolCalls) > 0)
	return r, nil
}

// Stream decodes Messages SSE events. For a client that speaks Messages,
// every event is also passed through as it is (EvRaw); the decoded events
// are then used only for usage and the end of the stream.
func (Anthropic) Stream(body io.Reader, req *schema.ChatRequest) Decoder {
	return &anthropicDecoder{r: sse.NewReader(body, sse.DefaultMaxLine), toolOrdinal: map[int]int{},
		raw: req.Format == schema.FormatAnthropic}
}

type anthropicDecoder struct {
	r           *sse.Reader
	q           queue
	usage       aUsage
	stop        string
	toolOrdinal map[int]int // content block index -> tool call number
	tools       int
	done        bool
	raw         bool // forward events as they are
	buf         []byte
}

type aEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage aUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *aUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (d *anthropicDecoder) Next() (schema.StreamEvent, error) {
	for {
		if ev, ok := d.q.pop(); ok {
			return ev, nil
		}
		if d.done {
			return schema.StreamEvent{}, io.EOF
		}
		raw, err := d.r.Next()
		if err == io.EOF {
			d.done = true
			return schema.StreamEvent{}, ErrTruncated
		}
		if err != nil {
			return schema.StreamEvent{}, err
		}
		var ev aEvent
		if err := json.Unmarshal(raw.Data, &ev); err != nil {
			continue
		}
		if d.raw && ev.Type != "error" {
			d.buf = append(d.buf[:0], raw.Data...) // keep: the queue outlives this read
			d.q.push(schema.StreamEvent{Kind: schema.EvRaw, Data: d.buf, Name: ev.Type})
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				d.usage = ev.Message.Usage
			}
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" && !d.raw {
				d.toolOrdinal[ev.Index] = d.tools
				d.q.push(schema.StreamEvent{Kind: schema.EvToolStart, ToolIndex: d.tools, ToolID: ev.ContentBlock.ID, ToolName: ev.ContentBlock.Name})
				d.tools++
			}
		case "content_block_delta":
			if ev.Delta == nil || d.raw {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				d.buf = append(d.buf[:0], ev.Delta.Text...)
				return schema.StreamEvent{Kind: schema.EvText, Data: d.buf}, nil
			case "thinking_delta":
				d.buf = append(d.buf[:0], ev.Delta.Thinking...)
				return schema.StreamEvent{Kind: schema.EvReasoning, Data: d.buf}, nil
			case "input_json_delta":
				if ev.Delta.PartialJSON == "" {
					continue
				}
				d.buf = append(d.buf[:0], ev.Delta.PartialJSON...)
				return schema.StreamEvent{Kind: schema.EvToolArgs, ToolIndex: d.toolOrdinal[ev.Index], Data: d.buf}, nil
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				d.stop = ev.Delta.StopReason
			}
			if ev.Usage != nil { // cumulative counts
				d.usage.OutputTokens = ev.Usage.OutputTokens
				d.usage.InputTokens = max(d.usage.InputTokens, ev.Usage.InputTokens)
				d.usage.CacheReadInputTokens = max(d.usage.CacheReadInputTokens, ev.Usage.CacheReadInputTokens)
				d.usage.CacheCreationInputTokens = max(d.usage.CacheCreationInputTokens, ev.Usage.CacheCreationInputTokens)
			}
		case "message_stop":
			d.done = true
			d.q.push(schema.StreamEvent{Kind: schema.EvFinish, Finish: anthropicFinish(d.stop, d.tools > 0)})
			d.q.push(schema.StreamEvent{Kind: schema.EvUsage, Usage: d.usage.canonical()})
		case "error":
			d.done = true
			msg, typ := "upstream error", ""
			if ev.Error != nil {
				msg, typ = ev.Error.Message, ev.Error.Type
			}
			class := schema.ClassUnavailable
			if typ == "rate_limit_error" {
				class = schema.ClassRateLimited
			}
			return schema.StreamEvent{Kind: schema.EvError, Err: &schema.UpstreamError{Status: 502, Class: class, Message: msg}}, nil
		}
	}
}

// ParseError reads {"type":"error","error":{"type":...,"message":...}}.
func (Anthropic) ParseError(status int, h http.Header, body []byte) *schema.UpstreamError {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(body, &e)
	ue := newError(status, h, e.Error.Message, body)
	if strings.Contains(e.Error.Message, "prompt is too long") {
		ue.Class = schema.ClassContextLength
	}
	return ue
}

// Embeddings is not offered by Anthropic.
func (Anthropic) Embeddings(context.Context, *config.Model, secret.Secret, []byte) (*http.Request, error) {
	return nil, fmt.Errorf("%w: embeddings", ErrUnsupported)
}

// ParseEmbeddings is never called for Anthropic.
func (Anthropic) ParseEmbeddings([]byte, string, int) ([]byte, schema.Usage, error) {
	return nil, schema.Usage{}, ErrUnsupported
}
