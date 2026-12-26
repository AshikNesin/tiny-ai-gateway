package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

type testGateway struct {
	t           *testing.T
	srv         *httptest.Server
	mu          sync.Mutex
	reg         map[string]any
	events      []llm.WorkerEvent
	heartbeats  int
	jobEventsCh chan llm.WorkerEvent
	controlErrs chan error
}

func newTestGateway(t *testing.T, job llm.WorkerJob) *testGateway {
	t.Helper()
	g := &testGateway{t: t, heartbeats: 0, jobEventsCh: make(chan llm.WorkerEvent, 32), controlErrs: make(chan error, 4)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /backstage/workers/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tgww_test" {
			t.Errorf("register auth = %q", r.Header.Get("Authorization"))
		}
		var reg map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reg)
		g.mu.Lock()
		g.reg = reg
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"worker_id": "w_test", "heartbeat_seconds": 1,
			"control_path": "/backstage/workers/w_test/control",
			"events_path":  "/backstage/workers/w_test/jobs/{job_id}/events",
		})
	})
	mux.HandleFunc("GET /backstage/workers/w_test/control", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tgww_test" {
			t.Errorf("control auth = %q", r.Header.Get("Authorization"))
		}
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, ": connected\n\n")
		_ = rc.Flush()
		cmd := map[string]any{"type": "job", "job_id": "j_test", "model": job.Model, "messages": job.Messages, "system": job.System, "reasoning_effort": job.ReasoningEffort}
		if job.MaxTokens > 0 {
			cmd["max_tokens"] = job.MaxTokens
		}
		b, _ := json.Marshal(cmd)
		_, _ = io.WriteString(w, "event: job\ndata: "+string(b)+"\n\n")
		_ = rc.Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /backstage/workers/w_test/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tgww_test" {
			t.Errorf("heartbeat auth = %q", r.Header.Get("Authorization"))
		}
		g.mu.Lock()
		g.heartbeats++
		g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("POST /backstage/workers/w_test/jobs/j_test/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tgww_test" {
			t.Errorf("upload auth = %q", r.Header.Get("Authorization"))
		}
		dec := json.NewDecoder(r.Body)
		for {
			var ev llm.WorkerEvent
			err := dec.Decode(&ev)
			if err == io.EOF {
				break
			}
			if err == io.ErrUnexpectedEOF {
				// The test cancels the runner as soon as it sees the finish
				// event, which can close the upload mid-chunk.
				break
			}
			if err != nil {
				g.controlErrs <- err
				break
			}
			g.mu.Lock()
			g.events = append(g.events, ev)
			g.mu.Unlock()
			g.jobEventsCh <- ev
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func TestRunnerRunsJobEndToEnd(t *testing.T) {
	fake := newFakeACP(t, func(srv *fakeACP, id json.RawMessage, sid, text string) {
		srv.update(sid, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "hmm"}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "hello"}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": " world"}}, nil)
		srv.update(sid, map[string]any{"sessionUpdate": "session_info_update"}, map[string]any{
			"antigravity": map[string]any{"turnUsage": map[string]any{"inputTokens": 7, "outputTokens": 3}},
		})
		srv.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"stopReason": "end_turn",
			"_meta":      map[string]any{"antigravity": map[string]any{"turnUsage": map[string]any{"inputTokens": 7, "outputTokens": 3, "thinkingTokens": 2}}},
		}})
	})
	job := llm.WorkerJob{
		Model:           "gemini-4-neon-high",
		Messages:        []llm.WorkerMessage{{Role: llm.RoleUser, Text: "say hello"}},
		System:          "be concise",
		ReasoningEffort: "low",
	}
	gw := newTestGateway(t, job)
	cfg := DefaultConfig()
	cfg.GatewayURL = gw.srv.URL
	cfg.Token = "tgww_test"
	cfg.Name = "test-worker"
	cfg.Workspace = t.TempDir()
	cfg.Mode = "plan"
	cfg.Version = "test"
	r := NewRunner(cfg, log.New(io.Discard, "", 0))
	r.start = func(ctx context.Context) (*Client, error) { return fake.client, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	var got []llm.WorkerEvent
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev := <-gw.jobEventsCh:
			got = append(got, ev)
			if ev.Type == "finish" || ev.Type == "error" {
				goto finished
			}
		case <-timeout:
			t.Fatalf("timed out waiting for job events, got %+v", got)
		}
	}
finished:
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runner: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not stop")
	}
	var text, reasoning strings.Builder
	finish := ""
	for _, ev := range got {
		switch ev.Type {
		case "start":
		case "delta":
			text.WriteString(ev.Text)
		case "reasoning_delta":
			reasoning.WriteString(ev.Text)
		case "usage":
		case "finish":
			finish = ev.Reason
		case "error":
			t.Fatalf("worker error: %+v", ev)
		}
	}
	if text.String() != "hello world" || reasoning.String() != "hmm" || finish != "stop" {
		t.Fatalf("text=%q reasoning=%q finish=%q events=%+v", text.String(), reasoning.String(), finish, got)
	}
	var lastUsage *llm.WorkerUsage
	for _, ev := range got {
		if ev.Type == "usage" {
			lastUsage = ev.Usage
		}
	}
	if lastUsage == nil || lastUsage.Input != 7 || lastUsage.Output != 3 || lastUsage.Reasoning != 2 {
		t.Fatalf("last usage = %+v", lastUsage)
	}
	fake.mu.Lock()
	if fake.config["model"] != "gemini-4-neon" || fake.config["thought_level"] != "low" || fake.config["mode"] != "plan" {
		t.Errorf("config = %+v", fake.config)
	}
	if fake.sysApp != "be concise" {
		t.Errorf("sysAppend = %q", fake.sysApp)
	}
	if len(fake.prompts) == 0 || fake.prompts[len(fake.prompts)-1] != "say hello" {
		t.Errorf("prompts = %+v", fake.prompts)
	}
	fake.mu.Unlock()
	gw.mu.Lock()
	if gw.reg["name"] != "test-worker" || gw.reg["tier"] != "Test Plan" {
		t.Errorf("registration = %+v", gw.reg)
	}
	gw.mu.Unlock()
	select {
	case err := <-gw.controlErrs:
		t.Fatalf("deadline: %v", err)
	default:
	}
}

func TestDefaultConfigRunsInDefaultMode(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Mode != "default" {
		t.Fatalf("DefaultConfig().Mode = %q, want default", cfg.Mode)
	}
	if cfg.AllowTools || cfg.Concurrency != 1 || cfg.JobTimeout != 10*time.Minute {
		t.Fatalf("DefaultConfig() = %+v", cfg)
	}
}

func TestRunnerValidationAndProbeErrors(t *testing.T) {
	ctx := context.Background()
	logger := log.New(io.Discard, "", 0)
	base := DefaultConfig()
	base.Version = "test"
	if err := NewRunner(base, logger).Run(ctx); err == nil || !strings.Contains(err.Error(), "gateway URL is required") {
		t.Fatalf("missing gateway error = %v", err)
	}
	base.GatewayURL = "http://127.0.0.1:1"
	base.Workspace = t.TempDir()
	if err := NewRunner(base, logger).Run(ctx); err == nil || !strings.Contains(err.Error(), "worker token is required") {
		t.Fatalf("missing token error = %v", err)
	}
	base.Token = "tgww_test"
	base.Workspace = filepath.Join(t.TempDir(), "missing")
	if err := NewRunner(base, logger).Run(ctx); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("missing workspace error = %v", err)
	}

	ws := t.TempDir()
	for _, tc := range []struct {
		name   string
		models []string
		mode   string
		want   string
	}{
		{"model allowlist", []string{"gemini-4-nope"}, "plan", `does not offer`},
		{"mode", nil, "accept-edits", `not one of the agent's modes`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeACP(t, nil)
			cfg := base
			cfg.Workspace = ws
			cfg.Models = tc.models
			cfg.Mode = tc.mode
			r := NewRunner(cfg, logger)
			r.start = func(context.Context) (*Client, error) { return fake.client, nil }
			err := r.Run(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSplitModelID(t *testing.T) {
	modelOpt := optionInfo{ID: "model", Has: true, Values: []string{"gemini-4-neon", "gemini-4-carbon"}}
	thoughtOpt := optionInfo{ID: "thought_level", Has: true, Values: []string{"low", "medium", "high"}}
	for _, tc := range []struct {
		id, base, level string
	}{
		{"gemini-4-neon", "gemini-4-neon", ""},
		{"gemini-4-neon-high", "gemini-4-neon", "high"},
		{"gemini-4-carbon-medium", "gemini-4-carbon", "medium"},
		{"gemini-4-unknown-low", "gemini-4-unknown-low", ""},
	} {
		base, level := splitModelID(tc.id, modelOpt, thoughtOpt)
		if base != tc.base || level != tc.level {
			t.Errorf("splitModelID(%q) = %q, %q; want %q, %q", tc.id, base, level, tc.base, tc.level)
		}
	}
}

func TestClassifyAgentError(t *testing.T) {
	for _, tc := range []struct {
		err  string
		want string
	}{
		{"context window exceeded", "context_length_exceeded"},
		{"too many requests", "rate_limited"},
		{"not authenticated: run login", "upstream_auth"},
		{"bad request: unknown model", "bad_request"},
		{"request cancelled", "client_canceled"},
		{"socket closed", "unavailable"},
	} {
		class, msg := classifyAgentError(errors.New(tc.err))
		if class != tc.want {
			t.Errorf("classifyAgentError(%q) = %q (%s), want %q", tc.err, class, msg, tc.want)
		}
		if class == "upstream_auth" && !strings.Contains(msg, "agy login") {
			t.Errorf("auth error message = %q, want agy login fix", msg)
		}
	}
}
