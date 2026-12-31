package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const chatBody = `{"model":"alias","max_tokens":100,"seed":7,"reasoning_effort":"low","stream":true,
 "tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],
 "tool_choice":"required",
 "messages":[{"role":"system","content":"be brief"},
  {"role":"user","content":[{"type":"text","text":"weather?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}]},
  {"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},
  {"role":"tool","tool_call_id":"c1","content":"sunny"},
  {"role":"user","content":"thanks"}]}`

func model(kind string) *Model {
	return &Model{Upstream: "up-model", Reasoning: true, BaseURL: "https://example.test"}
}

func build(t *testing.T, a Adapter, kind string) (map[string]any, []string, string) {
	t.Helper()
	req, err := ParseChatRequest([]byte(chatBody))
	if err != nil {
		t.Fatal(err)
	}
	r, dropped, err := a.Chat(context.Background(), model(kind), "sk", req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v, dropped, r.URL.String()
}

func TestAnthropicRequest(t *testing.T) {
	v, dropped, u := build(t, Anthropic{}, KindAnthropic)
	if u != "https://example.test/v1/messages" || v["model"] != "up-model" || v["system"] != "be brief" {
		t.Fatalf("%s %v", u, v)
	}
	msgs := v["messages"].([]any)
	// user, assistant(tool_use), user(tool_result + "thanks") merged
	if len(msgs) != 3 {
		t.Fatalf("messages = %d: %v", len(msgs), msgs)
	}
	last := msgs[2].(map[string]any)["content"].([]any)
	if last[0].(map[string]any)["type"] != "tool_result" || last[1].(map[string]any)["text"] != "thanks" {
		t.Fatalf("merge: %v", last)
	}
	use := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if use["input"].(map[string]any)["city"] != "Paris" {
		t.Fatal("tool_use input")
	}
	if v["tool_choice"].(map[string]any)["type"] != "any" || v["thinking"].(map[string]any)["budget_tokens"].(float64) != 1024 {
		t.Fatalf("tool_choice/thinking: %v", v)
	}
	if v["max_tokens"].(float64) != 2048 {
		t.Fatalf("max_tokens must exceed thinking budget: %v", v["max_tokens"])
	}
	if len(dropped) != 1 || dropped[0] != "seed" {
		t.Fatalf("dropped = %v", dropped)
	}
}

func TestGeminiRequest(t *testing.T) {
	v, _, u := build(t, Gemini{}, KindGemini)
	if u != "https://example.test/v1beta/models/up-model:streamGenerateContent?alt=sse" {
		t.Fatal(u)
	}
	contents := v["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("contents = %v", contents)
	}
	fr := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["name"] != "get_weather" || fr["response"].(map[string]any)["result"] != "sunny" {
		t.Fatalf("functionResponse = %v", fr)
	}
	if v["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)["mode"] != "ANY" {
		t.Fatal("toolConfig")
	}
}

func TestOpenAIRequest(t *testing.T) {
	v, dropped, u := build(t, OpenAI{}, KindOpenAI)
	if u != "https://example.test/chat/completions" || v["model"] != "up-model" || dropped != nil {
		t.Fatal(u, v)
	}
	if v["stream_options"].(map[string]any)["include_usage"] != true || v["seed"].(float64) != 7 {
		t.Fatal("stream_options / unknown fields must be preserved")
	}
}

func collect(t *testing.T, d Decoder) ([]StreamEvent, error) {
	var out []StreamEvent
	for {
		ev, err := d.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		ev.Data = append([]byte(nil), ev.Data...)
		out = append(out, ev)
	}
}

func TestAnthropicStream(t *testing.T) {
	s := `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":1}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"f"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}

data: {"type":"message_stop"}

`
	evs, err := collect(t, Anthropic{}.Stream(strings.NewReader(s), &ChatRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 5 || string(evs[0].Data) != "Hi" || evs[1].ToolName != "f" || evs[2].ToolIndex != 0 || evs[3].Finish != "tool_calls" {
		t.Fatalf("%+v", evs)
	}
	if u := evs[4].Usage; u.Input != 100 || u.CachedInput != 90 || u.Output != 7 {
		t.Fatalf("usage %+v", u)
	}
	_, err = collect(t, Anthropic{}.Stream(strings.NewReader(s[:300]), &ChatRequest{}))
	if err != ErrTruncated {
		t.Fatalf("truncated stream: %v", err)
	}
}

func TestGeminiStream(t *testing.T) {
	s := `data: {"candidates":[{"content":{"parts":[{"text":"think","thought":true},{"text":"Hel"}]}}]}

data: {"candidates":[{"content":{"parts":[{"text":"lo"},{"functionCall":{"name":"f","args":{"x":1}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"thoughtsTokenCount":2}}

`
	evs, err := collect(t, Gemini{}.Stream(strings.NewReader(s), &ChatRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	kinds := ""
	for _, e := range evs {
		kinds += string("RrtSAUFE"[e.Kind])
	}
	if kinds != "trrSAFU" { // reasoning, text, text, tool start, args, finish, usage
		t.Fatalf("kinds = %s", kinds)
	}
	if evs[5].Finish != "tool_calls" || evs[6].Usage.Output != 5 || evs[6].Usage.Reasoning != 2 || string(evs[4].Data) != `{"x":1}` {
		t.Fatalf("%+v", evs)
	}
}

func TestOpenAIStream(t *testing.T) {
	s := `data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}

data: [DONE]

`
	evs, err := collect(t, OpenAI{}.Stream(strings.NewReader(s), &ChatRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	// usage chunk is stripped because the client did not ask for it
	if len(evs) != 4 || evs[0].Kind != EvRaw || evs[2].Kind != EvFinish || evs[3].Usage.Input != 4 {
		t.Fatalf("%+v", evs)
	}
	evs, _ = collect(t, OpenAI{}.Stream(strings.NewReader(s), &ChatRequest{IncludeUsage: true}))
	if len(evs) != 5 || !evs[3].RawHasUsage {
		t.Fatalf("with usage: %+v", evs)
	}
}

func TestParseChat(t *testing.T) {
	r, err := Anthropic{}.ParseChat([]byte(`{"id":"m1","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"yo"}],"stop_reason":"max_tokens","usage":{"input_tokens":3,"output_tokens":4,"cache_creation_input_tokens":2}}`))
	if err != nil || r.Text != "yo" || r.Reasoning != "hm" || r.Finish != "length" || r.Usage.Input != 5 || r.Usage.CacheWrite != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = Gemini{}.ParseChat([]byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}`))
	if err != nil || r.Finish != "tool_calls" || r.ToolCalls[0].ID != "call_0" || r.Usage.Output != 2 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestUsageTap(t *testing.T) {
	tp := NewUsageTap(KindAnthropic)
	tp.Feed([]byte(`{"type":"message_start","message":{"model":"claude-x","usage":{"input_tokens":10,"cache_creation_input_tokens":5,"output_tokens":1}}}`))
	tp.Feed([]byte(`{"type":"content_block_delta","delta":{"text":"hi"}}`))
	tp.Feed([]byte(`{"type":"message_delta","usage":{"output_tokens":20}}`))
	u, ok := tp.Usage()
	if !ok || u.Input != 15 || u.Output != 20 || u.CacheWrite != 5 || tp.Model() != "claude-x" {
		t.Fatalf("%+v %s", u, tp.Model())
	}
	tp = NewUsageTap(KindOpenAI)
	tp.Feed([]byte(`{"type":"response.completed","response":{"model":"gpt","usage":{"input_tokens":8,"output_tokens":3,"input_tokens_details":{"cached_tokens":4}}}}`))
	if u, _ := tp.Usage(); u.Input != 8 || u.CachedInput != 4 {
		t.Fatalf("responses api %+v", u)
	}
	tp = NewUsageTap(KindGemini)
	tp.FeedTail([]byte(`...},"usageMetadata": {"promptTokenCount": 9, "candidatesTokenCount": 1}}]`))
	if u, _ := tp.Usage(); u.Input != 9 {
		t.Fatalf("tail %+v", u)
	}
}

func TestReportedCost(t *testing.T) {
	// OpenRouter: "cost" is the whole charge, except with BYOK, where the
	// provider's own charge is added.
	for body, want := range map[string]float64{
		`{"usage":{"prompt_tokens":1,"completion_tokens":1,"cost":0.002}}`:                                                                0.002,
		`{"usage":{"prompt_tokens":1,"completion_tokens":1,"cost":0.001,"is_byok":true,"cost_details":{"upstream_inference_cost":0.01}}}`: 0.011,
		`{"usage":{"prompt_tokens":1,"completion_tokens":1}}`:                                                                             0,
	} {
		tap := NewUsageTap("openai_compatible")
		tap.Feed([]byte(body))
		if u, _ := tap.Usage(); u.CostUSD != want {
			t.Errorf("%s: %v, want %v", body, u.CostUSD, want)
		}
	}
}

func TestParseModelList(t *testing.T) {
	for _, c := range []struct{ kind, body, want string }{
		{KindOpenAI, `{"data":[{"id":"b"},{"id":"a"},{"id":"a"},{"id":""}]}`, "a,b"},
		{KindAnthropic, `{"data":[{"id":"claude-x","display_name":"X"}],"has_more":false}`, "claude-x"},
		{KindGemini, `{"models":[{"name":"models/gemini-2.5-flash"},{"name":"models/text-embedding-004"}]}`, "gemini-2.5-flash,text-embedding-004"},
	} {
		got, err := parseModelList(c.kind, []byte(c.body))
		if err != nil || strings.Join(got, ",") != c.want {
			t.Errorf("%s: %v %v, want %s", c.kind, got, err, c.want)
		}
	}
	if _, err := parseModelList(KindOpenAI, []byte("<html>")); err == nil {
		t.Error("an unreadable list was accepted")
	}
}

func TestListModelsHidesTheKey(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-good" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`."}}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"m1"}]}`)
	}))
	defer up.Close()
	if ids, err := ListModels(context.Background(), nil, KindOpenAI, up.URL, "sk-good"); err != nil || strings.Join(ids, ",") != "m1" {
		t.Fatalf("good key: %v %v", ids, err)
	}
	_, err := ListModels(context.Background(), nil, KindOpenAI, up.URL, "sk-bad-123")
	if err == nil || strings.Contains(err.Error(), "sk-bad-123") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("bad key: %v", err)
	}
}

// The admin page shows why a model list could not be fetched in words,
// not as a Go error chain.
func TestUnreachableInPlainWords(t *testing.T) {
	err := unreachable("api.openai.com", &url.Error{Op: "Get", URL: "https://api.openai.com/v1/models",
		Err: &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "api.openai.com", IsNotFound: true}}})
	if got := err.Error(); !strings.HasPrefix(got, "could not reach api.openai.com: DNS lookup failed") {
		t.Fatalf("got %q", got)
	}
}

// A provider that answers an error in plain text, not JSON, still has its
// words passed on; an HTML page or message-less JSON does not.
func TestPlainTextError(t *testing.T) {
	const text = `Model "x" is not in this model list.`
	for _, ad := range []Adapter{OpenAI{}, Anthropic{}} {
		if e := ad.ParseError(400, http.Header{}, []byte(text+"\n")); e.Message != text || e.Class != ClassBadRequest {
			t.Errorf("%T: %q %v", ad, e.Message, e.Class)
		}
		for _, body := range []string{"<html>502</html>", `{"detail":"no"}`, ""} {
			if e := ad.ParseError(400, http.Header{}, []byte(body)); e.Message != "Bad Request" {
				t.Errorf("%T %q: %q", ad, body, e.Message)
			}
		}
	}
}

func TestNeedsMaxCompletionTokens(t *testing.T) {
	for name, want := range map[string]bool{
		"gpt-5.1": true, "gpt-6.1-terra": true, "openai/gpt-5.4-mini": true, "o3": true, "o4-mini": true, "gpt-10": true,
		"gpt-4o": false, "gpt-4.1-mini": false, "gpt-oss-120b": false, "omni-large": false, "claude-sonnet-5-6": false,
		"fireworks/kimi-k3": false, "": false,
	} {
		if got := needsMaxCompletionTokens(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

// Newer Claude models reject parameters older ones take. The translated
// request leaves them out and reports them (ADR-0056).
func TestAnthropicRequestForNewerClaude(t *testing.T) {
	req, err := ParseChatRequest([]byte(strings.Replace(chatBody, `"seed":7`, `"seed":7,"temperature":0.2,"top_p":0.9`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	m := &Model{Upstream: "claude-sonnet-5-6", Reasoning: true, BaseURL: "https://example.test"}
	r, dropped, err := Anthropic{}.Chat(context.Background(), m, "sk", req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	var v map[string]any
	json.Unmarshal(b, &v)
	if v["temperature"] != nil || v["top_p"] != nil {
		t.Errorf("sampling parameters sent: %s", b)
	}
	th := v["thinking"].(map[string]any)
	if th["type"] != "adaptive" || th["budget_tokens"] != nil || v["output_config"].(map[string]any)["effort"] != "low" {
		t.Errorf("thinking: %s", b)
	}
	if v["max_tokens"].(float64) != 100 {
		t.Errorf("max_tokens changed: %v", v["max_tokens"])
	}
	if v["tool_choice"].(map[string]any)["type"] != "auto" || !strings.Contains(v["system"].(string), "calling one of the provided tools") {
		t.Errorf("forced tool_choice: %s", b)
	}
	if want := "seed,temperature,tool_choice,top_p"; strings.Join(dropped, ",") != want {
		t.Errorf("dropped = %v, want %s", dropped, want)
	}
}

func TestParseClaudeModel(t *testing.T) {
	for name, want := range map[string]claudeModel{
		"claude-sonnet-5-6":          {"sonnet", 56},
		"claude-sonnet-5":            {"sonnet", 50},
		"claude-opus-4-5-20251101":   {"opus", 45},
		"claude-sonnet-4-20250514":   {"sonnet", 40},
		"anthropic/claude-haiku-4-5": {"haiku", 45},
		"claude-3-5-sonnet-20241022": {},
		"gpt-5.1":                    {},
		"up-model":                   {},
	} {
		if got := parseClaudeModel(name); got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	for name, want := range map[string][3]bool{ // adaptive, no sampling, no forced tool
		"claude-haiku-4-5":  {false, false, false},
		"claude-sonnet-4-6": {true, false, false},
		"claude-opus-4-8":   {true, true, false},
		"claude-haiku-5-5":  {true, true, false},
		"claude-opus-5":     {true, true, false},
		"claude-sonnet-5-5": {true, true, true},
		"claude-fable-5":    {true, true, false},
		"claude-fable-5-2":  {true, true, true},
	} {
		c := parseClaudeModel(name)
		if got := [3]bool{c.adaptiveThinking(), c.noSampling(), c.noForcedTool()}; got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
