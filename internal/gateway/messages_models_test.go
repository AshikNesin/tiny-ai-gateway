package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// mixProvider is an OpenAI-compatible provider that serves its Claude
// models only on /v1/messages, like a hosted gateway (ADR-0055).
const mixProvider = `
  - {name: mix, kind: openai_compatible, base_url: "%[1]s/v1", allow_private: true, keys: ["value:sk-mix"],
     quirks: {messages_models: ["claude-*", "sonnet_tokens2"]}}`

func TestMessagesModelsOnOpenAIProvider(t *testing.T) {
	g := newGateway(t, mixProvider)

	// /v1/messages: the body is forwarded as it is (a PDF block included)
	// to the provider's /v1/messages, with the provider's own bearer key.
	body := `{"model":"mix/claude-x_tokens2","max_tokens":50,"messages":[{"role":"user","content":[
		{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}},
		{"type":"text","text":"say ok"}]}]}`
	resp := g.postMessages(t, body, nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"id":"msg_mock"`) {
		t.Fatalf("messages: %d %s", resp.StatusCode, b)
	}
	var sent map[string]any
	json.Unmarshal(g.mock.LastBody(), &sent)
	if sent["model"] != "claude-x_tokens2" || !strings.Contains(string(g.mock.LastBody()), `"application/pdf"`) {
		t.Errorf("upstream body %s", g.mock.LastBody())
	}
	if h := g.mock.LastHeader("Authorization"); h != "Bearer sk-mix" {
		t.Errorf("Authorization %q, want the provider's bearer key", h)
	}
	if h := g.mock.LastHeader("x-api-key"); h != "" {
		t.Errorf("x-api-key %q was sent to an OpenAI-compatible provider", h)
	}
	if resp.Header.Get("X-Gateway-Dropped-Params") != "" {
		t.Errorf("nothing is dropped when forwarding: %q", resp.Header.Get("X-Gateway-Dropped-Params"))
	}
	if row := g.lastRow(t); row.Provider != "mix" || row.UpstreamModel != "claude-x_tokens2" {
		t.Errorf("logged %s/%s", row.Provider, row.UpstreamModel)
	}

	// /v1/chat/completions: translated to Messages and back.
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("mix/sonnet_tokens2", false))
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"chat.completion"`) {
		t.Fatalf("chat: %d %s", resp.StatusCode, b)
	}
	if !strings.Contains(string(g.mock.LastBody()), `"max_tokens"`) { // only a Messages body must have it
		t.Errorf("upstream body is not a Messages request: %s", g.mock.LastBody())
	}

	// The provider's other models still go to /chat/completions.
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("mix/mock_tokens2", false))
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.Contains(string(g.mock.LastBody()), `"max_tokens"`) {
		t.Fatalf("openai model: %d %s (upstream body %s)", resp.StatusCode, b, g.mock.LastBody())
	}

	// GET /v1/models lists the entries that are names, as Anthropic-format.
	req, _ := http.NewRequest("GET", g.url+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.key)
	mresp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer mresp.Body.Close()
	var list struct {
		Data []struct{ ID, Format string }
	}
	json.NewDecoder(mresp.Body).Decode(&list)
	formats := map[string]string{}
	for _, m := range list.Data {
		formats[m.ID] = m.Format
	}
	if formats["mix/sonnet_tokens2"] != "anthropic" || formats["mix/mock"] != "openai" {
		t.Errorf("listed formats: %v", formats)
	}
	if _, ok := formats["mix/claude-*"]; ok {
		t.Error("a prefix entry was listed as a model")
	}
}

func TestMessagesModelsValidation(t *testing.T) {
	prov := func(kind string, models ...string) *File {
		return &File{Providers: []ProviderFile{{Name: "p", Kind: kind, BaseURL: "https://example.com/v1",
			Quirks: QuirksFile{MessagesModels: models}}}}
	}
	if _, err := buildSnapshot(prov(llm.KindOpenAI, "claude-*", "sonnet"), nil, nil); err != nil {
		t.Errorf("valid entries: %v", err)
	}
	for _, f := range []*File{prov(llm.KindAnthropic, "claude-*"), prov(llm.KindOpenAI, "*-sonnet"), prov(llm.KindOpenAI, "")} {
		if _, err := buildSnapshot(f, nil, nil); err == nil || !strings.Contains(err.Error(), "messages_models") {
			t.Errorf("%+v: err = %v", f.Providers[0], err)
		}
	}
}

func TestModelTargetForMessagesModels(t *testing.T) {
	p := &Provider{Kind: llm.KindOpenAI, BaseURL: "https://llm.example/v1", MessagesModels: []string{"claude-*"}}
	if got := (&Model{Provider: p, Upstream: "claude-a"}).target().BaseURL; got != "https://llm.example" {
		t.Errorf("Anthropic-format base %q", got)
	}
	if got := (&Model{Provider: p, Upstream: "gpt-a"}).target().BaseURL; got != "https://llm.example/v1" {
		t.Errorf("OpenAI-format base %q", got)
	}
}

// count_tokens for a Messages model on an OpenAI-compatible provider is
// forwarded to the provider with its bearer key; a provider without the
// endpoint gets the estimate.
func TestCountTokensForMessagesModels(t *testing.T) {
	var gotPath, gotAuth, gotKey string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		json.NewDecoder(r.Body).Decode(&in)
		gotPath, gotAuth, gotKey = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("x-api-key")
		if in.Model == "claude-nocount" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"input_tokens":42}`)
	}))
	t.Cleanup(up.Close)
	g := newGateway(t, `
  - {name: mix, kind: openai_compatible, base_url: "`+up.URL+`/v1", allow_private: true, keys: ["value:sk-mix"],
     quirks: {messages_models: ["claude-*"]}}`)
	body := `{"model":"mix/%s","messages":[{"role":"user","content":"hello there"}]}`
	resp, b := g.do(t, "POST", "/v1/messages/count_tokens", g.key, strings.Replace(body, "%s", "claude-x", 1))
	if resp.StatusCode != 200 || b != `{"input_tokens":42}` {
		t.Fatalf("forwarded: %d %s", resp.StatusCode, b)
	}
	if gotPath != "/v1/messages/count_tokens" || gotAuth != "Bearer sk-mix" || gotKey != "" {
		t.Errorf("upstream got path %q, Authorization %q, x-api-key %q", gotPath, gotAuth, gotKey)
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	for _, m := range []string{"claude-nocount", "gpt-x"} {
		resp, b = g.do(t, "POST", "/v1/messages/count_tokens", g.key, strings.Replace(body, "%s", m, 1))
		json.Unmarshal([]byte(b), &out)
		if resp.StatusCode != 200 || out.InputTokens == 0 || out.InputTokens == 42 {
			t.Errorf("%s: want the estimate, got %d %s", m, resp.StatusCode, b)
		}
	}
}
