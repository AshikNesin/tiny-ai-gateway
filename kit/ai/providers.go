package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// AnthropicVersion is the anthropic-version header sent to the Messages API.
const AnthropicVersion = "2023-06-01"

type providerInfo struct {
	kind    string // "anthropic" or "openai"
	baseURL string
	keyEnv  string
}

// providers is the built-in catalog: where each provider's API is and
// which variable holds its key.
var providers = map[string]providerInfo{
	"anthropic":             {"anthropic", "https://api.anthropic.com", "ANTHROPIC_API_KEY"},
	"openai":                {"openai", "https://api.openai.com/v1", "OPENAI_API_KEY"},
	"openrouter":            {"openai", "https://openrouter.ai/api/v1", "OPENROUTER_API_KEY"},
	"groq":                  {"openai", "https://api.groq.com/openai/v1", "GROQ_API_KEY"},
	"xai":                   {"openai", "https://api.x.ai/v1", "XAI_API_KEY"},
	"mistral":               {"openai", "https://api.mistral.ai/v1", "MISTRAL_API_KEY"},
	"deepseek":              {"openai", "https://api.deepseek.com/v1", "DEEPSEEK_API_KEY"},
	"cloudflare-ai-gateway": {"openai", "", "CLOUDFLARE_API_KEY"},
}

// Default max tokens when a request sets none (Anthropic requires one).
const defaultMaxTokens = 16000

type httpBackend struct {
	kind     string
	provider string
	baseURL  string
	headers  map[string]string
	client   *http.Client
	embedMod string
	getenv   func(string) string
	apiKey   string
}

func newHTTPBackend(cfg Config, provider string) (*httpBackend, error) {
	info, known := providers[provider]
	b := &httpBackend{provider: provider, client: cfg.HTTPClient, embedMod: cfg.EmbeddingModel, getenv: cfg.Getenv, headers: map[string]string{}}
	if b.embedMod == "" {
		b.embedMod = "text-embedding-3-small"
	}
	switch {
	case cfg.BaseURL != "" && known && info.kind == "anthropic":
		b.kind, b.baseURL = "anthropic", cfg.BaseURL
	case cfg.BaseURL != "":
		b.kind, b.baseURL = "openai", cfg.BaseURL
	case known:
		b.kind, b.baseURL = info.kind, info.baseURL
	default:
		return nil, fmt.Errorf("ai: unknown provider %q; set BaseURL to use a custom OpenAI-compatible endpoint", provider)
	}
	b.baseURL = strings.TrimRight(b.baseURL, "/")
	key := cfg.APIKey
	if key == "" && known && (cfg.BaseURL == "" || info.kind == "anthropic") {
		key = cfg.Getenv(info.keyEnv)
	}
	b.apiKey = key
	if provider == "cloudflare-ai-gateway" && cfg.BaseURL == "" {
		account, gateway := cfg.Getenv("CLOUDFLARE_ACCOUNT_ID"), cfg.Getenv("CLOUDFLARE_GATEWAY_ID")
		if account == "" || gateway == "" {
			return nil, errors.New("ai: cloudflare-ai-gateway needs CLOUDFLARE_ACCOUNT_ID and CLOUDFLARE_GATEWAY_ID")
		}
		b.baseURL = fmt.Sprintf("https://gateway.ai.cloudflare.com/v1/%s/%s/compat", account, gateway)
		if key != "" {
			b.headers["cf-aig-authorization"] = "Bearer " + key
		}
		b.apiKey = ""
	}
	for k, v := range cfg.Headers {
		b.headers[k] = v
	}
	return b, nil
}

func (b *httpBackend) Generate(ctx context.Context, call *Call) (*Response, error) {
	if b.kind == "anthropic" {
		return b.anthropic(ctx, call, nil)
	}
	return b.openai(ctx, call, nil)
}

func (b *httpBackend) Stream(ctx context.Context, call *Call, onText func(string) error) (*Response, error) {
	if onText == nil {
		onText = func(string) error { return nil }
	}
	if b.kind == "anthropic" {
		return b.anthropic(ctx, call, onText)
	}
	return b.openai(ctx, call, onText)
}

// post sends body as JSON and returns the response for a 2xx answer; any
// other status is an error carrying the provider's message.
func (b *httpBackend) post(ctx context.Context, path string, body any, auth func(*http.Request)) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	auth(req)
	for k, v := range b.headers {
		req.Header.Set(k, v)
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.provider, err)
	}
	if res.StatusCode >= 200 && res.StatusCode <= 299 {
		return res, nil
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return nil, &APIError{Provider: b.provider, Status: res.StatusCode, Message: errorMessage(data)}
}

// APIError is a non-2xx answer from a provider.
type APIError struct {
	Provider string
	Status   int
	Message  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: %d %s", e.Provider, e.Status, e.Message)
}

// errorMessage reads {"error":{"message"}} (both APIs) or the raw body.
func errorMessage(data []byte) string {
	var body struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &body) == nil && body.Error.Message != "" {
		if body.Error.Type != "" {
			return body.Error.Type + ": " + body.Error.Message
		}
		return body.Error.Message
	}
	return strings.TrimSpace(string(data))
}

// ── Anthropic Messages API ──────────────────────────────────────────────

func (b *httpBackend) anthropicAuth(r *http.Request) {
	if b.apiKey != "" {
		r.Header.Set("x-api-key", b.apiKey)
	}
	r.Header.Set("anthropic-version", AnthropicVersion)
}

func anthropicContent(m Message) any {
	if len(m.Parts) == 0 {
		return m.Content
	}
	blocks := make([]map[string]any, 0, len(m.Parts))
	for _, p := range m.Parts {
		switch p.Type {
		case "image":
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{
				"type": "base64", "media_type": p.MimeType, "data": base64.StdEncoding.EncodeToString(p.Data)}})
		case "file":
			typ := "document"
			if strings.HasPrefix(p.MimeType, "image/") {
				typ = "image"
			}
			blocks = append(blocks, map[string]any{"type": typ, "source": map[string]any{
				"type": "base64", "media_type": p.MimeType, "data": base64.StdEncoding.EncodeToString(p.Data)}})
		default:
			blocks = append(blocks, map[string]any{"type": "text", "text": p.Text})
		}
	}
	return blocks
}

func (b *httpBackend) anthropicBody(call *Call, stream bool) map[string]any {
	msgs := make([]map[string]any, 0, len(call.Messages))
	for _, m := range call.Messages {
		msgs = append(msgs, map[string]any{"role": m.Role, "content": anthropicContent(m)})
	}
	maxTokens := call.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}
	body := map[string]any{"model": call.Model, "max_tokens": maxTokens, "messages": msgs}
	if call.System != "" {
		body["system"] = call.System
	}
	if call.Temperature != nil {
		body["temperature"] = *call.Temperature
	}
	outCfg := map[string]any{}
	if call.Reasoning != "" {
		effort := call.Reasoning
		if effort == "minimal" {
			effort = "low"
		}
		outCfg["effort"] = effort
	}
	if call.Output != nil {
		outCfg["format"] = map[string]any{"type": "json_schema", "schema": call.Output.Schema}
	}
	if len(outCfg) > 0 {
		body["output_config"] = outCfg
	}
	if stream {
		body["stream"] = true
	}
	return body
}

type anthropicMessage struct {
	Model      string `json:"model"`
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	StopDetails *struct {
		Category    string `json:"category"`
		Explanation string `json:"explanation"`
	} `json:"stop_details"`
}

func anthropicStop(reason string) StopReason {
	switch reason {
	case "max_tokens":
		return StopLength
	case "tool_use":
		return StopToolUse
	case "refusal":
		return StopRefusal
	}
	return StopDone
}

func (m *anthropicMessage) response() *Response {
	r := &Response{Model: m.Model, StopReason: anthropicStop(m.StopReason),
		Usage: Usage{InputTokens: m.Usage.InputTokens, OutputTokens: m.Usage.OutputTokens}}
	if m.StopDetails != nil {
		r.ErrorMessage = m.StopDetails.Explanation
	}
	for _, c := range m.Content {
		switch c.Type {
		case "text":
			r.Content = append(r.Content, Block{Type: "text", Text: c.Text})
		case "thinking":
			r.Content = append(r.Content, Block{Type: "thinking", Text: c.Thinking})
		case "tool_use":
			r.Content = append(r.Content, Block{Type: "toolCall", ToolID: c.ID, ToolName: c.Name, Arguments: c.Input})
		}
	}
	return r
}

func (b *httpBackend) anthropic(ctx context.Context, call *Call, onText func(string) error) (*Response, error) {
	res, err := b.post(ctx, "/v1/messages", b.anthropicBody(call, onText != nil), b.anthropicAuth)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if onText == nil {
		var m anthropicMessage
		if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
			return nil, fmt.Errorf("anthropic: decode response: %w", err)
		}
		return m.response(), nil
	}
	// Server-sent events: message_start, content_block_start/delta/stop,
	// message_delta (stop_reason, usage), message_stop, error.
	r := &Response{StopReason: StopDone}
	var text strings.Builder
	err = readSSE(res.Body, func(data []byte) (bool, error) {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Model string `json:"model"`
				Usage struct {
					InputTokens int `json:"input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Delta struct {
				Type       string `json:"type"`
				Text       string `json:"text"`
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, fmt.Errorf("anthropic: decode event: %w", err)
		}
		switch ev.Type {
		case "message_start":
			r.Model, r.Usage.InputTokens = ev.Message.Model, ev.Message.Usage.InputTokens
		case "content_block_delta":
			if ev.Delta.Type == "text_delta" {
				text.WriteString(ev.Delta.Text)
				return false, onText(ev.Delta.Text)
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				r.StopReason = anthropicStop(ev.Delta.StopReason)
			}
			r.Usage.OutputTokens = ev.Usage.OutputTokens
		case "message_stop":
			return true, nil
		case "error":
			r.StopReason, r.ErrorMessage = StopError, ev.Error.Message
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if text.Len() > 0 {
		r.Content = []Block{{Type: "text", Text: text.String()}}
	}
	return r, nil
}

// readSSE calls onData with each event's data until it reports done, the
// data is "[DONE]", or the body ends.
func readSSE(body io.Reader, onData func([]byte) (done bool, err error)) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var data []byte
	flush := func() (bool, error) {
		if len(data) == 0 {
			return false, nil
		}
		d := data
		data = nil
		if string(d) == "[DONE]" {
			return true, nil
		}
		return onData(d)
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if done, err := flush(); done || err != nil {
				return err
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimPrefix(v, " ")...)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	_, err := flush()
	return err
}

// ── OpenAI-compatible chat completions ──────────────────────────────────

func (b *httpBackend) openaiAuth(r *http.Request) {
	if b.apiKey != "" {
		r.Header.Set("Authorization", "Bearer "+b.apiKey)
	}
}

func dataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func openaiContent(m Message) any {
	if len(m.Parts) == 0 {
		return m.Content
	}
	parts := make([]map[string]any, 0, len(m.Parts))
	for _, p := range m.Parts {
		switch {
		case p.Type == "image" || (p.Type == "file" && strings.HasPrefix(p.MimeType, "image/")):
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL(p.MimeType, p.Data)}})
		case p.Type == "file":
			parts = append(parts, map[string]any{"type": "file", "file": map[string]any{
				"filename": "document" + extension(p.MimeType), "file_data": dataURL(p.MimeType, p.Data)}})
		default:
			parts = append(parts, map[string]any{"type": "text", "text": p.Text})
		}
	}
	return parts
}

func extension(mime string) string {
	if _, sub, ok := strings.Cut(mime, "/"); ok && sub != "" {
		return "." + sub
	}
	return ""
}

func (b *httpBackend) openaiBody(call *Call, stream bool) map[string]any {
	var msgs []map[string]any
	if call.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": call.System})
	}
	for _, m := range call.Messages {
		msgs = append(msgs, map[string]any{"role": m.Role, "content": openaiContent(m)})
	}
	body := map[string]any{"model": call.Model, "messages": msgs}
	if call.MaxTokens > 0 {
		if b.provider == "openai" {
			body["max_completion_tokens"] = call.MaxTokens
		} else {
			body["max_tokens"] = call.MaxTokens
		}
	}
	if call.Temperature != nil {
		body["temperature"] = *call.Temperature
	}
	if call.Reasoning != "" {
		body["reasoning_effort"] = call.Reasoning
	}
	if call.Output != nil {
		body["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{
			"name": call.Output.Name, "description": call.Output.Description, "parameters": call.Output.Schema}}}
		body["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": call.Output.Name}}
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

func openaiStop(reason string) StopReason {
	switch reason {
	case "length":
		return StopLength
	case "tool_calls", "function_call":
		return StopToolUse
	case "content_filter":
		return StopRefusal
	}
	return StopDone
}

type openaiUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

func (b *httpBackend) openai(ctx context.Context, call *Call, onText func(string) error) (*Response, error) {
	res, err := b.post(ctx, "/chat/completions", b.openaiBody(call, onText != nil), b.openaiAuth)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if onText == nil {
		var body struct {
			Model   string `json:"model"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Content          *string `json:"content"`
					Refusal          *string `json:"refusal"`
					ReasoningContent string  `json:"reasoning_content"`
					ToolCalls        []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
			Usage openaiUsage `json:"usage"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			return nil, fmt.Errorf("%s: decode response: %w", b.provider, err)
		}
		if len(body.Choices) == 0 {
			return nil, fmt.Errorf("%s: response has no choices", b.provider)
		}
		ch := body.Choices[0]
		r := &Response{Model: body.Model, StopReason: openaiStop(ch.FinishReason),
			Usage: Usage{InputTokens: body.Usage.PromptTokens, OutputTokens: body.Usage.CompletionTokens}}
		if ch.Message.Refusal != nil && *ch.Message.Refusal != "" {
			r.StopReason, r.ErrorMessage = StopRefusal, *ch.Message.Refusal
		}
		if ch.Message.ReasoningContent != "" {
			r.Content = append(r.Content, Block{Type: "thinking", Text: ch.Message.ReasoningContent})
		}
		if ch.Message.Content != nil && *ch.Message.Content != "" {
			r.Content = append(r.Content, Block{Type: "text", Text: *ch.Message.Content})
		}
		for _, tc := range ch.Message.ToolCalls {
			args := json.RawMessage(tc.Function.Arguments)
			if !json.Valid(args) {
				args = nil
			}
			r.Content = append(r.Content, Block{Type: "toolCall", ToolID: tc.ID, ToolName: tc.Function.Name, Arguments: args})
		}
		return r, nil
	}
	r := &Response{StopReason: StopDone}
	var text strings.Builder
	err = readSSE(res.Body, func(data []byte) (bool, error) {
		var ch struct {
			Model   string `json:"model"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *openaiUsage `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &ch); err != nil {
			return false, fmt.Errorf("%s: decode chunk: %w", b.provider, err)
		}
		if ch.Error != nil {
			r.StopReason, r.ErrorMessage = StopError, ch.Error.Message
			return true, nil
		}
		if ch.Model != "" {
			r.Model = ch.Model
		}
		if ch.Usage != nil {
			r.Usage = Usage{InputTokens: ch.Usage.PromptTokens, OutputTokens: ch.Usage.CompletionTokens}
		}
		for _, c := range ch.Choices {
			if c.FinishReason != "" {
				r.StopReason = openaiStop(c.FinishReason)
			}
			if c.Delta.Content != "" {
				text.WriteString(c.Delta.Content)
				if err := onText(c.Delta.Content); err != nil {
					return false, err
				}
			}
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if text.Len() > 0 {
		r.Content = []Block{{Type: "text", Text: text.String()}}
	}
	return r, nil
}

// ── Embeddings ──────────────────────────────────────────────────────────

// Embed returns one vector per text through the OpenAI-compatible
// embeddings API. With BaseURL the call goes there, with the same key and
// headers; otherwise it goes to OpenAI with Config.APIKey or
// OPENAI_API_KEY (an Anthropic client, which has no embeddings API, uses
// OPENAI_API_KEY only).
func (c *Client) Embed(ctx context.Context, texts ...string) ([][]float64, error) {
	var b *httpBackend
	if hb, ok := c.backend.(*httpBackend); ok {
		b = hb
	}
	if b == nil {
		return nil, errors.New("ai: Embed needs an HTTP provider")
	}
	target := b
	if b.kind == "anthropic" {
		// The client's key is Anthropic's: never send it to OpenAI.
		key := c.cfg.Getenv("OPENAI_API_KEY")
		target = &httpBackend{kind: "openai", provider: "openai", baseURL: providers["openai"].baseURL,
			client: b.client, headers: map[string]string{}, apiKey: key, embedMod: b.embedMod}
	}
	res, err := target.post(ctx, "/embeddings", map[string]any{"model": target.embedMod, "input": texts}, target.openaiAuth)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var body struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s: decode embeddings: %w", target.provider, err)
	}
	out := make([][]float64, len(texts))
	for _, d := range body.Data {
		if d.Index >= 0 && d.Index < len(out) {
			out[d.Index] = d.Embedding
		}
	}
	return out, nil
}
