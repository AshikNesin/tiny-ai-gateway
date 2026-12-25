package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// fakeACP is a tiny ACP agent over net.Pipe for tests. It speaks just
// enough of the public protocol for Client and Runner tests.
type fakeACP struct {
	t        *testing.T
	client   *Client
	srv      net.Conn
	mu       sync.Mutex
	config   map[string]string
	prompts  []string
	sysApp   string
	mode     string
	closed   bool
	canceled chan string
}

func newFakeACP(t *testing.T, onPrompt func(srv *fakeACP, id json.RawMessage, sessionID, text string)) *fakeACP {
	t.Helper()
	a, b := net.Pipe()
	f := &fakeACP{t: t, srv: a, config: map[string]string{}, canceled: make(chan string, 4)}
	f.client = newClient(b, nil)
	go f.serve(onPrompt)
	t.Cleanup(func() {
		f.client.Close()
		_ = a.Close()
	})
	return f
}

func (f *fakeACP) send(v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	_, _ = f.srv.Write(append(b, '\n'))
}

func (f *fakeACP) serve(onPrompt func(srv *fakeACP, id json.RawMessage, sessionID, text string)) {
	dec := json.NewDecoder(bufio.NewReader(f.srv))
	for {
		var in struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := dec.Decode(&in); err != nil {
			f.mu.Lock()
			f.closed = true
			f.mu.Unlock()
			return
		}
		switch in.Method {
		case "initialize":
			f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "Fake Agent", "version": "0.1"},
				"agentCapabilities": map[string]any{
					"loadSession":         true,
					"sessionCapabilities": map[string]any{"close": map[string]any{}},
					"_meta": map[string]any{"antigravity": map[string]any{
						"turnUsage": true, "systemPrompt": map[string]any{"append": true},
					}},
				},
			}})
		case "session/new":
			var p map[string]any
			_ = json.Unmarshal(in.Params, &p)
			if meta, ok := p["_meta"].(map[string]any); ok {
				if ag, ok := meta["antigravity"].(map[string]any); ok {
					if sp, ok := ag["systemPrompt"].(map[string]any); ok {
						if s, ok := sp["append"].(string); ok {
							f.mu.Lock()
							f.sysApp = s
							f.mu.Unlock()
						}
					}
				}
			}
			f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{
				"sessionId": "sess_1",
				"models": map[string]any{"availableModels": []map[string]string{
					{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon High"},
					{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon Low"},
					{"modelId": "gemini-4-carbon-medium", "name": "Gemini 4 Carbon"},
				}},
				"configOptions": []map[string]any{
					{"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": "gemini-4-neon",
						"options": []map[string]string{{"value": "gemini-4-neon", "name": "Neon"}, {"value": "gemini-4-carbon", "name": "Carbon"}}},
					{"id": "thought_level", "name": "Thinking", "category": "thought_level", "type": "select", "currentValue": "medium",
						"options": []map[string]string{{"value": "low", "name": "Low"}, {"value": "medium", "name": "Medium"}, {"value": "high", "name": "High"}}},
					{"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": "default",
						"options": []map[string]string{{"value": "plan", "name": "Plan"}, {"value": "default", "name": "Default"}}},
				},
				"_meta": map[string]any{"antigravity": map[string]any{"tier": map[string]string{"name": "Test Plan", "id": "pro"}}},
			}})
		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(in.Params, &p)
			f.mu.Lock()
			f.config[p.ConfigID] = p.Value
			f.mu.Unlock()
			f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{"configOptions": []any{}}})
		case "session/close":
			f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{}})
		case "session/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(in.Params, &p)
			select {
			case f.canceled <- p.SessionID:
			default:
			}
		case "session/prompt":
			if onPrompt == nil {
				f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(in.Params, &p)
			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}
			f.mu.Lock()
			f.prompts = append(f.prompts, text)
			f.mu.Unlock()
			go onPrompt(f, in.ID, p.SessionID, text)
		default:
			if len(in.ID) > 0 {
				f.send(map[string]any{"jsonrpc": "2.0", "id": in.ID, "error": map[string]any{"code": -32601, "message": "not found"}})
			}
		}
	}
}

func (f *fakeACP) update(sessionID string, update map[string]any, meta map[string]any) {
	params := map[string]any{"sessionId": sessionID, "update": update}
	if meta != nil {
		params["_meta"] = meta
	}
	f.send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": params})
}

func TestClientHandshakeAndPrompt(t *testing.T) {
	f := newFakeACP(t, func(srv *fakeACP, id json.RawMessage, sid, text string) {
		srv.update(sid, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "thinking"}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "hello "}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "world"}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "session_info_update"}, map[string]any{
			"antigravity": map[string]any{"turnUsage": map[string]any{"inputTokens": 5, "outputTokens": 2}},
		})
		srv.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"stopReason": "end_turn",
			"_meta":      map[string]any{"antigravity": map[string]any{"turnUsage": map[string]any{"inputTokens": 5, "outputTokens": 2, "thinkingTokens": 1}}},
		}})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	init, caps, err := f.client.Initialize(ctx)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if caps.SystemPromptAppend != true || caps.TurnUsage != true {
		t.Fatalf("caps = %+v", caps)
	}
	if init.AgentInfo.Name != "Fake Agent" {
		t.Fatalf("agentInfo = %+v", init.AgentInfo)
	}
	sess, err := f.client.NewSession(ctx, "/tmp", "be brief", true)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	if _, err := f.client.SetConfigOption(ctx, sess.SessionID, "model", "gemini-4-neon"); err != nil {
		t.Fatalf("set config: %v", err)
	}
	var got []string
	var thinking int
	var usage *Usage
	res, err := f.client.Prompt(ctx, sess.SessionID, "hi", func(u SessionUpdate) {
		if uu := u.Usage(); uu != nil {
			usage = uu
		}
		if u.Kind() == "agent_thought_chunk" {
			thinking++
			return
		}
		if txt := u.Text(); txt != "" {
			got = append(got, txt)
		}
	})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if strings.Join(got, "") != "hello world" || thinking != 1 {
		t.Fatalf("updates: text=%q thinking=%d", strings.Join(got, ""), thinking)
	}
	if usage == nil || usage.Input != 5 || usage.Output != 2 {
		t.Fatalf("update usage = %+v", usage)
	}
	if ru := res.Usage(); ru == nil || ru.Thinking() != 1 {
		t.Fatalf("result usage = %+v", res.Usage())
	}
	if res.StopReason != "end_turn" {
		t.Fatalf("stop = %q", res.StopReason)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.config["model"] != "gemini-4-neon" || f.sysApp != "be brief" {
		t.Fatalf("config=%v sysAppend=%q", f.config, f.sysApp)
	}
}

func (u Usage) Thinking() int { return u.Reasoning }

func TestClientPromptCancel(t *testing.T) {
	done := make(chan struct{})
	f := newFakeACP(t, func(srv *fakeACP, id json.RawMessage, sid, text string) {
		select {
		case <-srv.canceled:
			srv.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "cancelled"}})
		case <-time.After(3 * time.Second):
		}
		close(done)
	})
	ctx := context.Background()
	init, _, err := f.client.Initialize(ctx)
	if err != nil || init == nil {
		t.Fatalf("initialize: %v", err)
	}
	sess, err := f.client.NewSession(ctx, "/tmp", "", false)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	pctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	res, err := f.client.Prompt(pctx, sess.SessionID, "slow", nil)
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("err = %v", err)
	}
	_ = res
	<-done
}

func TestReadWorkspaceFileConfined(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("one\ntwo\nthree"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	_ = os.Symlink(outside, link)
	line, limit := 2, 1
	got, err := readWorkspaceFile(dir, filepath.Join(sub, "a.txt"), &line, &limit)
	if err != nil || got != "two" {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := readWorkspaceFile(dir, "../escape", nil, nil); err == nil {
		t.Fatal("expected traversal rejection")
	}
	if _, err := readWorkspaceFile(dir, link, nil, nil); err == nil {
		t.Fatal("expected symlink escape rejection")
	}
	if got, err := readWorkspaceFile(dir, "sub/a.txt", nil, nil); err != nil || got != "one\ntwo\nthree" {
		t.Fatalf("relative got %q err %v", got, err)
	}
}

func TestBuildPrompt(t *testing.T) {
	msgs := []llm.WorkerMessage{{Role: llm.RoleUser, Text: "hi"}}
	if got := buildPrompt(msgs, "sys", true); got != "hi" {
		t.Fatalf("single appended = %q", got)
	}
	if got := buildPrompt(msgs, "sys", false); !strings.Contains(got, "System instructions:\nsys") || !strings.Contains(got, "hi") {
		t.Fatalf("single prepended = %q", got)
	}
	hist := []llm.WorkerMessage{{Role: llm.RoleUser, Text: "one"}, {Role: llm.RoleAssistant, Text: "two"}, {Role: llm.RoleUser, Text: "three"}}
	if got := buildPrompt(hist, "", true); !strings.Contains(got, "Conversation so far:") || !strings.Contains(got, "User: one") || !strings.Contains(got, "Assistant: two") || !strings.Contains(got, "Current user message:\nthree") {
		t.Fatalf("history = %q", got)
	}
}
