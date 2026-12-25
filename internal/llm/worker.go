package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// KindWorker is a model served by an agent worker: a companion process
// (tiny-ai-worker) running an agent over ACP, dialing out to the gateway
// (ADR-0054).
const KindWorker = "agent_worker"

// WorkerSupported lists the OpenAI/Anthropic request fields the worker API
// can honor. Everything else is reported in X-Gateway-Dropped-Params.
var workerSupported = map[string]bool{
	"model": true, "messages": true, "stream": true,
	"max_tokens": true, "max_completion_tokens": true, "reasoning_effort": true,
	"system": true, "tools": false,
}

// WorkerMessage is one message in a worker job: plain text, because an
// agent session is text in and text out. Tools and images are not mapped.
type WorkerMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// WorkerJob is the request the gateway sends to a worker. It is also the
// body of the job command on the worker's control stream.
type WorkerJob struct {
	Model           string          `json:"model"`
	Stream          bool            `json:"stream,omitempty"`
	Messages        []WorkerMessage `json:"messages"`
	System          string          `json:"system,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	MaxTokens       int             `json:"max_tokens,omitempty"`
}

// WorkerUsage is token accounting reported by the agent (ACP turnUsage).
type WorkerUsage struct {
	Input       int `json:"input,omitempty"`
	Output      int `json:"output,omitempty"`
	CachedInput int `json:"cached_input,omitempty"`
	CacheWrite  int `json:"cache_write,omitempty"`
	Reasoning   int `json:"reasoning,omitempty"`
}

// WorkerEvent is one NDJSON event uploaded by a worker for a job.
// Types: start, delta, reasoning_delta, usage, finish, error.
type WorkerEvent struct {
	Type    string       `json:"type"`
	Text    string       `json:"text,omitempty"`
	Usage   *WorkerUsage `json:"usage,omitempty"`
	Reason  string       `json:"reason,omitempty"`  // finish: stop | length | tool_calls
	Message string       `json:"message,omitempty"` // error
	Class   string       `json:"class,omitempty"`   // error: an llm.ErrClass name
}

// Worker is the adapter for a worker-backed model. The actual network
// transport is a gateway RoundTripper: Chat builds the job request, and
// the gateway answers it with a stream of NDJSON WorkerEvents.
type Worker struct{}

func (Worker) Chat(ctx context.Context, m *Model, key string, req *ChatRequest) (*http.Request, []string, error) {
	if req.HasImages || len(req.Tools) > 0 {
		return nil, nil, fmt.Errorf("%w: worker models take text only (no images or client tools)", ErrUnsupported)
	}
	job := WorkerJob{Model: m.Upstream, Stream: req.Stream, ReasoningEffort: req.ReasoningEffort}
	if req.MaxTokens != nil {
		job.MaxTokens = *req.MaxTokens
	}
	var sys []string
	for _, msg := range req.Messages {
		text := msg.Text()
		switch msg.Role {
		case RoleSystem, RoleDeveloper:
			if text != "" {
				sys = append(sys, text)
			}
		case RoleTool:
			return nil, nil, fmt.Errorf("%w: worker models do not accept tool results", ErrUnsupported)
		case RoleUser, RoleAssistant:
			if len(msg.ToolCalls) > 0 {
				return nil, nil, fmt.Errorf("%w: worker models do not accept tool calls", ErrUnsupported)
			}
			job.Messages = append(job.Messages, WorkerMessage{Role: msg.Role, Text: text})
		}
	}
	job.System = strings.Join(sys, "\n\n")
	if len(job.Messages) == 0 {
		return nil, nil, errors.New("messages must contain at least one user message")
	}
	body, err := json.Marshal(job)
	if err != nil {
		return nil, nil, err
	}
	// The URL is a placeholder: the gateway's worker transport handles the
	// request without dialing anything.
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://worker.invoke/run", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	return r, dropped(req.Fields, workerSupported), nil
}

func (Worker) ParseChat(body []byte) (*ChatResponse, error) {
	out := &ChatResponse{Finish: FinishStop}
	var text, reasoning strings.Builder
	finished := false
	var usage Usage
	dec := bufio.NewScanner(bytes.NewReader(body))
	dec.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for dec.Scan() {
		line := bytes.TrimSpace(dec.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev WorkerEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("worker event: %w", err)
		}
		if err := applyWorkerEvent(out, &text, &reasoning, &usage, &finished, ev); err != nil {
			return nil, err
		}
	}
	if err := dec.Err(); err != nil {
		return nil, err
	}
	if !finished {
		return nil, ErrTruncated
	}
	out.Text, out.Reasoning, out.Usage = text.String(), reasoning.String(), usage
	return out, nil
}

func applyWorkerEvent(out *ChatResponse, text, reasoning *strings.Builder, usage *Usage, finished *bool, ev WorkerEvent) error {
	switch ev.Type {
	case "start":
	case "delta":
		text.WriteString(ev.Text)
	case "reasoning_delta":
		reasoning.WriteString(ev.Text)
	case "usage":
		if ev.Usage != nil {
			*usage = Usage{Input: ev.Usage.Input, Output: ev.Usage.Output, CachedInput: ev.Usage.CachedInput,
				CacheWrite: ev.Usage.CacheWrite, Reasoning: ev.Usage.Reasoning}
		}
	case "finish":
		*finished = true
		out.Finish = workerFinish(ev.Reason)
	case "error":
		return workerError(ev)
	default:
		return fmt.Errorf("worker event: unknown type %q", ev.Type)
	}
	return nil
}

func workerFinish(reason string) string {
	switch reason {
	case "length", "max_tokens":
		return FinishLength
	case "tool_calls":
		return FinishToolCalls
	case "content_filter":
		return FinishContentFilter
	}
	return FinishStop
}

func workerError(ev WorkerEvent) *UpstreamError {
	msg := ev.Message
	if msg == "" {
		msg = "worker failed the job"
	}
	status := http.StatusBadGateway
	class := ClassUnavailable
	switch ev.Class {
	case "bad_request":
		status, class = http.StatusBadRequest, ClassBadRequest
	case "context_length_exceeded":
		status, class = http.StatusBadRequest, ClassContextLength
	case "rate_limited":
		status, class = http.StatusTooManyRequests, ClassRateLimited
	case "upstream_auth":
		status, class = http.StatusUnauthorized, ClassAuth
	case "timeout":
		status, class = http.StatusGatewayTimeout, ClassTimeout
	case "connect":
		status, class = http.StatusBadGateway, ClassConnect
	case "truncated":
		status, class = http.StatusBadGateway, ClassTruncated
	case "client_canceled":
		status, class = 499, ClassCanceled
	case "unavailable", "":
	default:
		class = ClassForStatus(status)
	}
	return &UpstreamError{Status: status, Class: class, Message: msg}
}

// Stream decodes the worker's NDJSON stream into canonical events.
func (Worker) Stream(body io.Reader, req *ChatRequest) Decoder {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	return &workerDecoder{sc: sc, req: req}
}

type workerDecoder struct {
	sc       *bufio.Scanner
	req      *ChatRequest
	finished bool
	done     bool
	usage    Usage
	queued   []StreamEvent
}

func (d *workerDecoder) Next() (StreamEvent, error) {
	if len(d.queued) > 0 {
		ev := d.queued[0]
		d.queued = d.queued[1:]
		return ev, nil
	}
	if d.done {
		return StreamEvent{}, io.EOF
	}
	for d.sc.Scan() {
		line := bytes.TrimSpace(d.sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev WorkerEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			d.done = true
			return StreamEvent{}, &UpstreamError{Status: 502, Class: ClassUnavailable, Message: "unreadable worker event: " + err.Error()}
		}
		switch ev.Type {
		case "start":
			continue
		case "delta":
			return StreamEvent{Kind: EvText, Data: []byte(ev.Text)}, nil
		case "reasoning_delta":
			return StreamEvent{Kind: EvReasoning, Data: []byte(ev.Text)}, nil
		case "usage":
			if ev.Usage == nil {
				continue
			}
			d.usage = Usage{Input: ev.Usage.Input, Output: ev.Usage.Output, CachedInput: ev.Usage.CachedInput,
				CacheWrite: ev.Usage.CacheWrite, Reasoning: ev.Usage.Reasoning}
			return StreamEvent{Kind: EvUsage, Usage: d.usage}, nil
		case "finish":
			d.finished, d.done = true, true
			return StreamEvent{Kind: EvFinish, Finish: workerFinish(ev.Reason)}, nil
		case "error":
			d.done = true
			return StreamEvent{Kind: EvError, Err: workerError(ev)}, nil
		default:
			d.done = true
			return StreamEvent{}, &UpstreamError{Status: 502, Class: ClassUnavailable, Message: "unknown worker event type " + ev.Type}
		}
	}
	if err := d.sc.Err(); err != nil {
		d.done = true
		return StreamEvent{}, err
	}
	d.done = true
	if !d.finished {
		return StreamEvent{}, ErrTruncated
	}
	return StreamEvent{}, io.EOF
}

func (Worker) Embeddings(ctx context.Context, m *Model, key string, body []byte) (*http.Request, error) {
	return nil, fmt.Errorf("%w: worker models do not serve embeddings", ErrUnsupported)
}

func (Worker) ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, Usage, error) {
	return nil, Usage{}, fmt.Errorf("%w: worker models do not serve embeddings", ErrUnsupported)
}

func (Worker) Authorize(h http.Header, key string) {}

func (Worker) ParseError(status int, h http.Header, body []byte) *UpstreamError {
	var env struct {
		Error struct {
			Message string `json:"message"`
			Class   string `json:"class"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &env)
	msg := env.Error.Message
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	ue := workerError(WorkerEvent{Type: "error", Message: msg, Class: env.Error.Class})
	if status >= 400 {
		ue.Status = status
		if env.Error.Class == "" {
			ue.Class = ClassForStatus(status)
		}
	}
	ue.RetryAfter = RetryAfter(h)
	return ue
}
