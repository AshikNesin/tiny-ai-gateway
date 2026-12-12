package provider

import (
	"bytes"
	"encoding/json"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

// UsageTap collects token usage from passthrough responses without
// changing them. It understands every usage shape the three wire formats
// use: OpenAI Chat ("usage.prompt_tokens"), OpenAI Responses and Anthropic
// ("usage.input_tokens", also inside "message" and "response"), and Gemini
// ("usageMetadata"). Counts in a stream are cumulative, so each field keeps
// its largest value.
type UsageTap struct {
	kind  string
	u     schema.Usage
	model string
	seen  bool
}

// NewUsageTap returns a tap for a provider kind.
func NewUsageTap(kind string) *UsageTap { return &UsageTap{kind: kind} }

type tapUsage struct {
	PromptTokens       int `json:"prompt_tokens"`
	CompletionTokens   int `json:"completion_tokens"`
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	CacheRead          int `json:"cache_read_input_tokens"`
	CacheCreation      int `json:"cache_creation_input_tokens"`
	PromptTokensDetail struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetail struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	InputDetail struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputDetail struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	reportedCost
}

type tapEnvelope struct {
	Model   string    `json:"model"`
	Usage   *tapUsage `json:"usage"`
	Message *struct {
		Model string    `json:"model"`
		Usage *tapUsage `json:"usage"`
	} `json:"message"`
	Response *struct {
		Model string    `json:"model"`
		Usage *tapUsage `json:"usage"`
	} `json:"response"`
	UsageMetadata *gUsage `json:"usageMetadata"`
	ModelVersion  string  `json:"modelVersion"`
}

var usageWord = []byte(`"usage`) // matches "usage" and "usageMetadata"

// Feed inspects one JSON document (a whole body or one SSE event's data).
// Documents that do not mention usage are skipped without parsing.
func (t *UsageTap) Feed(data []byte) {
	if !bytes.Contains(data, usageWord) && t.model != "" {
		return
	}
	var e tapEnvelope
	if json.Unmarshal(data, &e) != nil {
		return
	}
	for _, m := range []string{e.Model, e.ModelVersion} {
		if t.model == "" && m != "" {
			t.model = m
		}
	}
	if e.Message != nil {
		if t.model == "" {
			t.model = e.Message.Model
		}
		t.add(e.Message.Usage)
	}
	if e.Response != nil {
		if t.model == "" {
			t.model = e.Response.Model
		}
		t.add(e.Response.Usage)
	}
	t.add(e.Usage)
	if e.UsageMetadata != nil {
		t.merge(e.UsageMetadata.canonical())
	}
}

func (t *UsageTap) add(u *tapUsage) {
	if u == nil {
		return
	}
	var c schema.Usage
	switch {
	case u.PromptTokens > 0 || u.CompletionTokens > 0: // OpenAI Chat
		c = schema.Usage{Input: u.PromptTokens, Output: u.CompletionTokens,
			CachedInput: u.PromptTokensDetail.CachedTokens, Reasoning: u.CompletionDetail.ReasoningTokens}
	case t.kind == config.KindAnthropic:
		c = aUsage{u.InputTokens, u.OutputTokens, u.CacheRead, u.CacheCreation}.canonical()
	default: // OpenAI Responses: input_tokens already includes cached
		c = schema.Usage{Input: u.InputTokens, Output: u.OutputTokens,
			CachedInput: u.InputDetail.CachedTokens, Reasoning: u.OutputDetail.ReasoningTokens}
	}
	c.CostUSD = u.usd()
	t.merge(c)
}

func (t *UsageTap) merge(c schema.Usage) {
	if c.IsZero() && c.CachedInput == 0 {
		return
	}
	t.seen = true
	t.u.Input = max(t.u.Input, c.Input)
	t.u.Output = max(t.u.Output, c.Output)
	t.u.CachedInput = max(t.u.CachedInput, c.CachedInput)
	t.u.CacheWrite = max(t.u.CacheWrite, c.CacheWrite)
	t.u.Reasoning = max(t.u.Reasoning, c.Reasoning)
	t.u.CostUSD = max(t.u.CostUSD, c.CostUSD)
}

// FeedTail finds the last "usageMetadata" object in buf. Gemini's
// non-SSE stream is one large JSON array; only its tail is kept, and the
// final usage is near the end.
func (t *UsageTap) FeedTail(buf []byte) {
	i := bytes.LastIndex(buf, []byte(`"usageMetadata"`))
	if i < 0 {
		return
	}
	j := bytes.IndexByte(buf[i:], '{')
	if j < 0 {
		return
	}
	var u gUsage
	if json.NewDecoder(bytes.NewReader(buf[i+j:])).Decode(&u) == nil {
		t.merge(u.canonical())
	}
}

// Usage returns what was seen and whether anything was.
func (t *UsageTap) Usage() (schema.Usage, bool) { return t.u, t.seen }

// Model returns the model name the upstream reported, if any.
func (t *UsageTap) Model() string { return t.model }
