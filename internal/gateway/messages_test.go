package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Tests for POST /v1/messages, the Anthropic-format unified route
// (ADR-0019).

func (g *gw) postMessages(t *testing.T, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", g.url+"/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", g.key) // as Claude Code sends it
	req.Header.Set("anthropic-version", "2023-06-01")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// anEvent is one Messages SSE event as an SDK sees it.
type anEvent struct {
	name string
	data map[string]any
}

// readMessagesStream parses the stream and checks the rules an Anthropic
// SDK relies on: every event has a name equal to its data's type, it
// starts with message_start and ends with message_stop, and every content
// block is started before its deltas and stopped once.
func readMessagesStream(t *testing.T, r io.Reader) []anEvent {
	t.Helper()
	var evs []anEvent
	var name string
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
		} else if v, ok := strings.CutPrefix(line, "data: "); ok {
			var d map[string]any
			if err := json.Unmarshal([]byte(v), &d); err != nil {
				t.Fatalf("bad data %s", v)
			}
			if d["type"] != name {
				t.Fatalf("event %q carries type %v", name, d["type"])
			}
			evs = append(evs, anEvent{name, d})
			name = ""
		}
	}
	if len(evs) < 2 || evs[0].name != "message_start" || evs[len(evs)-1].name != "message_stop" {
		t.Fatalf("stream does not run message_start ... message_stop: %v", names(evs))
	}
	open := map[float64]bool{}
	for _, e := range evs {
		idx, _ := e.data["index"].(float64)
		switch e.name {
		case "content_block_start":
			if open[idx] {
				t.Fatalf("block %v started twice", idx)
			}
			open[idx] = true
		case "content_block_delta":
			if !open[idx] {
				t.Fatalf("delta for block %v that is not open", idx)
			}
		case "content_block_stop":
			if !open[idx] {
				t.Fatalf("stop for block %v that is not open", idx)
			}
			delete(open, idx)
		}
	}
	if len(open) > 0 {
		t.Fatalf("blocks left open: %v", open)
	}
	return evs
}

func names(evs []anEvent) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.name)
	}
	return out
}

// collect joins text deltas and tool input deltas, and returns the stop
// reason and output tokens from message_delta.
func collect(evs []anEvent) (text, toolInput, stop string, outTokens float64) {
	for _, e := range evs {
		switch e.name {
		case "content_block_delta":
			d := e.data["delta"].(map[string]any)
			if s, ok := d["text"].(string); ok {
				text += s
			}
			if s, ok := d["partial_json"].(string); ok {
				toolInput += s
			}
		case "message_delta":
			stop, _ = e.data["delta"].(map[string]any)["stop_reason"].(string)
			outTokens, _ = e.data["usage"].(map[string]any)["output_tokens"].(float64)
		}
	}
	return
}

func TestMessagesStreamEveryProvider(t *testing.T) {
	// A provider named anthropic, as the built-in catalog makes, so that
	// bare model names have somewhere to go.
	g := newGateway(t, `
  - {name: anthropic, kind: anthropic, base_url: "%[1]s", allow_private: true, keys: ["value:sk-ant-default"]}`)
	for _, tc := range []struct{ model, want string }{
		{"fast", "tok0 tok1 tok2 tok3 tok4 "}, // OpenAI-compatible: translated
		{"claude", "tok0 tok1 tok2 tok3 "},    // Anthropic: forwarded
		{"gemini", "tok0 tok1 tok2 "},         // Gemini: translated
		{"oai/mock_tokens2", "tok0 tok1 "},    // provider/model
		{"mock_tokens1", "tok0 "},             // bare name: anthropic/mock_tokens1
	} {
		resp := g.postMessages(t, `{"model":"`+tc.model+`","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s", tc.model, resp.StatusCode, b)
		}
		evs := readMessagesStream(t, resp.Body)
		text, _, stop, out := collect(evs)
		if text != tc.want || stop != "end_turn" || out == 0 {
			t.Errorf("%s: text %q stop %q output %v", tc.model, text, stop, out)
		}
	}
	for _, row := range g.rows(t, 5) {
		if row.Status != 200 || row.OutputTokens == 0 || row.UsageEstimated {
			t.Errorf("row %+v", row)
		}
	}
	found := false
	for _, row := range g.rows(t, 5) {
		found = found || (row.Route == "anthropic/mock_tokens1" && row.Provider == "anthropic")
	}
	if !found {
		t.Error("the bare name did not go to anthropic/mock_tokens1")
	}
}

func TestMessagesForwardedToAnthropic(t *testing.T) {
	g := newGateway(t)
	// Anthropic-only features must reach Anthropic untouched.
	body := `{"model":"claude","max_tokens":100,"system":[{"type":"text","text":"be brief","cache_control":{"type":"ephemeral"}}],
		"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`
	resp := g.postMessages(t, body, map[string]string{"anthropic-beta": "interleaved-thinking-2025-05-14"})
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	var sent map[string]any
	json.Unmarshal(g.mock.LastBody(), &sent)
	if sent["model"] != "mock_tokens4" || sent["thinking"] == nil || !strings.Contains(string(g.mock.LastBody()), "cache_control") {
		t.Errorf("upstream body %s", g.mock.LastBody())
	}
	if h := g.mock.LastHeader("anthropic-beta"); h != "interleaved-thinking-2025-05-14" {
		t.Errorf("anthropic-beta %q", h)
	}
	if !strings.HasPrefix(g.mock.LastAuth(), "sk-ant-") {
		t.Errorf("provider credential %q", g.mock.LastAuth())
	}
	// The answer is Anthropic's own body.
	if !strings.Contains(string(b), `"id":"msg_mock"`) {
		t.Errorf("response %s", b)
	}
	if resp.Header.Get("X-Gateway-Dropped-Params") != "" {
		t.Errorf("nothing is dropped when forwarding: %q", resp.Header.Get("X-Gateway-Dropped-Params"))
	}
}

func TestMessagesTranslatedNonStream(t *testing.T) {
	g := newGateway(t)
	body := `{"model":"fast","max_tokens":100,"system":"be brief","metadata":{"user_id":"u"},
		"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	resp := g.postMessages(t, body, nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	var out struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Model   string `json:"model"`
		Content []struct {
			Type, Text string
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	json.Unmarshal(b, &out)
	if out.Type != "message" || out.Role != "assistant" || out.Model != "fast" || len(out.Content) != 1 ||
		out.Content[0].Text != "tok0 tok1 tok2 tok3 tok4 " || out.StopReason != "end_turn" || out.Usage.OutputTokens != 5 {
		t.Errorf("response %s", b)
	}
	// The system prompt became an OpenAI system message.
	var sent struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	json.Unmarshal(g.mock.LastBody(), &sent)
	if len(sent.Messages) != 2 || sent.Messages[0].Role != "system" || sent.Messages[0].Content != "be brief" {
		t.Errorf("upstream body %s", g.mock.LastBody())
	}
	if d := resp.Header.Get("X-Gateway-Dropped-Params"); d != "metadata" {
		t.Errorf("dropped %q, want metadata", d)
	}
}

func TestMessagesToolRoundTripThroughOpenAI(t *testing.T) {
	g := newGateway(t)
	// A whole tool turn, as Claude Code sends it, to an OpenAI model.
	body := `{"model":"oai/mock_tool_tokens3","max_tokens":100,"stream":true,
		"tools":[{"name":"mock_tool","description":"d","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"any"},
		"messages":[
		  {"role":"user","content":"run it"},
		  {"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"toolu_1","name":"mock_tool","input":{"n":1}}]},
		  {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"42"}]},{"type":"text","text":"again"}]}]}`
	resp := g.postMessages(t, body, nil)
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	evs := readMessagesStream(t, resp.Body)
	_, input, stop, _ := collect(evs)
	if input != `{"n":12}` || stop != "tool_use" {
		t.Errorf("tool input %q stop %q", input, stop)
	}
	var sent struct {
		ToolChoice any `json:"tool_choice"`
		Messages   []struct {
			Role       string `json:"role"`
			Content    any    `json:"content"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	json.Unmarshal(g.mock.LastBody(), &sent)
	m := sent.Messages
	if sent.ToolChoice != "required" || len(m) != 4 || m[1].ToolCalls[0].Function.Arguments != `{"n":1}` ||
		m[2].Role != "tool" || m[2].ToolCallID != "toolu_1" || m[2].Content != "42" || m[3].Content != "again" {
		t.Errorf("upstream body %s", g.mock.LastBody())
	}
}

func TestMessagesErrorsInAnthropicShape(t *testing.T) {
	g := newGateway(t)
	check := func(resp *http.Response, status int, typ string) {
		t.Helper()
		var e struct {
			Type  string `json:"type"`
			Error struct{ Type, Message string }
		}
		json.NewDecoder(resp.Body).Decode(&e)
		if resp.StatusCode != status || e.Type != "error" || e.Error.Type != typ || e.Error.Message == "" {
			t.Errorf("got %d %+v, want %d %s", resp.StatusCode, e, status, typ)
		}
	}
	check(g.postMessages(t, `{"model":"nope/x","messages":[{"role":"user","content":"hi"}]}`, nil), 404, "not_found_error")
	check(g.postMessages(t, `{"model":"fast","messages":[]}`, nil), 400, "invalid_request_error")
	check(g.postMessages(t, `{"model":"fast","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"x-api-key": "tgw_bad"}), 401, "authentication_error")
	check(g.postMessages(t, `{"model":"broken","messages":[{"role":"user","content":"hi"}]}`, nil), 503, "overloaded_error")
}

func TestMessagesInStreamError(t *testing.T) {
	g := newGateway(t)
	resp := g.postMessages(t, `{"model":"oai/mock_tokens5_err2","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "event: error\ndata: {\"error\":") || strings.Contains(string(b), "message_stop") {
		t.Errorf("stream %s", b)
	}
	if row := g.lastRow(t); !row.StreamTruncated {
		t.Errorf("row %+v", row)
	}
}
