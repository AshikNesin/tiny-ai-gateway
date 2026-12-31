package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// OpenAI speaks Chat Completions. When the client speaks it too, the body
// is forwarded with two edits: the model name, and
// stream_options.include_usage so the gateway always learns token counts.
// When the client speaks Anthropic Messages, the body is built from the
// canonical request and the answer decoded into canonical events.
type OpenAI struct{}

// Authorize sets the bearer token. Local servers may have no key.
func (OpenAI) Authorize(h http.Header, key string) {
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
}

// Chat rewrites the raw body, or builds one, and posts it to
// /chat/completions.
func (o OpenAI) Chat(ctx context.Context, m *Model, key string, req *ChatRequest) (*http.Request, []string, error) {
	if req.Format == FormatAnthropic {
		b, err := json.Marshal(openAIBody(m, req))
		if err != nil {
			return nil, nil, err
		}
		r, err := newRequest(ctx, m.BaseURL+"/chat/completions", b)
		if err != nil {
			return nil, nil, err
		}
		o.Authorize(r.Header, key)
		return r, dropped(req.Fields, openAISupported), nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Raw, &body); err != nil {
		return nil, nil, err
	}
	body["model"], _ = json.Marshal(m.Upstream)
	delete(body, "include_reasoning") // our extension; OpenAI rejects unknown fields
	if req.Stream && !m.NoStreamOptions {
		body["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	r, err := newRequest(ctx, m.BaseURL+"/chat/completions", b)
	if err != nil {
		return nil, nil, err
	}
	o.Authorize(r.Header, key)
	return r, nil, nil
}

type openAIUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	reportedCost
}

// reportedCost is the cost a provider puts next to the token counts. Only
// OpenRouter sends one today: "cost", in credits worth one dollar each.
// With BYOK (the caller's own provider key) "cost" is only OpenRouter's
// fee, and the provider's charge is in cost_details.upstream_inference_cost.
type reportedCost struct {
	Cost        float64 `json:"cost"`
	IsBYOK      bool    `json:"is_byok"`
	CostDetails struct {
		UpstreamInferenceCost float64 `json:"upstream_inference_cost"`
	} `json:"cost_details"`
}

// usd returns the whole cost of the request in dollars; 0 if not reported.
func (c reportedCost) usd() float64 {
	if c.IsBYOK {
		return c.Cost + c.CostDetails.UpstreamInferenceCost
	}
	return c.Cost
}

func (u *openAIUsage) canonical() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{Input: u.PromptTokens, Output: u.CompletionTokens,
		CachedInput: u.PromptTokensDetails.CachedTokens, Reasoning: u.CompletionTokensDetails.ReasoningTokens,
		CostUSD: u.usd()}
}

// ParseChat keeps the body as-is (Raw) and also decodes it, for clients
// that speak another format.
func (OpenAI) ParseChat(body []byte) (*ChatResponse, error) {
	var out struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          *string `json:"content"`
				ReasoningContent string  `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *openAIUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	r := &ChatResponse{ID: out.ID, Model: out.Model, Raw: body, Usage: out.Usage.canonical()}
	if len(out.Choices) > 0 {
		c := out.Choices[0]
		r.Finish = c.FinishReason
		if c.Message.Content != nil {
			r.Text = *c.Message.Content
		}
		r.Reasoning = c.Message.ReasoningContent
		for _, tc := range c.Message.ToolCalls {
			r.ToolCalls = append(r.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
	}
	return r, nil
}

// Stream returns a decoder that passes chunks through (EvRaw) and also
// reports usage and the finish reason. For a client that speaks another
// format, it decodes every chunk into canonical events instead.
func (OpenAI) Stream(body io.Reader, req *ChatRequest) Decoder {
	d := &openAIDecoder{r: NewSSEReader(body, SSEMaxLine), wantUsage: req.IncludeUsage}
	if req.Format == FormatAnthropic {
		return &openAITranslator{d: d}
	}
	return d
}

type openAIDecoder struct {
	r         *SSEReader
	q         queue
	wantUsage bool
	finished  bool
	done      bool
	buf       []byte
}

var (
	doneMarker   = []byte("[DONE]")
	usageMarker  = []byte(`"usage":{`)
	usageSpaced  = []byte(`"usage": {`)
	finishMarker = []byte(`"finish_reason":"`)
	finishSpaced = []byte(`"finish_reason": "`)
	errorMarker  = []byte(`"error"`)
)

func (d *openAIDecoder) Next() (StreamEvent, error) {
	for {
		if ev, ok := d.q.pop(); ok {
			return ev, nil
		}
		if d.done {
			return StreamEvent{}, io.EOF
		}
		ev, err := d.r.Next()
		if err == io.EOF {
			d.done = true
			if d.finished {
				return StreamEvent{}, io.EOF
			}
			return StreamEvent{}, ErrTruncated
		}
		if err != nil {
			return StreamEvent{}, err
		}
		data := ev.Data
		if bytes.Equal(data, doneMarker) {
			// [DONE] is a clean end even if no chunk carried a finish
			// reason (some compatible servers omit it).
			d.done, d.finished = true, true
			continue
		}
		// Most chunks carry one token and no usage: copy them through
		// without decoding. Only chunks that mention usage, a finish
		// reason or an error are parsed.
		hasUsage, hasFinish := bytes.Contains(data, usageMarker) || bytes.Contains(data, usageSpaced), bytes.Contains(data, finishMarker) || bytes.Contains(data, finishSpaced)
		if !hasUsage && !hasFinish {
			if bytes.HasPrefix(data, []byte(`{"error"`)) || (bytes.Contains(data, errorMarker) && !bytes.Contains(data, []byte(`"choices"`))) {
				return d.errorEvent(data), nil
			}
			return StreamEvent{Kind: EvRaw, Data: data}, nil
		}
		var c struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *openAIUsage `json:"usage"`
		}
		json.Unmarshal(data, &c)
		usageOnly := c.Usage != nil && len(c.Choices) == 0
		if !usageOnly || d.wantUsage {
			d.buf = append(d.buf[:0], data...) // keep: the queue outlives this read
			d.q.push(StreamEvent{Kind: EvRaw, Data: d.buf, RawHasUsage: c.Usage != nil})
		}
		if c.Usage != nil {
			d.q.push(StreamEvent{Kind: EvUsage, Usage: c.Usage.canonical()})
		}
		for _, ch := range c.Choices {
			if ch.FinishReason != "" {
				d.finished = true
				d.q.push(StreamEvent{Kind: EvFinish, Finish: ch.FinishReason})
				break
			}
		}
	}
}

func (d *openAIDecoder) errorEvent(data []byte) StreamEvent {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(data, &e)
	d.done, d.finished = true, true
	return StreamEvent{Kind: EvError, Err: &UpstreamError{Status: 502, Class: ClassUnavailable, Message: e.Error.Message}}
}

// ParseError reads {"error":{"message":...}}.
func (OpenAI) ParseError(status int, h http.Header, body []byte) *UpstreamError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(body, &e)
	ue := newError(status, h, e.Error.Message, body)
	if c, _ := e.Error.Code.(string); c == "context_length_exceeded" {
		ue.Class = ClassContextLength
	}
	return ue
}

// Embeddings forwards the body with the model swapped.
func (o OpenAI) Embeddings(ctx context.Context, m *Model, key string, body []byte) (*http.Request, error) {
	var b map[string]json.RawMessage
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, err
	}
	b["model"], _ = json.Marshal(m.Upstream)
	out, _ := json.Marshal(b)
	r, err := newRequest(ctx, m.BaseURL+"/embeddings", out)
	if err != nil {
		return nil, err
	}
	o.Authorize(r.Header, key)
	return r, nil
}

// ParseEmbeddings returns the body unchanged with its usage.
func (OpenAI) ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, Usage, error) {
	var out struct {
		Usage *struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, Usage{}, err
	}
	if out.Usage == nil || out.Usage.PromptTokens == 0 {
		return body, estimateEmbeddingUsage(inputBytes), nil
	}
	return body, Usage{Input: out.Usage.PromptTokens}, nil
}

// openAISupported lists the fields openAIBody sends, in OpenAI names.
var openAISupported = map[string]bool{
	"model": true, "messages": true, "tools": true, "tool_choice": true, "max_tokens": true,
	"temperature": true, "top_p": true, "stop": true, "stream": true,
}

// openAIBody builds a Chat Completions body from a canonical request.
func openAIBody(m *Model, req *ChatRequest) map[string]any {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type call struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	type msg struct {
		Role       string `json:"role"`
		Content    any    `json:"content"`
		ToolCalls  []call `json:"tool_calls,omitempty"`
		ToolCallID string `json:"tool_call_id,omitempty"`
	}
	msgs := make([]msg, 0, len(req.Messages))
	for _, cm := range req.Messages {
		om := msg{Role: cm.Role, ToolCallID: cm.ToolCallID}
		hasImage := false
		for _, p := range cm.Parts {
			hasImage = hasImage || p.Kind == PartImage
		}
		switch {
		case hasImage:
			parts := []map[string]any{}
			for _, p := range cm.Parts {
				if p.Kind == PartImage {
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": p.ImageURL}})
				} else {
					parts = append(parts, map[string]any{"type": "text", "text": p.Text})
				}
			}
			om.Content = parts
		case len(cm.Parts) > 0 || len(cm.ToolCalls) == 0:
			om.Content = cm.Text()
		} // an assistant turn with only tool calls has content null
		for _, tc := range cm.ToolCalls {
			om.ToolCalls = append(om.ToolCalls, call{ID: tc.ID, Type: "function", Function: fn{tc.Name, tc.Arguments}})
		}
		msgs = append(msgs, om)
	}
	body := map[string]any{"model": m.Upstream, "messages": msgs}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			f := map[string]any{"name": t.Name, "description": t.Description}
			if len(t.Parameters) > 0 {
				f["parameters"] = t.Parameters
			}
			tools = append(tools, map[string]any{"type": "function", "function": f})
		}
		body["tools"] = tools
		if len(req.ToolChoice) > 0 {
			body["tool_choice"] = req.ToolChoice
		}
	}
	if req.MaxTokens != nil {
		// OpenAI's own API wants max_completion_tokens (its reasoning
		// models reject max_tokens); most compatible servers know only
		// max_tokens.
		if strings.Contains(m.BaseURL, "api.openai.com") || needsMaxCompletionTokens(m.Upstream) {
			body["max_completion_tokens"] = *req.MaxTokens
		} else {
			body["max_tokens"] = *req.MaxTokens
		}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if req.Stream {
		body["stream"] = true
		if !m.NoStreamOptions {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	return body
}

// needsMaxCompletionTokens reports whether a model name is one of OpenAI's
// that reject max_tokens, wherever it is hosted: the o-series ("o3",
// "o4-mini") and gpt-5 and later ("gpt-5.1", "openai/gpt-6.1-terra"). A
// gateway that resells them passes the rejection on (ADR-0056). Older and
// other names ("gpt-4o", "gpt-oss-120b") keep max_tokens.
func needsMaxCompletionTokens(upstream string) bool {
	name := upstream[strings.LastIndex(upstream, "/")+1:]
	digits := func(s string) int { // the number s starts with, or -1
		end := 0
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			end++
		}
		n, err := strconv.Atoi(s[:end])
		if err != nil {
			return -1
		}
		return n
	}
	if v, ok := strings.CutPrefix(name, "gpt-"); ok {
		return digits(v) >= 5
	}
	if v, ok := strings.CutPrefix(name, "o"); ok {
		return digits(v) >= 1
	}
	return false
}

// openAITranslator decodes every chunk into canonical events, for clients
// that do not speak Chat Completions. It reuses openAIDecoder for the end
// of stream, usage and errors, and reads the deltas itself.
type openAITranslator struct {
	d *openAIDecoder
	q queue
}

func (t *openAITranslator) Next() (StreamEvent, error) {
	for {
		if ev, ok := t.q.pop(); ok {
			return ev, nil
		}
		ev, err := t.d.Next()
		if err != nil || ev.Kind != EvRaw {
			return ev, err // usage, finish, error, end of stream
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(ev.Data, &c) != nil || len(c.Choices) == 0 {
			continue
		}
		dl := c.Choices[0].Delta
		if dl.ReasoningContent != "" {
			t.q.push(StreamEvent{Kind: EvReasoning, Data: []byte(dl.ReasoningContent)})
		}
		if dl.Content != "" {
			t.q.push(StreamEvent{Kind: EvText, Data: []byte(dl.Content)})
		}
		for _, tc := range dl.ToolCalls {
			if tc.ID != "" || tc.Function.Name != "" {
				t.q.push(StreamEvent{Kind: EvToolStart, ToolIndex: tc.Index, ToolID: tc.ID, ToolName: tc.Function.Name})
			}
			if tc.Function.Arguments != "" {
				t.q.push(StreamEvent{Kind: EvToolArgs, ToolIndex: tc.Index, Data: []byte(tc.Function.Arguments)})
			}
		}
	}
}
