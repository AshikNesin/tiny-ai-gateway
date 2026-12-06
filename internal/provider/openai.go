package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
	"github.com/ashiknesin/tiny-ai-gateway/internal/sse"
)

// OpenAI speaks Chat Completions. The client already speaks this format, so
// the body is forwarded with two edits: the model name, and
// stream_options.include_usage so the gateway always learns token counts.
type OpenAI struct{}

// Authorize sets the bearer token. Local servers may have no key.
func (OpenAI) Authorize(h http.Header, key secret.Secret) {
	if !key.IsZero() {
		h.Set("Authorization", "Bearer "+key.Reveal())
	}
}

// Chat rewrites the raw body and posts it to /chat/completions.
func (o OpenAI) Chat(ctx context.Context, m *config.Model, key secret.Secret, req *schema.ChatRequest) (*http.Request, []string, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Raw, &body); err != nil {
		return nil, nil, err
	}
	body["model"], _ = json.Marshal(m.Upstream)
	delete(body, "include_reasoning") // our extension; OpenAI rejects unknown fields
	if req.Stream && !m.Provider.NoStreamOptions {
		body["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	r, err := newRequest(ctx, m.Provider.BaseURL+"/chat/completions", b)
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
}

func (u *openAIUsage) canonical() schema.Usage {
	if u == nil {
		return schema.Usage{}
	}
	return schema.Usage{Input: u.PromptTokens, Output: u.CompletionTokens,
		CachedInput: u.PromptTokensDetails.CachedTokens, Reasoning: u.CompletionTokensDetails.ReasoningTokens}
}

// ParseChat keeps the body as-is (Raw) and reads usage and finish reason.
func (OpenAI) ParseChat(body []byte) (*schema.ChatResponse, error) {
	var out struct {
		ID      string `json:"id"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *openAIUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	r := &schema.ChatResponse{ID: out.ID, Raw: body, Usage: out.Usage.canonical()}
	if len(out.Choices) > 0 {
		r.Finish = out.Choices[0].FinishReason
	}
	return r, nil
}

// Stream returns a decoder that passes chunks through (EvRaw) and also
// reports usage and the finish reason.
func (OpenAI) Stream(body io.Reader, req *schema.ChatRequest) Decoder {
	return &openAIDecoder{r: sse.NewReader(body, sse.DefaultMaxLine), wantUsage: req.IncludeUsage}
}

type openAIDecoder struct {
	r         *sse.Reader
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

func (d *openAIDecoder) Next() (schema.StreamEvent, error) {
	for {
		if ev, ok := d.q.pop(); ok {
			return ev, nil
		}
		if d.done {
			return schema.StreamEvent{}, io.EOF
		}
		ev, err := d.r.Next()
		if err == io.EOF {
			d.done = true
			if d.finished {
				return schema.StreamEvent{}, io.EOF
			}
			return schema.StreamEvent{}, ErrTruncated
		}
		if err != nil {
			return schema.StreamEvent{}, err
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
			return schema.StreamEvent{Kind: schema.EvRaw, Data: data}, nil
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
			d.q.push(schema.StreamEvent{Kind: schema.EvRaw, Data: d.buf, RawHasUsage: c.Usage != nil})
		}
		if c.Usage != nil {
			d.q.push(schema.StreamEvent{Kind: schema.EvUsage, Usage: c.Usage.canonical()})
		}
		for _, ch := range c.Choices {
			if ch.FinishReason != "" {
				d.finished = true
				d.q.push(schema.StreamEvent{Kind: schema.EvFinish, Finish: ch.FinishReason})
				break
			}
		}
	}
}

func (d *openAIDecoder) errorEvent(data []byte) schema.StreamEvent {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(data, &e)
	d.done, d.finished = true, true
	return schema.StreamEvent{Kind: schema.EvError, Err: &schema.UpstreamError{Status: 502, Class: schema.ClassUnavailable, Message: e.Error.Message}}
}

// ParseError reads {"error":{"message":...}}.
func (OpenAI) ParseError(status int, h http.Header, body []byte) *schema.UpstreamError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	json.Unmarshal(body, &e)
	ue := newError(status, h, e.Error.Message, body)
	if c, _ := e.Error.Code.(string); c == "context_length_exceeded" {
		ue.Class = schema.ClassContextLength
	}
	return ue
}

// Embeddings forwards the body with the model swapped.
func (o OpenAI) Embeddings(ctx context.Context, m *config.Model, key secret.Secret, body []byte) (*http.Request, error) {
	var b map[string]json.RawMessage
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, err
	}
	b["model"], _ = json.Marshal(m.Upstream)
	out, _ := json.Marshal(b)
	r, err := newRequest(ctx, m.Provider.BaseURL+"/embeddings", out)
	if err != nil {
		return nil, err
	}
	o.Authorize(r.Header, key)
	return r, nil
}

// ParseEmbeddings returns the body unchanged with its usage.
func (OpenAI) ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, schema.Usage, error) {
	var out struct {
		Usage *struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, schema.Usage{}, err
	}
	if out.Usage == nil || out.Usage.PromptTokens == 0 {
		return body, estimateEmbeddingUsage(inputBytes), nil
	}
	return body, schema.Usage{Input: out.Usage.PromptTokens}, nil
}
