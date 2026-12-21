package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// provider is an httptest server standing in for a provider API: it
// records each request and answers with the next scripted reply.
type provider struct {
	mu       sync.Mutex
	requests []recorded
	replies  []reply
}

type recorded struct {
	path   string
	header http.Header
	body   map[string]any
}

type reply struct {
	status      int
	contentType string
	body        string
}

func newProvider(t *testing.T, replies ...reply) (*provider, *httptest.Server) {
	p := &provider{replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		p.mu.Lock()
		p.requests = append(p.requests, recorded{r.URL.Path, r.Header.Clone(), body})
		rep := reply{status: 500, body: `{"error":{"message":"no reply scripted"}}`}
		if len(p.replies) > 0 {
			rep, p.replies = p.replies[0], p.replies[1:]
		}
		p.mu.Unlock()
		ct := rep.contentType
		if ct == "" {
			ct = "application/json"
		}
		w.Header().Set("Content-Type", ct)
		if rep.status == 0 {
			rep.status = 200
		}
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}))
	t.Cleanup(srv.Close)
	return p, srv
}

func env(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestModelStrings(t *testing.T) {
	c, err := FromEnv(config.Env{}, config.MapEnv(nil))
	if err != nil || c.Provider() != "anthropic" || c.Model() != "claude-sonnet-5-5" {
		t.Fatalf("default: %v %v", c, err)
	}
	c, err = FromEnv(config.Env{DefaultModel: "openrouter/google/gemini-3-flash"}, config.MapEnv(nil))
	if err != nil || c.Provider() != "openrouter" || c.Model() != "google/gemini-3-flash" {
		t.Fatalf("openrouter: %v %v", c, err)
	}
	if _, err := New(Config{Model: "claude-opus-5-5"}); err == nil || err.Error() != `ai: model "claude-opus-5-5" is not "provider/model"` {
		t.Fatalf("bare id: %v", err)
	}
	if _, err := New(Config{Model: "acme/m1"}); err == nil || err.Error() != `ai: unknown provider "acme"; set BaseURL to use a custom OpenAI-compatible endpoint` {
		t.Fatalf("unknown provider: %v", err)
	}
	if c, err := New(Config{Model: "acme/m1", BaseURL: "http://x"}); err != nil || c.WithModel("m2").Model() != "m2" || c.Model() != "m1" {
		t.Fatalf("custom: %v", err)
	}
}

func TestAnthropicText(t *testing.T) {
	p, srv := newProvider(t, reply{body: `{"model":"claude-opus-5-5","stop_reason":"end_turn",
		"content":[{"type":"thinking","thinking":""},{"type":"text","text":"Bonjour "},{"type":"text","text":"le monde"}],
		"usage":{"input_tokens":12,"output_tokens":4}}`})
	c, err := New(Config{Model: "anthropic/claude-opus-5-5", BaseURL: srv.URL, Getenv: env(map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test"})})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Text(context.Background(), "Translate 'hello world' to French.", Options{System: "Be brief.", Reasoning: "high"})
	if err != nil || got != "Bonjour le monde" {
		t.Fatalf("%q %v", got, err)
	}
	req := p.requests[0]
	if req.path != "/v1/messages" || req.header.Get("x-api-key") != "sk-ant-test" || req.header.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("%s %v", req.path, req.header)
	}
	want := `{"max_tokens":16000,"messages":[{"content":"Translate 'hello world' to French.","role":"user"}],"model":"claude-opus-5-5","output_config":{"effort":"high"},"system":"Be brief."}`
	if got := mustJSON(t, req.body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
}

func TestAnthropicErrorsAndRefusal(t *testing.T) {
	_, srv := newProvider(t,
		reply{status: 401, body: `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`},
		reply{body: `{"stop_reason":"refusal","content":[],"stop_details":{"type":"refusal","category":"cyber","explanation":"declined"}}`},
	)
	c, _ := New(Config{Model: "anthropic/claude-sonnet-5-5", BaseURL: srv.URL, Getenv: env(nil)})
	_, err := c.Text(context.Background(), "hi")
	if err == nil || err.Error() != "anthropic: 401 authentication_error: invalid x-api-key" {
		t.Fatalf("%v", err)
	}
	_, err = c.Text(context.Background(), "hi")
	if err == nil || err.Error() != "AI request refused: declined" {
		t.Fatalf("%v", err)
	}
}

type person struct {
	Name       string `json:"name" description:"Full name"`
	Age        int    `json:"age"`
	Occupation string `json:"occupation,omitempty"`
}

func TestAnthropicStructuredOutput(t *testing.T) {
	p, srv := newProvider(t,
		reply{body: `{"stop_reason":"end_turn","content":[{"type":"text","text":"{\"name\":\"John Doe\",\"age\":30,\"occupation\":\"software engineer\"}"}]}`},
		reply{body: `{"stop_reason":"end_turn","content":[{"type":"text","text":"{\"name\":\"John Doe\",\"age\":\"thirty\"}"}]}`},
	)
	c, _ := New(Config{Model: "anthropic/claude-opus-5-5", BaseURL: srv.URL, Getenv: env(nil)})
	var got person
	err := c.GenerateObject(context.Background(), ObjectRequest{Prompt: "Extract: John Doe is a 30-year-old software engineer."}, &got)
	if err != nil || got != (person{"John Doe", 30, "software engineer"}) {
		t.Fatalf("%+v %v", got, err)
	}
	body := p.requests[0].body
	wantCfg := `{"format":{"schema":{"additionalProperties":false,"properties":{"age":{"type":"integer"},"name":{"description":"Full name","type":"string"},"occupation":{"type":"string"}},"required":["name","age"],"type":"object"},"type":"json_schema"}}`
	if got := mustJSON(t, body["output_config"]); got != wantCfg {
		t.Fatalf("output_config\n got %s\nwant %s", got, wantCfg)
	}
	if body["system"] != `You are a data extraction assistant. Always use the "extract_data" tool to return your response. Never respond with plain text.` {
		t.Fatalf("system %v", body["system"])
	}
	if _, has := body["tool_choice"]; has {
		t.Fatal("forced tool_choice sent to Anthropic")
	}

	err = c.GenerateObject(context.Background(), ObjectRequest{Prompt: "again"}, &got)
	if err == nil || err.Error() != "AI output failed schema validation: age: expected integer, received string" {
		t.Fatalf("%v", err)
	}
}

func TestObjectSchemaRequired(t *testing.T) {
	c, _ := New(Config{Model: "anthropic/claude-opus-5-5", BaseURL: "http://127.0.0.1:1", Getenv: env(nil)})
	var out []string
	err := c.GenerateObject(context.Background(), ObjectRequest{Prompt: "x"}, &out)
	if err == nil || err.Error() != "GenerateObject requires an object schema. Tool parameters must be objects, received: array" {
		t.Fatalf("%v", err)
	}
}

func TestAnthropicStream(t *testing.T) {
	events := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":5}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Once \"}}\n\n" +
		"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"upon\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	p, srv := newProvider(t, reply{contentType: "text/event-stream", body: events},
		reply{contentType: "text/event-stream", body: "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"})
	c, _ := New(Config{Model: "anthropic/claude-haiku-5-5", BaseURL: srv.URL, Getenv: env(nil)})
	var deltas []string
	text, err := c.Stream(context.Background(), Request{Prompt: "Write a story"}, func(d string) error { deltas = append(deltas, d); return nil })
	if err != nil || text != "Once upon" || strings.Join(deltas, "|") != "Once |upon" {
		t.Fatalf("%q %q %v", text, deltas, err)
	}
	if p.requests[0].body["stream"] != true {
		t.Fatalf("stream flag not sent: %v", p.requests[0].body)
	}
	if _, err := c.Stream(context.Background(), Request{Prompt: "again"}, nil); err == nil || err.Error() != "Overloaded" {
		t.Fatalf("%v", err)
	}
}

func TestAnthropicAttachments(t *testing.T) {
	p, srv := newProvider(t, reply{body: `{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`})
	c, _ := New(Config{Model: "anthropic/claude-opus-5-5", BaseURL: srv.URL, Getenv: env(nil)})
	_, err := c.Complete(context.Background(), Request{Messages: []Message{
		{Role: "system", Content: "Summarize."},
		{Role: "user", Parts: []Part{TextPart("Here:"), FilePart([]byte("%PDF"), "application/pdf"), ImagePart([]byte{1, 2}, "")}},
	}, Options: Options{System: "First."}})
	if err != nil {
		t.Fatal(err)
	}
	body := p.requests[0].body
	if body["system"] != "First.\n\nSummarize." {
		t.Fatalf("system %v", body["system"])
	}
	want := `[{"content":[{"text":"Here:","type":"text"},{"source":{"data":"JVBERg==","media_type":"application/pdf","type":"base64"},"type":"document"},{"source":{"data":"AQI=","media_type":"image/png","type":"base64"},"type":"image"}],"role":"user"}]`
	if got := mustJSON(t, body["messages"]); got != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
}

func TestOpenAIText(t *testing.T) {
	p, srv := newProvider(t, reply{body: `{"model":"gpt-5-mini","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Bonjour"}}],"usage":{"prompt_tokens":9,"completion_tokens":1}}`})
	c, err := New(Config{Model: "openai/gpt-5-mini", Getenv: env(map[string]string{"OPENAI_API_KEY": "sk-openai"})})
	if err != nil {
		t.Fatal(err)
	}
	// The catalog URL is fixed; point the client at the stand-in through
	// its backend, keeping the key it read from OPENAI_API_KEY.
	c.backend.(*httpBackend).baseURL = srv.URL
	temp := 0.2
	res, err := c.Complete(context.Background(), Request{Prompt: "hello", Options: Options{System: "Translate.", MaxTokens: 50, Temperature: &temp, Reasoning: "max"}})
	if err != nil || res.Text() != "Bonjour" || res.Usage != (Usage{9, 1}) {
		t.Fatalf("%+v %v", res, err)
	}
	req := p.requests[0]
	if req.path != "/chat/completions" || req.header.Get("Authorization") != "Bearer sk-openai" {
		t.Fatalf("%s %v", req.path, req.header)
	}
	want := `{"max_completion_tokens":50,"messages":[{"content":"Translate.","role":"system"},{"content":"hello","role":"user"}],"model":"gpt-5-mini","reasoning_effort":"max","temperature":0.2}`
	if got := mustJSON(t, req.body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
}

func TestOpenAICompatibleStructuredOutput(t *testing.T) {
	p, srv := newProvider(t,
		reply{body: `{"choices":[{"finish_reason":"tool_calls","message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"extract-person","arguments":"{\"name\":\"Jane\",\"age\":28}"}}]}}]}`},
		reply{body: `{"choices":[{"finish_reason":"stop","message":{"content":"I cannot."}}]}`},
	)
	c, err := New(Config{Model: "gateway/kimi-k2.6", BaseURL: srv.URL + "/v1", Headers: map[string]string{"cf-aig-authorization": "Bearer gw"}, Getenv: env(map[string]string{"OPENAI_API_KEY": "must-not-leak"})})
	if err != nil {
		t.Fatal(err)
	}
	extract := Prompt[string]{
		Name: "extract-person",
		Messages: func(text string) []Message {
			return []Message{{Role: "system", Content: "Extract person data from the text."}, {Role: "user", Content: text}}
		},
		Reasoning: "high",
	}
	got, err := Execute[string, person](context.Background(), c, extract, "Jane is 28.", "")
	if err != nil || got != (person{Name: "Jane", Age: 28}) {
		t.Fatalf("%+v %v", got, err)
	}
	req := p.requests[0]
	if req.path != "/v1/chat/completions" || req.header.Get("Cf-Aig-Authorization") != "Bearer gw" || req.header.Get("Authorization") != "" {
		t.Fatalf("%s %v", req.path, req.header)
	}
	if got := mustJSON(t, req.body["tool_choice"]); got != `{"function":{"name":"extract-person"},"type":"function"}` {
		t.Fatalf("tool_choice %s", got)
	}
	tools := mustJSON(t, req.body["tools"])
	if !strings.Contains(tools, `"name":"extract-person"`) || !strings.Contains(tools, `"required":["name","age"]`) {
		t.Fatalf("tools %s", tools)
	}
	// kimi-k2 takes no effort control, so reasoning_effort is left out.
	if _, has := req.body["reasoning_effort"]; has {
		t.Fatalf("reasoning_effort sent to kimi-k2: %v", req.body)
	}
	if !strings.HasPrefix(mustJSON(t, req.body["messages"]), `[{"content":"You are a data extraction assistant. Always use the \"extract-person\" tool to return your response. Never respond with plain text.\n\nExtract person data from the text.","role":"system"}`) {
		t.Fatalf("messages %s", mustJSON(t, req.body["messages"]))
	}

	_, err = Execute[string, person](context.Background(), c, extract, "nothing", "other-model")
	if err == nil || !strings.HasPrefix(err.Error(), "AI did not return structured output.") {
		t.Fatalf("%v", err)
	}
	if p.requests[1].body["model"] != "other-model" {
		t.Fatalf("model override not sent: %v", p.requests[1].body["model"])
	}
}

func TestOpenAIStream(t *testing.T) {
	sse := "data: {\"model\":\"m\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	_, srv := newProvider(t, reply{contentType: "text/event-stream", body: sse})
	c, _ := New(Config{Model: "local/m", BaseURL: srv.URL, Getenv: env(nil)})
	var deltas []string
	text, err := c.Stream(context.Background(), Request{Prompt: "hi"}, func(d string) error { deltas = append(deltas, d); return nil })
	if err != nil || text != "Hello" || strings.Join(deltas, "|") != "Hel|lo" {
		t.Fatalf("%q %q %v", text, deltas, err)
	}
}

func TestEmbed(t *testing.T) {
	p, srv := newProvider(t, reply{body: `{"data":[{"index":1,"embedding":[0.3]},{"index":0,"embedding":[0.1,0.2]}]}`})
	c, _ := New(Config{Model: "local/m", BaseURL: srv.URL, APIKey: "k", EmbeddingModel: "embed-1", Getenv: env(nil)})
	got, err := c.Embed(context.Background(), "one", "two")
	if err != nil || mustJSON(t, got) != `[[0.1,0.2],[0.3]]` {
		t.Fatalf("%v %v", got, err)
	}
	if p.requests[0].path != "/embeddings" || mustJSON(t, p.requests[0].body) != `{"input":["one","two"],"model":"embed-1"}` ||
		p.requests[0].header.Get("Authorization") != "Bearer k" {
		t.Fatalf("%+v", p.requests[0])
	}
}

func TestCloudflareGateway(t *testing.T) {
	if _, err := New(Config{Model: "cloudflare-ai-gateway/anthropic/claude-sonnet-5-5", Getenv: env(nil)}); err == nil {
		t.Fatal("missing account/gateway accepted")
	}
	c, err := New(Config{Model: "cloudflare-ai-gateway/anthropic/claude-sonnet-5-5", Getenv: env(map[string]string{
		"CLOUDFLARE_API_KEY": "cf", "CLOUDFLARE_ACCOUNT_ID": "acc", "CLOUDFLARE_GATEWAY_ID": "gw"})})
	if err != nil {
		t.Fatal(err)
	}
	b := c.backend.(*httpBackend)
	if b.baseURL != "https://gateway.ai.cloudflare.com/v1/acc/gw/compat" || b.headers["cf-aig-authorization"] != "Bearer cf" || b.apiKey != "" || c.Model() != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("%+v", b)
	}
}
