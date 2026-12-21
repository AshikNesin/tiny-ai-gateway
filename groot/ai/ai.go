// Package ai is groot's provider-agnostic LLM client (packages/ai,
// docs/features/ai-inference.md) over plain net/http. It serves no routes.
//
// A model is named "provider/model", as DEFAULT_MODEL holds it:
//
//	c, err := ai.FromEnv(env, nil)                 // DEFAULT_MODEL, else DefaultModel
//	c, err := ai.New(ai.Config{Model: "openai/gpt-5-mini"})
//	text, err := c.Text(ctx, "Translate 'hello world' to French.")
//	var p Person
//	err = c.GenerateObject(ctx, ai.ObjectRequest{Prompt: "John Doe is 30."}, &p)
//
// Providers: "anthropic" (Messages API) and the OpenAI-compatible chat
// completions APIs "openai", "openrouter", "groq", "xai", "mistral",
// "deepseek" and "cloudflare-ai-gateway". Any other provider name needs
// BaseURL (a custom OpenAI-compatible endpoint; the name is then a label).
// API keys come from Config.APIKey or the provider's variable
// (ANTHROPIC_API_KEY, OPENAI_API_KEY, ...), read through Config.Getenv.
//
// Structured output: GenerateObject sends a JSON schema (derived from the
// output type with SchemaOf, or given) — as output_config.format on
// Anthropic and as a forced function call on OpenAI-compatible APIs — and
// validates the answer against it before decoding. Package aitest has a
// scripted fake backend for tests (groot's @groot/ai/testing).
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// DefaultModel is used when DEFAULT_MODEL is unset.
const DefaultModel = "anthropic/claude-sonnet-5-5"

// Config configures a Client.
type Config struct {
	// Model is "provider/model", or a bare model id when Provider is set.
	Model string
	// Provider overrides the provider part of Model.
	Provider string
	// APIKey overrides the provider's environment variable.
	APIKey string
	// BaseURL points an OpenAI-compatible provider (or any label) at a
	// custom endpoint, e.g. "https://gateway.example.com/v1". For
	// "anthropic" it replaces https://api.anthropic.com.
	BaseURL string
	// Headers are sent with every request (a gateway's own auth header).
	Headers map[string]string
	// EmbeddingModel is the model Embed uses; default
	// "text-embedding-3-small".
	EmbeddingModel string
	// HTTPClient defaults to http.DefaultClient.
	HTTPClient *http.Client
	// Getenv reads API keys; default os.Getenv.
	Getenv func(string) string
	// Backend, when set, answers every request instead of a provider API
	// (aitest.Fake in tests). Provider and Model are then labels.
	Backend Backend
}

// Client calls one model.
type Client struct {
	cfg      Config
	provider string
	model    string
	backend  Backend
}

// New returns a client for cfg.Model. It fails for an unknown provider
// without BaseURL, or a model string with no provider.
func New(cfg Config) (*Client, error) {
	if cfg.Getenv == nil {
		cfg.Getenv = os.Getenv
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	provider, model := cfg.Provider, cfg.Model
	if provider == "" {
		p, m, ok := strings.Cut(cfg.Model, "/")
		if !ok || p == "" || m == "" {
			return nil, fmt.Errorf("ai: model %q is not \"provider/model\"", cfg.Model)
		}
		provider, model = p, m
	}
	if model == "" {
		return nil, errors.New("ai: no model given")
	}
	c := &Client{cfg: cfg, provider: provider, model: model}
	if cfg.Backend != nil {
		c.backend = cfg.Backend
		return c, nil
	}
	b, err := newHTTPBackend(cfg, provider)
	if err != nil {
		return nil, err
	}
	c.backend = b
	return c, nil
}

// FromEnv returns a client for DEFAULT_MODEL (env.DefaultModel), or
// DefaultModel when it is unset. getenv reads API keys; nil is os.Getenv.
func FromEnv(env config.Env, getenv config.Getenv) (*Client, error) {
	model := env.DefaultModel
	if model == "" {
		model = DefaultModel
	}
	cfg := Config{Model: model}
	if getenv != nil {
		cfg.Getenv = getenv
	}
	return New(cfg)
}

// Provider returns the provider name.
func (c *Client) Provider() string { return c.provider }

// Model returns the model id (without the provider).
func (c *Client) Model() string { return c.model }

// WithModel returns a client for another model on the same provider and
// endpoint.
func (c *Client) WithModel(model string) *Client {
	n := *c
	n.model = model
	return &n
}

// Message is one prompt message: "system" messages are merged into the
// system prompt; "user" (and "assistant") messages carry Content or Parts.
type Message struct {
	Role    string
	Content string
	Parts   []Part
}

// Part is a piece of a user message: text, an image or a document.
type Part struct {
	Type     string // "text", "image" or "file"
	Text     string
	Data     []byte // raw bytes of an image or file
	MimeType string // default image/png for images
}

// TextPart, ImagePart and FilePart build Parts.
func TextPart(text string) Part { return Part{Type: "text", Text: text} }
func ImagePart(data []byte, mimeType string) Part {
	return Part{Type: "image", Data: data, MimeType: mimeType}
}
func FilePart(data []byte, mimeType string) Part {
	return Part{Type: "file", Data: data, MimeType: mimeType}
}

// Options tune one request.
type Options struct {
	System      string
	Temperature *float64
	MaxTokens   int
	// Reasoning is minimal, low, medium, high, xhigh or max.
	Reasoning string
}

// Request is a free-form completion request: Prompt or Messages.
type Request struct {
	Prompt   string
	Messages []Message
	Options
}

// OutputSchema asks for structured output matching Schema.
type OutputSchema struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Call is what a Backend receives: system prompt merged, attachments
// normalised, reasoning already capped for the model.
type Call struct {
	Provider    string
	Model       string
	System      string
	Messages    []Message // user and assistant only
	MaxTokens   int       // 0: the backend's default
	Temperature *float64
	Reasoning   string
	Output      *OutputSchema
}

// StopReason says why the model stopped.
type StopReason string

const (
	StopDone    StopReason = "stop"
	StopLength  StopReason = "length"
	StopToolUse StopReason = "toolUse"
	StopRefusal StopReason = "refusal"
	StopError   StopReason = "error"
	StopAborted StopReason = "aborted"
)

// Block is one piece of a response.
type Block struct {
	Type      string // "text", "thinking" or "toolCall"
	Text      string
	ToolID    string
	ToolName  string
	Arguments json.RawMessage
}

// Usage counts tokens.
type Usage struct {
	InputTokens  int
	OutputTokens int
}

// Response is a model's answer.
type Response struct {
	Content      []Block
	StopReason   StopReason
	ErrorMessage string
	Usage        Usage
	Model        string
}

// Text joins the text blocks.
func (r *Response) Text() string {
	var b strings.Builder
	for _, blk := range r.Content {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// Backend answers Calls: a provider API, or a fake in tests.
type Backend interface {
	Generate(ctx context.Context, call *Call) (*Response, error)
	// Stream calls onText with each text delta and returns the whole
	// response at the end.
	Stream(ctx context.Context, call *Call, onText func(delta string) error) (*Response, error)
}

func (c *Client) buildCall(prompt string, messages []Message, opts Options) (*Call, error) {
	if messages == nil {
		messages = []Message{{Role: "user", Content: prompt}}
	}
	var system []string
	if opts.System != "" {
		system = append(system, opts.System)
	}
	var out []Message
	for _, m := range messages {
		switch m.Role {
		case "system":
			system = append(system, m.Content)
		case "user", "assistant", "":
			if m.Role == "" {
				m.Role = "user"
			}
			m.Parts = append([]Part(nil), m.Parts...) // never change the caller's slice
			for i, p := range m.Parts {
				if p.Type == "image" && p.MimeType == "" {
					m.Parts[i].MimeType = "image/png"
				}
				if p.Type == "file" && p.MimeType == "" {
					return nil, errors.New("ai: a file part needs a MimeType")
				}
			}
			out = append(out, m)
		default:
			return nil, fmt.Errorf("ai: unknown message role %q", m.Role)
		}
	}
	return &Call{
		Provider:    c.provider,
		Model:       c.model,
		System:      strings.Join(system, "\n\n"),
		Messages:    out,
		MaxTokens:   opts.MaxTokens,
		Temperature: opts.Temperature,
		Reasoning:   c.reasoningFor(opts.Reasoning),
	}, nil
}

// reasoningFor is groot's reasoningFor: the catalog providers get the
// request as asked; a custom endpoint gets it capped at
// MaxReasoningEffort(model), or none when the model takes no effort control.
func (c *Client) reasoningFor(level string) string {
	if level == "" {
		return ""
	}
	if _, known := providers[c.provider]; known && c.cfg.BaseURL == "" && c.cfg.Backend == nil {
		return level
	}
	return ClampReasoningEffort(c.model, level)
}

func assertOK(r *Response) error {
	switch r.StopReason {
	case StopError, StopAborted:
		if r.ErrorMessage != "" {
			return errors.New(r.ErrorMessage)
		}
		return fmt.Errorf("AI request %s", r.StopReason)
	case StopRefusal:
		if r.ErrorMessage != "" {
			return fmt.Errorf("AI request refused: %s", r.ErrorMessage)
		}
		return errors.New("AI request refused")
	}
	return nil
}

// Complete sends req and returns the whole response (after checking it
// did not fail).
func (c *Client) Complete(ctx context.Context, req Request) (*Response, error) {
	call, err := c.buildCall(req.Prompt, req.Messages, req.Options)
	if err != nil {
		return nil, err
	}
	res, err := c.backend.Generate(ctx, call)
	if err != nil {
		return nil, err
	}
	return res, assertOK(res)
}

// Text sends a prompt and returns the answer's text (groot's complete).
func (c *Client) Text(ctx context.Context, prompt string, opts ...Options) (string, error) {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	res, err := c.Complete(ctx, Request{Prompt: prompt, Options: o})
	if err != nil {
		return "", err
	}
	return res.Text(), nil
}

// Stream sends req and calls onText with each text delta as it arrives
// (groot's stream). It returns the whole text.
func (c *Client) Stream(ctx context.Context, req Request, onText func(delta string) error) (string, error) {
	call, err := c.buildCall(req.Prompt, req.Messages, req.Options)
	if err != nil {
		return "", err
	}
	res, err := c.backend.Stream(ctx, call, onText)
	if err != nil {
		return "", err
	}
	if err := assertOK(res); err != nil {
		if res.ErrorMessage == "" && res.StopReason == StopError {
			return "", errors.New("AI streaming error")
		}
		return "", err
	}
	return res.Text(), nil
}

// ObjectRequest is a structured-output request: Prompt or Messages.
type ObjectRequest struct {
	Prompt   string
	Messages []Message
	// Schema is the JSON schema of the output, an object. Default: SchemaOf
	// the value GenerateObject decodes into.
	Schema json.RawMessage
	// SchemaName names the output (default "extract_data"); on
	// OpenAI-compatible APIs it is the function the model must call.
	SchemaName        string
	SchemaDescription string
	Options
}

// GenerateObject asks for output matching a JSON schema, validates the
// answer against it and decodes it into out (a pointer).
func (c *Client) GenerateObject(ctx context.Context, req ObjectRequest, out any) error {
	schema := req.Schema
	if schema == nil {
		s, err := SchemaOf(out)
		if err != nil {
			return err
		}
		schema = s
	}
	parsed, err := parseSchema(schema)
	if err != nil {
		return err
	}
	if t, _ := parsed["type"].(string); t != "object" {
		got := t
		if got == "" {
			got = "unknown"
		}
		return fmt.Errorf("GenerateObject requires an object schema. Tool parameters must be objects, received: %s", got)
	}
	name := req.SchemaName
	if name == "" {
		name = "extract_data"
	}
	desc := req.SchemaDescription
	if desc == "" {
		desc = "Extract structured data from the provided input"
	}
	if req.System == "" {
		req.System = fmt.Sprintf(`You are a data extraction assistant. Always use the "%s" tool to return your response. Never respond with plain text.`, name)
	}
	if req.Messages == nil && req.Prompt == "" {
		return errors.New("GenerateObject requires either Prompt or Messages")
	}
	call, err := c.buildCall(req.Prompt, req.Messages, req.Options)
	if err != nil {
		return err
	}
	call.Output = &OutputSchema{Name: name, Description: desc, Schema: schema}
	res, err := c.backend.Generate(ctx, call)
	if err != nil {
		return err
	}
	if err := assertOK(res); err != nil {
		return err
	}
	raw := structuredOutput(res, name)
	if raw == nil {
		return errors.New("AI did not return structured output. The model may not support tool calling or JSON output, " +
			"or the prompt did not trigger structured output.")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("AI output is not JSON: %w", err)
	}
	if problems := validate(parsed, value, ""); len(problems) > 0 {
		return fmt.Errorf("AI output failed schema validation: %s", strings.Join(problems, "; "))
	}
	return json.Unmarshal(raw, out)
}

// structuredOutput is the first tool call's arguments (the named one
// preferred), else the text when it is JSON.
func structuredOutput(r *Response, name string) json.RawMessage {
	var first json.RawMessage
	for _, b := range r.Content {
		if b.Type == "toolCall" {
			if b.ToolName == name {
				return b.Arguments
			}
			if first == nil {
				first = b.Arguments
			}
		}
	}
	if first != nil {
		return first
	}
	text := strings.TrimSpace(r.Text())
	text = strings.TrimSuffix(strings.TrimPrefix(text, "```json"), "```")
	text = strings.TrimSpace(text)
	if text != "" && json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	return nil
}

// Prompt is a reusable task: typed input → messages → structured output
// (groot's definePrompt). Run it with Execute.
type Prompt[In any] struct {
	Name        string
	Description string
	// Validate checks the input before messages are built (optional).
	Validate func(In) error
	// Messages builds the messages from validated input.
	Messages func(In) []Message
	// Schema is the output schema; default SchemaOf the output type.
	Schema json.RawMessage
	// DefaultModel is informational; callers may override per execution.
	DefaultModel string
	Reasoning    string
	MaxTokens    int
	Temperature  *float64
}

// Execute validates input, builds the prompt's messages and returns the
// schema-validated output. model, when not "", runs the prompt on another
// model of the same provider.
func Execute[In, Out any](ctx context.Context, c *Client, p Prompt[In], input In, model string) (Out, error) {
	var out Out
	if p.Validate != nil {
		if err := p.Validate(input); err != nil {
			return out, err
		}
	}
	if model != "" {
		c = c.WithModel(model)
	}
	err := c.GenerateObject(ctx, ObjectRequest{
		Messages:          p.Messages(input),
		Schema:            p.Schema,
		SchemaName:        p.Name,
		SchemaDescription: p.Description,
		Options:           Options{Reasoning: p.Reasoning, MaxTokens: p.MaxTokens, Temperature: p.Temperature},
	}, &out)
	return out, err
}
