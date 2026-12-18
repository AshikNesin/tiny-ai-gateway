package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
)

// Tests for what an app developer sees through an SDK: names, headers and
// error bodies.

// anthropicProvider adds a provider named "anthropic" in front of the mock,
// so bare Claude-style names resolve on /v1/messages.
const anthropicProvider = `
  - {name: anthropic, kind: anthropic, base_url: "%[1]s", allow_private: true, keys: ["value:sk-a"]}`

func (g *gw) do(t *testing.T, method, path, key, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, g.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func (g *gw) newKey(t *testing.T, in auth.CreateRequest) string {
	t.Helper()
	full, _, err := auth.Create(g.db, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	g.st.ReloadKeys()
	return full
}

func modelIDs(t *testing.T, body string) map[string]bool {
	t.Helper()
	var out struct {
		Data []struct{ ID string } `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	ids := map[string]bool{}
	for _, d := range out.Data {
		ids[d.ID] = true
	}
	return ids
}

func TestModelsListsProviderModelsAndAllowlist(t *testing.T) {
	g := newGateway(t)
	// The mock's own list has "mock"; it is in no pricing catalog.
	_, b := g.do(t, "GET", "/v1/models", g.key, "")
	if ids := modelIDs(t, b); !ids["oai/mock"] || !ids["ant/mock"] || !ids["fast"] {
		t.Fatalf("unrestricted: %s", b)
	}
	k := g.newKey(t, auth.CreateRequest{Name: "r", Models: []string{"fast", "oai/mock_tokens1", "some-bare-model"}})
	_, b = g.do(t, "GET", "/v1/models", k, "")
	ids := modelIDs(t, b)
	for _, want := range []string{"fast", "oai/mock_tokens1", "some-bare-model"} {
		if !ids[want] {
			t.Errorf("restricted key does not see its own %s: %s", want, b)
		}
	}
	// textonly is oai/mock_tokens1 under another name, so it is allowed too.
	if ids["oai/mock"] || ids["resilient"] || !ids["textonly"] || len(ids) != 4 {
		t.Errorf("restricted key sees more than its allowlist: %s", b)
	}
	k = g.newKey(t, auth.CreateRequest{Name: "w", Models: []string{"oai/*"}})
	_, b = g.do(t, "GET", "/v1/models", k, "")
	if ids := modelIDs(t, b); !ids["oai/mock"] || ids["ant/mock"] || !ids["fast"] {
		t.Errorf("wildcard key: %s", b)
	}
}

func TestModelListIsCached(t *testing.T) {
	g := newGateway(t)
	p := g.st.Load().Providers["oai"]
	if ids := g.s.listedModels(t.Context(), p); len(ids) != 1 {
		t.Fatalf("first: %v", ids)
	}
	l := g.s.models.m[p.Name+" "+p.BaseURL]
	if l == nil || !l.ok || !l.fresh(time.Now()) {
		t.Fatalf("not cached: %+v", l)
	}
	// A provider that cannot answer is remembered as failed, not retried
	// on every listing.
	bad := *p
	bad.BaseURL = "http://127.0.0.1:1"
	if ids := g.s.listedModels(t.Context(), &bad); ids != nil {
		t.Fatalf("unreachable provider listed %v", ids)
	}
	if l := g.s.models.m[bad.Name+" "+bad.BaseURL]; l == nil || l.ok {
		t.Fatalf("failure not cached: %+v", l)
	}
}

// An alias and its provider/upstream name are the same model to an
// allowlist, on every route.
func TestAllowlistNamesAreEquivalent(t *testing.T) {
	g := newGateway(t, anthropicProvider)
	k := g.newKey(t, auth.CreateRequest{Name: "a", Models: []string{"fast", "mock_tokens2"}})
	for _, tc := range []struct{ path, body string }{
		{"/v1/chat/completions", chatBody("fast", false)},
		{"/v1/chat/completions", chatBody("oai/mock_tokens5", false)}, // fast's upstream
		{"/oai/v1/chat/completions", chatBody("mock_tokens5", false)},
		// A bare Anthropic name allowed bare works on both Anthropic doors.
		{"/v1/messages", `{"model":"mock_tokens2","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`},
		{"/anthropic/v1/messages", `{"model":"mock_tokens2","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		if resp, b := g.do(t, "POST", tc.path, k, tc.body); resp.StatusCode != 200 {
			t.Errorf("%s %s: %d %s", tc.path, tc.body, resp.StatusCode, b)
		}
	}
	resp, b := g.do(t, "POST", "/v1/chat/completions", k, chatBody("claude", false))
	if resp.StatusCode != 403 || !strings.Contains(b, "it may use: fast, mock_tokens2") ||
		resp.Header.Get("X-Should-Retry") != "false" {
		t.Fatalf("refusal: %d %v %s", resp.StatusCode, resp.Header, b)
	}
}

func TestBudgetRefusalIsFinal(t *testing.T) {
	g := newGateway(t)
	budget := 5.0
	k := g.newKey(t, auth.CreateRequest{Name: "b", BudgetUSDMonth: &budget})
	id, _, _ := auth.Parse(k)
	g.s.lim.Get(id).Spend.Store(limits.USDToNano(6))
	resp, b := g.do(t, "POST", "/v1/chat/completions", k, chatBody("fast", false))
	y, m, _ := time.Now().UTC().Date()
	reset := time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	if resp.StatusCode != 429 || resp.Header.Get("X-Should-Retry") != "false" ||
		!strings.Contains(b, "monthly budget $5.00 used up; resets "+reset) || !strings.Contains(b, `"type":"insufficient_quota"`) {
		t.Fatalf("%d %v %s", resp.StatusCode, resp.Header, b)
	}
	req, _ := http.NewRequest("POST", g.url+"/v1/messages", strings.NewReader(
		`{"model":"fast","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", k)
	resp, _ = http.DefaultClient.Do(req)
	var e struct {
		Error     struct{ Type string } `json:"error"`
		RequestID string                `json:"request_id"`
	}
	json.NewDecoder(resp.Body).Decode(&e)
	resp.Body.Close()
	if e.Error.Type != "billing_error" || e.RequestID == "" || e.RequestID != resp.Header.Get("Request-Id") {
		t.Fatalf("anthropic: %+v %v", e, resp.Header)
	}
}

func TestPausedNamesTheCause(t *testing.T) {
	g := newGateway(t)
	g.do(t, "POST", "/v1/chat/completions", g.key, chatBody("oai/mock_fail401", false))
	resp, b := g.do(t, "POST", "/v1/chat/completions", g.key, chatBody("oai/mock_fail401", false))
	if resp.StatusCode != 503 || !strings.Contains(b, "provider oai") || !strings.Contains(b, "last error from oai: ") ||
		resp.Header.Get("Retry-After") == "" || resp.Header.Get("X-Gateway-Provider") != "oai" {
		t.Fatalf("%d %v %s", resp.StatusCode, resp.Header, b)
	}
}

func TestMissingV1(t *testing.T) {
	g := newGateway(t)
	for _, tc := range []struct{ method, path, want string }{
		{"POST", "/chat/completions", `"type":"not_found_error"`},
		{"GET", "/models", `"type":"not_found_error"`},
		{"POST", "/messages", `"type":"error"`}, // Anthropic's shape
	} {
		resp, b := g.do(t, tc.method, tc.path, g.key, "{}")
		if resp.StatusCode != 404 || !strings.Contains(b, "did you mean /v1"+tc.path) || !strings.Contains(b, tc.want) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, resp.StatusCode, b)
		}
	}
	// Other Messages endpoints point to the Anthropic passthrough, in
	// Anthropic's shape.
	resp, b := g.do(t, "POST", "/v1/messages/batches", g.key, "{}")
	if resp.StatusCode != 404 || !strings.Contains(b, "/anthropic/v1/messages/batches") || !strings.Contains(b, `"type":"error"`) {
		t.Errorf("batches: %d %s", resp.StatusCode, b)
	}
	// A base URL that already ends in /v1, given to an SDK that adds /v1
	// itself, doubles it: say so instead of pointing at another prefix.
	for _, path := range []string{"/v1/v1/messages", "/anthropic/v1/v1/messages", "/v1/v1/chat/completions"} {
		resp, b := g.do(t, "POST", path, g.key, "{}")
		if resp.StatusCode != 404 || !strings.Contains(b, "remove /v1 from the end of your base URL") {
			t.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
	}
}

// A built-in provider turned off on the admin page gets no traffic: not on
// passthrough (no other provider of its kind stands in) and not on /v1.
func TestTurnedOffProviderSaysSo(t *testing.T) {
	g := newGateway(t)
	_, info, _ := g.st.Current()
	if _, err := g.st.Change(info.Version, func(f *config.File) error {
		f.Passthrough, f.DisabledProviders = nil, []string{"openai"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, body string }{
		{"/openai/v1/chat/completions", chatBody("mock_tokens2", false)},
		{"/v1/chat/completions", chatBody("openai/gpt-5", false)},
	} {
		resp := g.post(t, tc.path, g.key, tc.body)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 503 || !strings.Contains(string(b), "openai is turned off on the admin page") {
			t.Errorf("%s: %d %s", tc.path, resp.StatusCode, b)
		}
	}
	if g.mock.LastAuth() != "" {
		t.Fatalf("the mock was called with %q", g.mock.LastAuth())
	}
}

func TestCountTokens(t *testing.T) {
	var gotModel, gotKey string
	ant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		json.NewDecoder(r.Body).Decode(&in)
		gotModel, gotKey = in.Model, r.Header.Get("x-api-key")
		if r.URL.Path != "/v1/messages/count_tokens" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"input_tokens":42}`)
	}))
	t.Cleanup(ant.Close)
	g := newGateway(t, `
  - {name: anthropic, kind: anthropic, base_url: "`+ant.URL+`", allow_private: true, keys: ["value:sk-real"]}`)
	body := `{"model":"%s","messages":[{"role":"user","content":"hello there"}]}`
	resp, b := g.do(t, "POST", "/v1/messages/count_tokens", g.key, strings.Replace(body, "%s", "claude-x", 1))
	if resp.StatusCode != 200 || b != `{"input_tokens":42}` || gotModel != "claude-x" || gotKey != "sk-real" {
		t.Fatalf("anthropic: %d %s (model %q key %q)", resp.StatusCode, b, gotModel, gotKey)
	}
	resp, b = g.do(t, "POST", "/v1/messages/count_tokens", g.key, strings.Replace(body, "%s", "fast", 1))
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	json.Unmarshal([]byte(b), &out)
	if resp.StatusCode != 200 || out.InputTokens == 0 {
		t.Fatalf("estimate: %d %s", resp.StatusCode, b)
	}
	if resp, b := g.do(t, "POST", "/v1/messages/count_tokens", "", "{}"); resp.StatusCode != 401 || !strings.Contains(b, `"type":"error"`) {
		t.Fatalf("no key: %d %s", resp.StatusCode, b)
	}
}

func TestRequestIDsAndProviderHeader(t *testing.T) {
	g := newGateway(t)
	for path, model := range map[string]string{"/v1/chat/completions": "oai/mock_fail400", "/oai/v1/chat/completions": "mock_fail400"} {
		resp, _ := g.do(t, "POST", path, g.key, chatBody(model, false))
		id := resp.Header.Get("X-Gateway-Request-Id")
		if id == "" || resp.Header.Get("X-Request-Id") != id || resp.Header.Get("Request-Id") != id {
			t.Errorf("%s: ids %v", path, resp.Header)
		}
		if resp.StatusCode != 400 || resp.Header.Get("X-Gateway-Provider") != "oai" {
			t.Errorf("%s: %d provider %q", path, resp.StatusCode, resp.Header.Get("X-Gateway-Provider"))
		}
	}
}

func TestOpenAIErrorShape(t *testing.T) {
	g := newGateway(t)
	_, b := g.do(t, "POST", "/v1/chat/completions", g.key, chatBody("nope", false))
	var e struct {
		Error struct {
			Type string
			Code *string
		}
	}
	if err := json.Unmarshal([]byte(b), &e); err != nil || e.Error.Type != "not_found_error" ||
		e.Error.Code == nil || *e.Error.Code != "model_not_found" {
		t.Fatalf("%v %s", err, b)
	}
	_, b = g.do(t, "POST", "/v1/chat/completions", "", chatBody("fast", false))
	if err := json.Unmarshal([]byte(b), &e); err != nil || e.Error.Type != "authentication_error" || e.Error.Code != nil {
		t.Fatalf("%v %s", err, b)
	}
}

// The response names the model the client asked for, whether the gateway
// translated it or forwarded the provider's own bytes.
func TestResponseModelIsTheRequestedName(t *testing.T) {
	g := newGateway(t)
	_, b := g.do(t, "POST", "/v1/chat/completions", g.key, chatBody("fast", false)) // forwarded
	if !strings.Contains(b, `"model":"fast"`) {
		t.Errorf("chat: %s", b)
	}
	_, b = g.do(t, "POST", "/v1/chat/completions", g.key, chatBody("claude", false)) // translated
	if !strings.Contains(b, `"model":"claude"`) {
		t.Errorf("chat translated: %s", b)
	}
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("fast", true))
	for _, d := range sseData(t, resp.Body) {
		if d != "[DONE]" && !strings.Contains(d, `"model":"fast"`) {
			t.Errorf("chunk: %s", d)
		}
	}
	for _, model := range []string{"claude", "fast"} { // forwarded, translated
		resp := g.postMessages(t, `{"model":"`+model+`","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		evs := readMessagesStream(t, resp.Body)
		msg := evs[0].data["message"].(map[string]any)
		if msg["model"] != model {
			t.Errorf("%s: message_start model %v", model, msg["model"])
		}
		if model == "fast" && msg["usage"].(map[string]any)["input_tokens"].(float64) == 0 {
			t.Errorf("no input estimate in message_start: %v", msg)
		}
	}
}

func TestStreamCutSaysSo(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("oai/mock_tokens5_trunc2", true))
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "provider closed the connection mid-stream") || strings.Contains(string(b), "EOF") {
		t.Fatalf("%s", b)
	}
}

func TestMetricRouteIsBounded(t *testing.T) {
	g := newGateway(t)
	snap := g.st.Load()
	for route, want := range map[string]string{"fast": "fast", "resilient": "resilient", "oai/anything-a-client-sent": "oai", "zzz": "other"} {
		c := &call{snap: snap}
		c.row.Route = route
		if p, _, ok := strings.Cut(route, "/"); ok {
			c.row.Provider = p
		}
		if got := c.metricRoute(); got != want {
			t.Errorf("%s: %s, want %s", route, got, want)
		}
	}
}

func TestClientErrorsSpeakTheClientsTerms(t *testing.T) {
	g := newGateway(t)
	_, b := g.do(t, "POST", "/v1/chat/completions", g.key[:len(g.key)-4], chatBody("fast", false))
	if !strings.Contains(b, "looks truncated") {
		t.Errorf("short key: %s", b)
	}
	_, b = g.do(t, "POST", "/v1/chat/completions", g.key, `{"model":"fast","messages":"hi"}`)
	if !strings.Contains(b, "messages must be an array, not string") || strings.Contains(b, "oaRequest") {
		t.Errorf("type error: %s", b)
	}
	maxBody := int64(1 << 10)
	k := g.newKey(t, auth.CreateRequest{Name: "s", MaxBodyBytes: &maxBody})
	resp, b := g.do(t, "POST", "/v1/chat/completions", k, chatBody(strings.Repeat("x", 2000), false))
	if resp.StatusCode != 413 || !strings.Contains(b, "the limit for this key is 1 KiB") {
		t.Errorf("413: %d %s", resp.StatusCode, b)
	}
}

// GET /v1/models describes each name from its route and the pricing
// catalog, so clients such as pi can fill in a model picker (ADR-0041).
func TestModelsCarryFacts(t *testing.T) {
	g := newGateway(t)
	tb, err := pricing.Parse([]byte(`{
	  "oai": {"models": {
	    "mock_tokens5":  {"cost": {"input": 9, "output": 9, "cache_read": 0.5}, "limit": {"context": 200000, "output": 64000},
	                      "reasoning": true, "modalities": {"input": ["text", "image"]}},
	    "mock_fail503":  {"cost": {"input": 1, "output": 1}, "limit": {"context": 100000, "output": 8000}, "reasoning": true},
	    "mock_tokens1":  {"cost": {"input": 1, "output": 1}, "modalities": {"input": ["text", "image"]}}
	  }},
	  "ant": {"models": {"mock_tokens4": {"cost": {"input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75},
	                     "limit": {"context": 1000000, "output": 128000}, "reasoning": true}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	g.s.prices = pricing.NewCatalog()
	g.s.prices.Set(tb)
	_, b := g.do(t, "GET", "/v1/models", g.key, "")
	var out struct {
		Data []struct {
			ID string `json:"id"`
			facts
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(b), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]facts{}
	for _, d := range out.Data {
		got[d.ID] = d.facts
	}
	yes, no := true, false
	want := map[string]facts{
		// The configured price wins; the cache prices it left out come
		// from the catalog (whose cache write defaults to its input price).
		"fast": {Format: "openai", Upstream: "oai/mock_tokens5", ContextLength: 200000, MaxOutputTokens: 64000,
			Reasoning: &yes, InputModalities: []string{"text", "image"}, Pricing: &factsPrice{1, 2, 0.5, 9}},
		"claude": {Format: "anthropic", Upstream: "ant/mock_tokens4", ContextLength: 1000000, MaxOutputTokens: 128000,
			Reasoning: &yes, InputModalities: []string{"text"}, Pricing: &factsPrice{3, 15, 0.3, 3.75}},
		// A route takes the smallest limits of every model it may use,
		// and images only if all of them read images.
		"resilient": {Format: "openai", Upstream: "oai/mock_fail503", ContextLength: 100000, MaxOutputTokens: 8000,
			Reasoning: &yes, InputModalities: []string{"text"}, Pricing: &factsPrice{1, 1, 1, 1}},
		// The configuration said no images, so there are none.
		"textonly": {Format: "openai", Upstream: "oai/mock_tokens1", Reasoning: &no, InputModalities: []string{"text"},
			Pricing: &factsPrice{1, 1, 1, 1}},
		// Not in the catalog: only where it goes is known.
		"oai/mock": {Format: "openai", Upstream: "oai/mock"},
		"ant/mock": {Format: "anthropic", Upstream: "ant/mock"},
	}
	for id, w := range want {
		if !reflect.DeepEqual(got[id], w) {
			gj, _ := json.Marshal(got[id])
			wj, _ := json.Marshal(w)
			t.Errorf("%s:\n got %s\nwant %s", id, gj, wj)
		}
	}
}
