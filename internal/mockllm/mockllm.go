// Package mockllm is a fake LLM provider for tests and load tests. It
// speaks the OpenAI, Anthropic and Gemini wire formats, and its behaviour
// is chosen by the model name, so a test can ask for a failure without any
// setup. Options are joined by underscores:
//
//	mock_tokens50_tps20_ttft100      50 tokens at 20/s after 100ms
//	mock_fail503                     always answer 503
//	mock_fail429_retryafter1         429 with Retry-After: 1
//	mock_failpct50                   fail half of requests with 503
//	mock_stall10                     stop sending (but keep the
//	                                 connection) after 10 tokens
//	mock_trunc10                     drop the connection after 10 tokens
//	mock_err10                       send an in-stream error after 10 tokens
//	mock_slowheaders500              wait 500ms before response headers
//	mock_tool                        answer with a tool call
//	mock_cost1500                    report usage.cost of $0.0015 (in
//	                                 millionths of a dollar), as OpenRouter does
//
// See learn/13-testing.md.
package mockllm

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options is the parsed model name.
type Options struct {
	Tokens      int
	TPS         int
	TTFT        time.Duration
	Fail        int // HTTP status to fail with
	FailPct     int
	RetryAfter  int
	Stall       int // -1 = never
	Trunc       int
	Err         int
	SlowHeaders time.Duration
	Tool        bool
	Cost        int // millionths of a dollar reported as usage.cost; 0 = none
}

// ParseOptions reads options from a model name.
func ParseOptions(model string) Options {
	o := Options{Tokens: 10, Stall: -1, Trunc: -1, Err: -1}
	for _, f := range strings.Split(model, "_") {
		num := func(prefix string) (int, bool) {
			v, ok := strings.CutPrefix(f, prefix)
			if !ok {
				return 0, false
			}
			n, err := strconv.Atoi(v)
			return n, err == nil
		}
		if n, ok := num("tokens"); ok {
			o.Tokens = n
		} else if n, ok := num("tps"); ok {
			o.TPS = n
		} else if n, ok := num("ttft"); ok {
			o.TTFT = time.Duration(n) * time.Millisecond
		} else if n, ok := num("failpct"); ok {
			o.FailPct = n
		} else if n, ok := num("fail"); ok {
			o.Fail = n
		} else if n, ok := num("retryafter"); ok {
			o.RetryAfter = n
		} else if n, ok := num("stall"); ok {
			o.Stall = n
		} else if n, ok := num("trunc"); ok {
			o.Trunc = n
		} else if n, ok := num("err"); ok {
			o.Err = n
		} else if n, ok := num("slowheaders"); ok {
			o.SlowHeaders = time.Duration(n) * time.Millisecond
		} else if n, ok := num("cost"); ok {
			o.Cost = n
		} else if f == "tool" {
			o.Tool = true
		}
	}
	return o
}

// Server is the mock. It counts requests and remembers the last
// credential and body it saw, so tests can check what the gateway sent.
type Server struct {
	Requests atomic.Int64
	mu       sync.Mutex
	lastAuth string
	lastBody []byte
	lastHdr  http.Header
	mux      *http.ServeMux
}

// New returns a ready mock.
func New() *Server {
	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("POST /v1/chat/completions", s.openAIChat)
	s.mux.HandleFunc("POST /chat/completions", s.openAIChat)
	s.mux.HandleFunc("POST /v1/embeddings", s.openAIEmbeddings)
	s.mux.HandleFunc("POST /embeddings", s.openAIEmbeddings)
	s.mux.HandleFunc("GET /v1/models", s.models)
	s.mux.HandleFunc("POST /v1/messages", s.anthropic)
	s.mux.HandleFunc("POST /v1beta/models/{action}", s.gemini)
	return s
}

// LastAuth returns the credential of the last request.
func (s *Server) LastAuth() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAuth
}

// LastHeader returns a header of the last request.
func (s *Server) LastHeader(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastHdr.Get(name)
}

// LastBody returns the body of the last request.
func (s *Server) LastBody() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastBody
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Requests.Add(1)
	auth := r.Header.Get("Authorization")
	if auth == "" {
		auth = r.Header.Get("x-api-key")
	}
	if auth == "" {
		auth = r.Header.Get("x-goog-api-key")
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	s.mu.Lock()
	s.lastAuth, s.lastBody, s.lastHdr = auth, body, r.Header.Clone()
	s.mu.Unlock()
	s.mux.ServeHTTP(w, r)
}

type reqInfo struct {
	Model         string `json:"model"`
	Stream        bool   `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// fail writes the configured failure, if any, and reports whether it did.
func fail(w http.ResponseWriter, o Options, body func(status int) string) bool {
	if o.SlowHeaders > 0 {
		time.Sleep(o.SlowHeaders)
	}
	status := o.Fail
	if status == 0 && o.FailPct > 0 && rand.IntN(100) < o.FailPct {
		status = 503
	}
	if status == 0 {
		return false
	}
	if o.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(o.RetryAfter))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body(status))
	return true
}

// stream drives token pacing and the failure modes shared by every format.
// emit writes token i; it returns false to stop.
// startSSE sends the stream's headers. Call it before writing any event.
func startSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	w.(http.Flusher).Flush()
}

func stream(w http.ResponseWriter, r *http.Request, o Options, emit func(i int) bool, inStreamError func()) (completed bool) {
	f := w.(http.Flusher)
	f.Flush()
	if o.TTFT > 0 {
		time.Sleep(o.TTFT)
	}
	var gap time.Duration
	if o.TPS > 0 {
		gap = time.Second / time.Duration(o.TPS)
	}
	for i := range o.Tokens {
		if i == o.Stall {
			<-r.Context().Done()
			return false
		}
		if i == o.Trunc {
			panic(http.ErrAbortHandler) // drops the connection mid-stream
		}
		if i == o.Err {
			inStreamError()
			f.Flush()
			return false
		}
		if r.Context().Err() != nil || !emit(i) {
			return false // the client went away: stop generating
		}
		f.Flush()
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	return true
}

func word(i int) string { return "tok" + strconv.Itoa(i) + " " }

func text(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(word(i))
	}
	return b.String()
}

func inputTokens(r *http.Request) int {
	b, _ := io.ReadAll(r.Body)
	return max(len(b)/4, 1)
}

func sse(w io.Writer, event string, v any) {
	b, _ := json.Marshal(v)
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	fmt.Fprintf(w, "data: %s\n\n", b)
}

func readInfo(r *http.Request) (reqInfo, int) {
	b, _ := io.ReadAll(r.Body)
	var in reqInfo
	json.Unmarshal(b, &in)
	return in, max(len(b)/4, 1)
}

func (s *Server) openAIChat(w http.ResponseWriter, r *http.Request) {
	in, input := readInfo(r)
	o := ParseOptions(in.Model)
	if fail(w, o, func(st int) string {
		return fmt.Sprintf(`{"error":{"message":"mock failure %d","type":"mock","code":%d}}`, st, st)
	}) {
		return
	}
	finish := "stop"
	if o.Tool {
		finish = "tool_calls"
	}
	usage := map[string]any{"prompt_tokens": input, "completion_tokens": o.Tokens, "total_tokens": input + o.Tokens}
	if o.Cost > 0 {
		usage["cost"] = float64(o.Cost) / 1e6
	}
	if !in.Stream {
		msg := map[string]any{"role": "assistant", "content": text(o.Tokens)}
		if o.Tool {
			msg = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_mock", "type": "function",
				"function": map[string]any{"name": "mock_tool", "arguments": `{"n":1}`}}}}
		}
		time.Sleep(o.TTFT)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-mock", "object": "chat.completion", "created": time.Now().Unix(), "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	startSSE(w)
	chunk := func(delta any, finish any) map[string]any {
		return map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	if o.Tool {
		sse(w, "", chunk(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_mock", "type": "function",
			"function": map[string]any{"name": "mock_tool", "arguments": ""}}}}, nil))
	}
	ok := stream(w, r, o, func(i int) bool {
		if o.Tool {
			// Arguments arrive as pieces of one JSON object: {"n":12...}
			args := map[bool]string{true: `{"n":`, false: strconv.Itoa(i)}[i == 0]
			sse(w, "", chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": args}}}}, nil))
		} else {
			sse(w, "", chunk(map[string]any{"content": word(i)}, nil))
		}
		return true
	}, func() { sse(w, "", map[string]any{"error": map[string]any{"message": "mock in-stream error"}}) })
	if !ok {
		return
	}
	if o.Tool {
		sse(w, "", chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": "}"}}}}, nil))
	}
	sse(w, "", chunk(map[string]any{}, finish))
	if in.StreamOptions != nil && in.StreamOptions.IncludeUsage {
		sse(w, "", map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 0, "model": in.Model, "choices": []any{}, "usage": usage})
	}
	io.WriteString(w, "data: [DONE]\n\n")
}

func (s *Server) openAIEmbeddings(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var in struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	json.Unmarshal(b, &in)
	if fail(w, ParseOptions(in.Model), func(st int) string { return `{"error":{"message":"mock failure"}}` }) {
		return
	}
	n := 1
	var arr []string
	if json.Unmarshal(in.Input, &arr) == nil {
		n = len(arr)
	}
	data := []any{}
	for i := range n {
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": []float64{0.1, 0.2, 0.3}})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": in.Model,
		"usage": map[string]any{"prompt_tokens": len(b) / 4, "total_tokens": len(b) / 4}})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"object":"list","data":[{"id":"mock","object":"model","owned_by":"mock"}]}`)
}

func (s *Server) anthropic(w http.ResponseWriter, r *http.Request) {
	in, input := readInfo(r)
	o := ParseOptions(in.Model)
	if fail(w, o, func(st int) string {
		typ := "api_error"
		if st == 429 {
			typ = "rate_limit_error"
		} else if st == 529 {
			typ = "overloaded_error"
		}
		return fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":"mock failure %d"}}`, typ, st)
	}) {
		return
	}
	stop := "end_turn"
	if o.Tool {
		stop = "tool_use"
	}
	if !in.Stream {
		content := []any{map[string]any{"type": "text", "text": text(o.Tokens)}}
		if o.Tool {
			content = []any{map[string]any{"type": "tool_use", "id": "toolu_mock", "name": "mock_tool", "input": map[string]any{"n": 1}}}
		}
		time.Sleep(o.TTFT)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "model": in.Model,
			"content": content, "stop_reason": stop, "usage": map[string]any{"input_tokens": input, "output_tokens": o.Tokens}})
		return
	}
	startSSE(w)
	sse(w, "message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_mock", "type": "message",
		"role": "assistant", "model": in.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": input, "output_tokens": 1}}})
	block := map[string]any{"type": "text", "text": ""}
	if o.Tool {
		block = map[string]any{"type": "tool_use", "id": "toolu_mock", "name": "mock_tool", "input": map[string]any{}}
	}
	sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": block})
	ok := stream(w, r, o, func(i int) bool {
		delta := map[string]any{"type": "text_delta", "text": word(i)}
		if o.Tool {
			delta = map[string]any{"type": "input_json_delta", "partial_json": map[bool]string{true: `{"n":`, false: strconv.Itoa(i)}[i == 0]}
		}
		sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": delta})
		return true
	}, func() {
		sse(w, "error", map[string]any{"type": "error", "error": map[string]any{"type": "overloaded_error", "message": "mock in-stream error"}})
	})
	if !ok {
		return
	}
	if o.Tool {
		sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": "}"}})
	}
	sse(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	sse(w, "message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": o.Tokens}})
	sse(w, "message_stop", map[string]any{"type": "message_stop"})
}

func (s *Server) gemini(w http.ResponseWriter, r *http.Request) {
	model, action, _ := strings.Cut(r.PathValue("action"), ":")
	o := ParseOptions(model)
	input := inputTokens(r)
	if fail(w, o, func(st int) string {
		status := map[int]string{429: "RESOURCE_EXHAUSTED", 503: "UNAVAILABLE"}[st]
		return fmt.Sprintf(`{"error":{"code":%d,"message":"mock failure","status":%q}}`, st, status)
	}) {
		return
	}
	usage := map[string]any{"promptTokenCount": input, "candidatesTokenCount": o.Tokens, "totalTokenCount": input + o.Tokens}
	part := func(i int) map[string]any {
		if o.Tool {
			return map[string]any{"functionCall": map[string]any{"name": "mock_tool", "args": map[string]any{"n": i}}}
		}
		return map[string]any{"text": word(i)}
	}
	switch action {
	case "generateContent":
		time.Sleep(o.TTFT)
		w.Header().Set("Content-Type", "application/json")
		parts := []any{map[string]any{"text": text(o.Tokens)}}
		if o.Tool {
			parts = []any{part(1)}
		}
		json.NewEncoder(w).Encode(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "finishReason": "STOP"}},
			"usageMetadata": usage, "modelVersion": model})
	case "streamGenerateContent":
		if o.Tool {
			o.Tokens = 1
		}
		startSSE(w)
		ok := stream(w, r, o, func(i int) bool {
			c := map[string]any{"content": map[string]any{"role": "model", "parts": []any{part(i)}}}
			if i == o.Tokens-1 {
				c["finishReason"] = "STOP"
				sse(w, "", map[string]any{"candidates": []any{c}, "usageMetadata": usage, "modelVersion": model})
			} else {
				sse(w, "", map[string]any{"candidates": []any{c}, "modelVersion": model})
			}
			return true
		}, func() {
			sse(w, "", map[string]any{"error": map[string]any{"code": 503, "message": "mock in-stream error"}})
		})
		_ = ok
	case "batchEmbedContents":
		var in struct {
			Requests []any `json:"requests"`
		}
		json.Unmarshal(s.LastBody(), &in)
		embs := []any{}
		for range in.Requests {
			embs = append(embs, map[string]any{"values": []float64{0.1, 0.2}})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"embeddings": embs})
	default:
		http.NotFound(w, r)
	}
}
