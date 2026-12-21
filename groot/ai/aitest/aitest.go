// Package aitest is a scripted fake for code that calls an ai.Client
// (groot's @groot/ai/testing faux provider). It answers through the same
// Client path a real provider takes, so structured-output extraction,
// schema validation, stop reasons, streaming and the reasoning cap all run
// without a network:
//
//	fake := aitest.New()
//	c := fake.Client("my-model")
//	fake.SetResponses(aitest.ToolCall("extract_data", map[string]any{"name": "Jane", "age": 28}))
//	err := c.GenerateObject(ctx, ai.ObjectRequest{Prompt: "Jane is 28."}, &person)
//
// A step can also be a func(*ai.Call) *ai.Response, to check what the
// client sent; Error scripts a provider failure. Calls returns every call.
package aitest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/ashiknesin/tiny-ai-gateway/groot/ai"
)

// Step is one scripted answer: an *ai.Response or a func(*ai.Call) *ai.Response.
type Step any

// Fake is an ai.Backend that answers with scripted steps, in order.
type Fake struct {
	mu    sync.Mutex
	steps []Step
	calls []ai.Call
}

// ErrNoResponse is returned when a call arrives with no step left.
var ErrNoResponse = errors.New("aitest: no scripted response left")

// New returns a fake with no steps.
func New() *Fake { return &Fake{} }

// Client returns a client for model ("provider/model" or a bare id,
// labelled provider "fake") answered by f.
func (f *Fake) Client(model string) *ai.Client {
	cfg := ai.Config{Model: model, Backend: f}
	if _, err := ai.New(cfg); err != nil {
		cfg.Provider = "fake"
	}
	c, err := ai.New(cfg)
	if err != nil {
		panic(err)
	}
	return c
}

// SetResponses replaces the remaining steps.
func (f *Fake) SetResponses(steps ...Step) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append([]Step(nil), steps...)
}

// Pending returns how many steps are left.
func (f *Fake) Pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.steps)
}

// Calls returns a copy of every call received so far.
func (f *Fake) Calls() []ai.Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ai.Call(nil), f.calls...)
}

func (f *Fake) next(call *ai.Call) (*ai.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, *call)
	if len(f.steps) == 0 {
		f.mu.Unlock()
		return nil, ErrNoResponse
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	f.mu.Unlock()
	var res *ai.Response
	switch s := step.(type) {
	case *ai.Response:
		res = s
	case func(*ai.Call) *ai.Response:
		res = s(call)
	default:
		return nil, fmt.Errorf("aitest: step of type %T is neither *ai.Response nor func(*ai.Call) *ai.Response", step)
	}
	cp := *res
	cp.Content = append([]ai.Block(nil), res.Content...)
	if cp.StopReason == "" {
		cp.StopReason = ai.StopDone
	}
	if cp.Model == "" {
		cp.Model = call.Model
	}
	return &cp, nil
}

// Generate implements ai.Backend.
func (f *Fake) Generate(ctx context.Context, call *ai.Call) (*ai.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.next(call)
}

// Stream implements ai.Backend: each text block is one delta.
func (f *Fake) Stream(ctx context.Context, call *ai.Call, onText func(string) error) (*ai.Response, error) {
	res, err := f.Generate(ctx, call)
	if err != nil {
		return nil, err
	}
	for _, b := range res.Content {
		if b.Type == "text" && onText != nil {
			if err := onText(b.Text); err != nil {
				return nil, err
			}
		}
	}
	return res, nil
}

// Message is a response with these blocks.
func Message(blocks ...ai.Block) *ai.Response {
	stop := ai.StopDone
	for _, b := range blocks {
		if b.Type == "toolCall" {
			stop = ai.StopToolUse
		}
	}
	return &ai.Response{Content: blocks, StopReason: stop}
}

// Text is a response with one text block per string.
func Text(texts ...string) *ai.Response {
	blocks := make([]ai.Block, len(texts))
	for i, t := range texts {
		blocks[i] = TextBlock(t)
	}
	return Message(blocks...)
}

// TextBlock, ThinkingBlock and ToolCallBlock build blocks.
func TextBlock(text string) ai.Block     { return ai.Block{Type: "text", Text: text} }
func ThinkingBlock(text string) ai.Block { return ai.Block{Type: "thinking", Text: text} }
func ToolCallBlock(name string, args any) ai.Block {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return ai.Block{Type: "toolCall", ToolID: "call_" + name, ToolName: name, Arguments: raw}
}

// ToolCall is a response holding one tool call with args (JSON-encoded).
func ToolCall(name string, args any) *ai.Response { return Message(ToolCallBlock(name, args)) }

// Error is a failed response (stop reason "error") with message.
func Error(message string) *ai.Response {
	return &ai.Response{StopReason: ai.StopError, ErrorMessage: message}
}
