package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/mockllm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

type gw struct {
	url   string
	admin http.Handler
	mock  *mockllm.Server
	db    *store.DB
	key   string
	st    *State
	s     *Server
}

// config template: %[1]s is the mock's URL, %[2]s extra provider lines.
const testConfig = `
auto_providers: false
providers:
  - {name: oai, kind: openai_compatible, base_url: "%[1]s/v1", allow_private: true, keys: ["value:sk-oai"],
     timeouts: {headers: 2s, idle: 300ms, total: 10s}}
  - {name: ant, kind: anthropic, base_url: "%[1]s", allow_private: true, keys: ["value:sk-ant-1", "value:sk-ant-2"]}
  - {name: gem, kind: gemini, base_url: "%[1]s", allow_private: true, keys: ["value:gk"]}%[2]s
models:
  - {name: fast, provider: oai, upstream_model: mock_tokens5, price: {input_per_mtok: 1, output_per_mtok: 2}}
  - {name: claude, provider: ant, upstream_model: mock_tokens4}
  - {name: gemini, provider: gem, upstream_model: mock_tokens3}
  - {name: broken, provider: oai, upstream_model: mock_fail503}
  - {name: limited, provider: oai, upstream_model: mock_fail429_retryafter1}
  - {name: staller, provider: oai, upstream_model: mock_stall0_tokens5}
  - {name: latestall, provider: oai, upstream_model: mock_stall2_tokens5}
  - {name: tooly, provider: ant, upstream_model: mock_tool_tokens3}
  - {name: embed, provider: oai, upstream_model: mock-embed, caps: {embedding: true}}
  - {name: textonly, provider: oai, upstream_model: mock_tokens1, caps: {vision: false}}
routes:
  resilient:
    deployments: [{model: broken}]
    fallback: [fast]
  ratelimited:
    deployments: [{model: limited}]
    fallback: [claude]
# /openai/..., /anthropic/... and /gemini/... reach the mock's providers.
passthrough: {openai: oai, anthropic: ant, gemini: gem}
defaults:
  key_limits: {rpm: 1000}
`

// newGateway starts a gateway in front of a fresh mock. extraProviders
// are added to the providers list of testConfig.
func newGateway(t *testing.T, extraProviders ...string) *gw {
	t.Helper()
	return newGatewayWith(t, Options{}, extraProviders...)
}

// newGatewayWith is newGateway with options, such as a fake tailnet.
func newGatewayWith(t *testing.T, o Options, extraProviders ...string) *gw {
	t.Helper()
	mock := mockllm.New()
	ms := httptest.NewServer(mock)
	t.Cleanup(ms.Close)
	dir := t.TempDir()
	cfg := filepath.Join(dir, "gateway.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(strings.Replace(testConfig, "%[2]s", strings.Join(extraProviders, ""), 1), ms.URL)), 0o600)
	d, err := store.Open(filepath.Join(dir, "gw.db"))
	if err != nil {
		t.Fatal(err)
	}
	full, _, err := CreateKey(d, nil, KeyCreate{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	o.DB, o.ConfigFile, o.flushEvery = d, cfg, 5*time.Millisecond
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	t.Cleanup(func() { cancel(); <-ran })
	st := s.st
	h := s.Handler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &gw{url: srv.URL, admin: h, mock: mock, db: d, key: full, st: st, s: s}
}

func (g *gw) post(t *testing.T, path, key, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", g.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func chatBody(model string, stream bool) string {
	return fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hello"}]}`, model, stream)
}

// lastRow waits for the request log row of the most recent request.
func (g *gw) lastRow(t *testing.T) store.RequestRow {
	t.Helper()
	for range 200 {
		rows, _ := g.db.RecentRequests(1, store.RequestFilter{})
		if len(rows) == 1 {
			return rows[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no request row written")
	return store.RequestRow{}
}

func (g *gw) rows(t *testing.T, n int) []store.RequestRow {
	t.Helper()
	for range 200 {
		rows, _ := g.db.RecentRequests(n, store.RequestFilter{})
		if len(rows) >= n {
			return rows
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d rows", n)
	return nil
}

// sseData returns the data payloads of an SSE body.
func sseData(t *testing.T, r io.Reader) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			out = append(out, d)
		}
	}
	return out
}

func streamedText(t *testing.T, data []string) string {
	t.Helper()
	var s string
	for _, d := range data {
		if d == "[DONE]" {
			continue
		}
		var c struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(d), &c); err != nil {
			t.Fatalf("bad chunk %s", d)
		}
		for _, ch := range c.Choices {
			s += ch.Delta.Content
		}
	}
	return s
}

func TestUnifiedStreamEveryProvider(t *testing.T) {
	g := newGateway(t)
	keys := map[string]string{"fast": "Bearer sk-oai", "claude": "sk-ant-", "gemini": "gk"}
	for _, tc := range []struct{ model, want string }{{"fast", "tok0 tok1 tok2 tok3 tok4 "}, {"claude", "tok0 tok1 tok2 tok3 "}, {"gemini", "tok0 tok1 tok2 "}} {
		model, want := tc.model, tc.want
		resp := g.post(t, "/v1/chat/completions", g.key, `{"model":"`+model+`","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s", model, resp.StatusCode, b)
		}
		data := sseData(t, resp.Body)
		if got := streamedText(t, data); got != want {
			t.Errorf("%s: text %q, want %q", model, got, want)
		}
		if n := strings.Count(strings.Join(data, "\n"), `"finish_reason":"`); n != 1 {
			t.Errorf("%s: %d finish chunks, want 1", model, n)
		}
		if data[len(data)-1] != "[DONE]" || !strings.Contains(data[len(data)-2], `"usage"`) {
			t.Errorf("%s: stream end %v", model, data[len(data)-2:])
		}
		if !strings.HasPrefix(g.mock.LastAuth(), keys[model]) {
			t.Errorf("%s: provider saw credential %q", model, g.mock.LastAuth())
		}
	}
	rows := g.rows(t, 3)
	for _, r := range rows {
		if r.Status != 200 || r.OutputTokens == 0 || r.UsageEstimated {
			t.Errorf("row %+v", r)
		}
	}
}

func TestUnifiedNonStreamAndCost(t *testing.T) {
	g := newGateway(t)
	for _, model := range []string{"fast", "claude", "gemini"} {
		resp := g.post(t, "/v1/chat/completions", g.key, chatBody(model, false))
		var out struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != 200 || !strings.HasPrefix(out.Choices[0].Message.Content, "tok0") || out.Usage.CompletionTokens == 0 {
			t.Fatalf("%s: %d %+v", model, resp.StatusCode, out)
		}
	}
	rows := g.rows(t, 3)
	for _, r := range rows {
		if r.Route == "fast" && (r.CostUSD <= 0 || r.OutputTokens != 5) {
			t.Errorf("fast row %+v", r)
		}
	}
}

func TestToolCallsTranslated(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, `{"model":"tooly","stream":true,"messages":[{"role":"user","content":"x"}],
		"tools":[{"type":"function","function":{"name":"mock_tool","parameters":{"type":"object"}}}]}`)
	data := sseData(t, resp.Body)
	all := strings.Join(data, "\n")
	if !strings.Contains(all, `"name":"mock_tool"`) || !strings.Contains(all, `"finish_reason":"tool_calls"`) {
		t.Fatalf("tool stream:\n%s", all)
	}
	var args string
	for _, d := range data {
		var c struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		json.Unmarshal([]byte(d), &c)
		for _, ch := range c.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				args += tc.Function.Arguments
			}
		}
	}
	if !json.Valid([]byte(args)) {
		t.Fatalf("arguments %q are not JSON", args)
	}
}

func TestFallbackOn503And429(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("resilient", true))
	if resp.StatusCode != 200 || streamedText(t, sseData(t, resp.Body)) == "" {
		t.Fatalf("resilient: %d", resp.StatusCode)
	}
	r := g.lastRow(t)
	if r.Attempts < 2 || r.Provider != "oai" || r.Route != "fast" {
		t.Fatalf("row %+v", r)
	}
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("ratelimited", false))
	if resp.StatusCode != 200 || resp.Header.Get("X-Gateway-Provider") != "ant" {
		t.Fatalf("ratelimited: %d %s", resp.StatusCode, resp.Header.Get("X-Gateway-Provider"))
	}
	// The 429'd deployment is cooling down: the next call skips it.
	before := g.mock.Requests.Load()
	g.post(t, "/v1/chat/completions", g.key, chatBody("ratelimited", false))
	if n := g.mock.Requests.Load() - before; n != 1 {
		t.Fatalf("cooldown ignored: %d upstream calls", n)
	}
}

func TestUnsupportedCapabilityIs400(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, `{"model":"textonly","messages":[{"role":"user","content":[
		{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]}]}`)
	if resp.StatusCode != 400 {
		t.Fatalf("image to text-only model: %d", resp.StatusCode)
	}
}

func TestUpstreamErrorPassedToClient(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("broken", false))
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 503 || !strings.Contains(string(b), `"error"`) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestIdleTimeoutBeforeAndAfterCommit(t *testing.T) {
	g := newGateway(t)
	start := time.Now()
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("staller", true))
	io.ReadAll(resp.Body)
	if resp.StatusCode != 504 || time.Since(start) > 3*time.Second {
		t.Fatalf("stall before first token: %d after %v", resp.StatusCode, time.Since(start))
	}
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("latestall", true))
	data := sseData(t, resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(strings.Join(data, ""), `"error"`) {
		t.Fatalf("stall after commit: %d %v", resp.StatusCode, data)
	}
	for _, r := range g.rows(t, 2) {
		if r.Route == "latestall" && (!r.StreamTruncated || r.ErrorType != "timeout") {
			t.Fatalf("row %+v", r)
		}
	}
}

func TestAuthAndLimits(t *testing.T) {
	g := newGateway(t)
	if r := g.post(t, "/v1/chat/completions", "", chatBody("fast", false)); r.StatusCode != 401 {
		t.Fatalf("no key: %d", r.StatusCode)
	}
	if r := g.post(t, "/v1/chat/completions", g.key[:len(g.key)-2]+"zz", chatBody("fast", false)); r.StatusCode != 401 {
		t.Fatalf("bad key: %d", r.StatusCode)
	}
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("nope", false)); r.StatusCode != 404 {
		t.Fatalf("unknown model: %d", r.StatusCode)
	}
	rpm := int64(1)
	limited, _, _ := CreateKey(g.db, nil, KeyCreate{Name: "l", Models: []string{"fast"}, RPM: &rpm})
	g.st.ReloadKeys()
	if r := g.post(t, "/v1/chat/completions", limited, chatBody("claude", false)); r.StatusCode != 403 {
		t.Fatalf("model allowlist: %d", r.StatusCode)
	}
	if r := g.post(t, "/v1/chat/completions", limited, chatBody("fast", false)); r.StatusCode != 200 {
		t.Fatalf("first: %d", r.StatusCode)
	}
	r := g.post(t, "/v1/chat/completions", limited, chatBody("fast", false))
	if r.StatusCode != 429 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("rpm: %d", r.StatusCode)
	}
	big := `{"model":"fast","messages":[{"role":"user","content":"` + strings.Repeat("x", 26<<20) + `"}]}`
	if r := g.post(t, "/v1/chat/completions", g.key, big); r.StatusCode != 413 {
		t.Fatalf("body limit: %d", r.StatusCode)
	}
}

func TestPassthrough(t *testing.T) {
	g := newGateway(t)
	// Anthropic SDK style: x-api-key with our key; the provider sees its own key.
	req, _ := http.NewRequest("POST", g.url+"/anthropic/v1/messages", strings.NewReader(`{"model":"mock_tokens3","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", g.key)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "event: message_stop") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if a := g.mock.LastAuth(); a != "sk-ant-1" && a != "sk-ant-2" {
		t.Fatalf("provider saw %q", a)
	}
	if r := g.lastRow(t); r.Mode != "passthrough" || r.OutputTokens != 3 || r.InputTokens == 0 {
		t.Fatalf("row %+v", r)
	}

	// OpenAI SDK style: base URL .../openai/v1; usage is injected for streams.
	resp = g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_tokens2", true))
	data := sseData(t, resp.Body)
	if !strings.Contains(strings.Join(data, ""), `"usage"`) {
		t.Fatalf("usage not injected: %v", data)
	}
	// Gemini: key in the query string, model in the path.
	resp, _ = http.Post(g.url+"/gemini/v1beta/models/mock_tokens2:generateContent?key="+g.key, "application/json",
		strings.NewReader(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "usageMetadata") {
		t.Fatalf("gemini: %d %s", resp.StatusCode, b)
	}
	// A provider error comes back unchanged, in the provider's format.
	req, _ = http.NewRequest("POST", g.url+"/anthropic/v1/messages", strings.NewReader(`{"model":"mock_fail400","max_tokens":1,"messages":[]}`))
	req.Header.Set("x-api-key", g.key)
	resp, _ = http.DefaultClient.Do(req)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(b), `"type":"error"`) {
		t.Fatalf("error passthrough: %d %s", resp.StatusCode, b)
	}
}

func TestCloudflareStyle(t *testing.T) {
	g := newGateway(t)
	// provider/model in the unified API, with no model configured.
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("ant/mock_tokens2", true))
	if resp.StatusCode != 200 || streamedText(t, sseData(t, resp.Body)) != "tok0 tok1 " {
		t.Fatalf("dynamic model: %d", resp.StatusCode)
	}
	// Any provider by name as the first path segment.
	resp = g.post(t, "/oai/v1/chat/completions", g.key, chatBody("mock_tokens1", false))
	if resp.StatusCode != 200 || g.mock.LastAuth() != "Bearer sk-oai" {
		t.Fatalf("passthrough by name: %d %q", resp.StatusCode, g.mock.LastAuth())
	}
	if r := g.post(t, "/nope/v1/messages", g.key, "{}"); r.StatusCode != 404 {
		t.Fatalf("unknown provider: %d", r.StatusCode)
	}
	// A wildcard allowlist.
	k, _, _ := CreateKey(g.db, nil, KeyCreate{Name: "w", Models: []string{"ant/*"}})
	g.st.ReloadKeys()
	if r := g.post(t, "/v1/chat/completions", k, chatBody("ant/mock_tokens1", false)); r.StatusCode != 200 {
		t.Fatalf("wildcard allow: %d", r.StatusCode)
	}
	if r := g.post(t, "/v1/chat/completions", k, chatBody("oai/mock_tokens1", false)); r.StatusCode != 403 {
		t.Fatalf("wildcard deny: %d", r.StatusCode)
	}
}

func TestClientCancelStopsUpstream(t *testing.T) {
	g := newGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	// A slow stream (100 tokens at 20/s) through passthrough.
	req, _ := http.NewRequestWithContext(ctx, "POST", g.url+"/openai/v1/chat/completions",
		strings.NewReader(chatBody("mock_tokens100_tps20", true)))
	req.Header.Set("Authorization", "Bearer "+g.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 100)
	resp.Body.Read(buf)
	cancel()
	resp.Body.Close()
	r := g.lastRow(t)
	if !r.ClientCancelled || r.Status != 499 || r.TotalMs > 3000 {
		t.Fatalf("row %+v", r)
	}
}

func TestEmbeddingsAndModels(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/embeddings", g.key, `{"model":"embed","input":["a","b"]}`)
	var out struct {
		Data []any `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || len(out.Data) != 2 {
		t.Fatalf("embeddings %d %+v", resp.StatusCode, out)
	}
	req, _ := http.NewRequest("GET", g.url+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.key)
	mresp, _ := http.DefaultClient.Do(req)
	b, _ := io.ReadAll(mresp.Body)
	mresp.Body.Close()
	if !strings.Contains(string(b), `"resilient"`) || !strings.Contains(string(b), `"fast"`) {
		t.Fatalf("models: %s", b)
	}

	// provider/model names from the pricing catalog are listed too, for
	// enabled providers only.
	tb, err := pricing.Parse([]byte(`{"ant":{"models":{"claude-x":{"cost":{"input":1,"output":2}}}},
		"nope":{"models":{"m":{"cost":{"input":1,"output":2}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	g.s.prices.Set(tb)
	mresp, _ = http.DefaultClient.Do(req)
	b, _ = io.ReadAll(mresp.Body)
	mresp.Body.Close()
	if !strings.Contains(string(b), `"ant/claude-x"`) || strings.Contains(string(b), `"nope/m"`) {
		t.Fatalf("catalog models: %s", b)
	}
}

func TestAdminAPI(t *testing.T) {
	g := newGateway(t)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}
	w := call("POST", "/backstage/api/keys", `{"name":"from-admin","rpm":10}`)
	var created struct {
		Key    string `json:"key"`
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	json.Unmarshal(w.Body.Bytes(), &created)
	if w.Code != 201 || created.Key == "" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if r := g.post(t, "/v1/chat/completions", created.Key, chatBody("fast", false)); r.StatusCode != 200 {
		t.Fatalf("new key unusable: %d", r.StatusCode)
	}
	if w := call("DELETE", "/backstage/api/keys/"+created.Record.ID, ""); w.Code != 200 {
		t.Fatalf("revoke: %d", w.Code)
	}
	if r := g.post(t, "/v1/chat/completions", created.Key, chatBody("fast", false)); r.StatusCode != 401 {
		t.Fatalf("revoked key works: %d", r.StatusCode)
	}
	g.lastRow(t)
	for _, p := range []string{"/backstage/api/usage?since=1h", "/backstage/api/requests", "/backstage/api/config", "/backstage/metrics", "/backstage/", "/backstage/keys", "/backstage/debug/pprof/"} {
		if w := call("GET", p, ""); w.Code != 200 {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := call("GET", "/backstage/api/config", ""); strings.Contains(w.Body.String(), "sk-oai") {
		t.Fatal("provider key leaked in /api/config")
	}
	req := httptest.NewRequest("GET", "/backstage/api/keys", nil)
	req.RemoteAddr = "203.0.113.5:5000"
	rw := httptest.NewRecorder()
	g.admin.ServeHTTP(rw, req)
	if rw.Code != 403 {
		t.Fatalf("remote admin without token: %d", rw.Code)
	}
	// A reverse proxy on the same machine connects from loopback, but the
	// request is someone else's.
	req = httptest.NewRequest("GET", "/backstage/api/keys", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	rw = httptest.NewRecorder()
	g.admin.ServeHTTP(rw, req)
	if rw.Code != 403 {
		t.Fatalf("proxied admin without token: %d", rw.Code)
	}
}

// One port serves both sides (ADR-0026): /backstage redirects to the page, and
// "admin" never reaches the passthrough as a provider name.
func TestAdminPrefix(t *testing.T) {
	g := newGateway(t)
	for path, want := range map[string]string{"/": "/backstage/", "/backstage": "/backstage/"} {
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code/100 != 3 || w.Header().Get("Location") != want {
			t.Errorf("%s: %d -> %q", path, w.Code, w.Header().Get("Location"))
		}
	}
	// The data routes still answer at the root.
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatalf("health: %d", w.Code)
	}
	// Without the prefix, /api is just an unknown provider, not the admin API.
	w = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/keys", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost"
	g.admin.ServeHTTP(w, req)
	if w.Code == 200 {
		t.Fatalf("/api/keys answered at the root: %s", w.Body)
	}
}

// A passthrough target has no model. A provider failure that is not the
// client's fault, and the pause that follows it, must still be answered:
// both once read the provider's name through the model and crashed.
func TestPassthroughUpstreamFailure(t *testing.T) {
	g := newGateway(t)
	// A 503 is retried, then comes back as the provider sent it.
	resp := g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_fail503", false))
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 503 {
		t.Fatalf("503 passthrough: %d %s", resp.StatusCode, b)
	}
	// A 429 pauses the provider's key; the next request is told so.
	resp = g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_fail429_retryafter1", false))
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 429 {
		t.Fatalf("429 passthrough: %d", resp.StatusCode)
	}
	resp = g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_tokens1", false))
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 503 || !strings.Contains(string(b), "provider oai") || !strings.Contains(string(b), "paused") {
		t.Fatalf("paused passthrough: %d %s", resp.StatusCode, b)
	}
}
