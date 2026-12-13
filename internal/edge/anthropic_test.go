package edge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

func TestParseMessagesRequest(t *testing.T) {
	r, err := ParseMessagesRequest([]byte(`{"model":"openai/x","max_tokens":50,"stop_sequences":["END"],
		"system":[{"type":"text","text":"a"},{"type":"text","text":"b"}],
		"thinking":{"type":"enabled","budget_tokens":1024},
		"tools":[{"name":"f","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}],
		"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},
		  {"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"x"}}]},
		  {"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"s"},{"type":"text","text":"yes"}]},
		  {"role":"system","content":[{"type":"text","text":"reminder"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Format != schema.FormatAnthropic || *r.MaxTokens != 50 || r.Stop[0] != "END" || !r.HasImages {
		t.Fatalf("%+v", r)
	}
	if r.Messages[0].Role != schema.RoleSystem || r.Messages[0].Text() != "a\n\nb" {
		t.Errorf("system %+v", r.Messages[0])
	}
	if r.Messages[1].Parts[0].ImageURL != "data:image/png;base64,AAAA" {
		t.Errorf("image %+v", r.Messages[1])
	}
	if len(r.Tools) != 1 || r.Tools[0].Name != "f" {
		t.Errorf("tools %+v", r.Tools)
	}
	if a := r.Messages[2]; a.Text() != "yes" || len(a.Parts) != 1 {
		t.Errorf("thinking block not dropped: %+v", a)
	}
	if m := r.Messages[3]; m.Role != schema.RoleSystem || m.Text() != "reminder" {
		t.Errorf("system message in the list: %+v", m)
	}
	// Renamed to OpenAI terms, and Anthropic-only features listed so
	// that adapters can report them as dropped.
	want := []string{"content.document", "max_tokens", "messages", "model", "server_tools", "stop", "thinking", "tools"}
	if !slices.Equal(r.Fields, want) {
		t.Errorf("fields %v, want %v", r.Fields, want)
	}
	for _, bad := range []string{`{"messages":[{"role":"user","content":"x"}]}`, `{"model":"m","messages":[]}`,
		`{"model":"m","messages":[{"role":"tool","content":"x"}]}`, `{"model":"m","messages":[{"role":"user","content":7}]}`} {
		if _, err := ParseMessagesRequest([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestMessagesStreamEncoderEmpty(t *testing.T) {
	// A provider that sends nothing but a finish still yields a valid,
	// empty message.
	e := NewMessagesStreamEncoder("m", 0)
	out := e.Encode(nil, schema.StreamEvent{Kind: schema.EvFinish, Finish: schema.FinishLength})
	out = e.End(out)
	s := string(out)
	for _, want := range []string{"event: message_start", `"stop_reason":"max_tokens"`, "event: message_stop"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "content_block") {
		t.Errorf("no block was opened, so none may be closed: %s", s)
	}
}

func TestEncodeMessagesResponse(t *testing.T) {
	b := EncodeMessagesResponse(&schema.ChatResponse{Text: "hi", Reasoning: "secret",
		ToolCalls: []schema.ToolCall{{ID: "c1", Name: "f", Arguments: "not json"}}, Finish: schema.FinishToolCalls,
		Usage: schema.Usage{Input: 100, CachedInput: 60, Output: 7}}, "m")
	var out struct {
		Content []struct {
			Type  string          `json:"type"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			InputTokens          int `json:"input_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	json.Unmarshal(b, &out)
	if len(out.Content) != 2 || out.Content[1].Type != "tool_use" || string(out.Content[1].Input) != "{}" ||
		out.StopReason != "tool_use" || out.Usage.InputTokens != 40 || out.Usage.CacheReadInputTokens != 60 {
		t.Errorf("%s", b)
	}
	if strings.Contains(string(b), "secret") {
		t.Errorf("reasoning leaked into the response: %s", b)
	}
}
