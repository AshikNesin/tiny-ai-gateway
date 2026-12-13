package edge

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/quick"

	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

func TestParseChatRequest(t *testing.T) {
	r, err := ParseChatRequest([]byte(`{"model":"m","stream":true,"stream_options":{"include_usage":true},
		"stop":"X","max_tokens":5,"temperature":0.2,"seed":1,
		"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}],
		"messages":[{"role":"system","content":"s"},
		{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"ok"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Stream || !r.IncludeUsage || *r.MaxTokens != 5 || r.Stop[0] != "X" || !r.HasImages || len(r.Tools) != 1 {
		t.Fatalf("%+v", r)
	}
	if r.Messages[2].ToolCalls[0].Name != "f" || r.Messages[3].ToolCallID != "c1" || r.Messages[1].Parts[1].Kind != schema.PartImage {
		t.Fatalf("messages %+v", r.Messages)
	}
	if !strings.Contains(strings.Join(r.Fields, ","), "seed") {
		t.Fatal("fields")
	}
	for _, bad := range []string{`{`, `{"model":"m"}`, `{"model":"m","messages":[{"role":"x","content":"a"}]}`} {
		if _, err := ParseChatRequest([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestAppendString(t *testing.T) {
	f := func(s string) bool {
		var back string
		if err := json.Unmarshal(appendString(nil, s), &back); err != nil {
			return false
		}
		want, _ := json.Marshal(s)
		var w string
		json.Unmarshal(want, &w)
		return back == w
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
	if string(appendString(nil, "a\"\n\x01\xff")) != `"a\"\n\u0001�"` {
		t.Fatal(string(appendString(nil, "a\"\n\x01\xff")))
	}
}

func TestStreamEncoder(t *testing.T) {
	e := NewStreamEncoder("m", true, false)
	var b []byte
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvText, Data: []byte("hi")})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvReasoning, Data: []byte("hidden")})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvToolStart, ToolIndex: 0, ToolID: "c", ToolName: "f"})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvToolArgs, Data: []byte(`{"a"`)})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvFinish, Finish: "tool_calls"})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvUsage, Usage: schema.Usage{Input: 3, Output: 4}})
	events := strings.Split(strings.TrimSpace(string(b)), "\n\n")
	if len(events) != 6 || strings.Contains(string(b), "hidden") {
		t.Fatalf("got %d events:\n%s", len(events), b)
	}
	for _, ev := range events {
		var v map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(ev, "data: ")), &v); err != nil {
			t.Fatalf("bad JSON %s: %v", ev, err)
		}
	}
	if !strings.Contains(events[5], `"total_tokens":7`) || !strings.Contains(events[4], `"finish_reason":"tool_calls"`) {
		t.Fatal(string(b))
	}
}

func BenchmarkEncodeText(b *testing.B) {
	e := NewStreamEncoder("model", false, false)
	ev := schema.StreamEvent{Kind: schema.EvText, Data: []byte("Hello, this is a token.")}
	buf := make([]byte, 0, 512)
	b.ReportAllocs()
	for b.Loop() {
		buf = e.Encode(buf[:0], ev)
	}
}

func TestRawStreamGetsNoSecondFinish(t *testing.T) {
	e := NewStreamEncoder("m", true, false)
	var b []byte
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvRaw, Data: []byte(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvFinish, Finish: "stop"})
	b = e.Encode(b, schema.StreamEvent{Kind: schema.EvUsage, Usage: schema.Usage{Input: 1}})
	if n := strings.Count(string(b), "finish_reason"); n != 1 || strings.Contains(string(b), "usage") {
		t.Fatalf("got:\n%s", b)
	}
}

func TestWithModel(t *testing.T) {
	for in, want := range map[string]string{
		`{"id":"x","model":"gpt-4o-2024","choices":[]}`:         `{"id":"x","model":"fast","choices":[]}`,
		`{"model" : "a\"b"}`:                                    `{"model" : "fast"}`,
		`{"content":"say \"model","model":"m"}`:                 `{"content":"say \"model","model":"fast"}`,
		`{"type":"message_start","message":{"model":"claude"}}`: `{"type":"message_start","message":{"model":"fast"}}`,
		`{"choices":[]}`:                                        `{"choices":[]}`,
	} {
		if got := string(WithModel([]byte(in), "fast")); got != want {
			t.Errorf("%s: got %s", in, got)
		}
	}
}

func TestJSONErrorsNameNoGoTypes(t *testing.T) {
	_, err := ParseChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":"5"}`))
	if err == nil || err.Error() != "invalid request: max_tokens must be a number, not string" {
		t.Errorf("%v", err)
	}
	_, err = ParseMessagesRequest([]byte(`[1]`))
	if err == nil || strings.Contains(err.Error(), "anRequest") {
		t.Errorf("%v", err)
	}
}
