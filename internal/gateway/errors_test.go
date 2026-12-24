package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Error messages should say how to fix the problem (ADR-0023).

func TestProviderKeyRefusedIs502(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("oai/mock_fail401", false))
	b, _ := io.ReadAll(resp.Body)
	// Not 401: that would tell the client its own gateway key is wrong.
	if resp.StatusCode != 502 || !strings.Contains(string(b), `provider \"oai\" refused the gateway's API key`) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if row := g.lastRow(t); !strings.Contains(row.ErrorMessage, "refused the gateway's API key") {
		t.Fatalf("request log has %q", row.ErrorMessage)
	}
	// The failure pauses that deployment; the next request says so.
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("oai/mock_fail401", false))
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 503 || !strings.Contains(string(b), "paused after recent failures") {
		t.Fatalf("paused: %d %s", resp.StatusCode, b)
	}
	// A refused key is about the key, not the model: another model on the
	// same key is paused too, in Anthropic's format as well.
	resp = g.post(t, "/v1/messages", g.key, `{"model":"oai/mock_fail401_tokens2","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 503 {
		t.Fatalf("anthropic format: %d", resp.StatusCode)
	}
}

func TestUnknownModelNamesWhatWorks(t *testing.T) {
	g := newGateway(t)
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("nope", false))
	b, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"unknown model", "providers: ant, gem, oai", "fast"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in %s", want, b)
		}
	}
}

func TestKeyErrorsExplain(t *testing.T) {
	g := newGateway(t)
	for key, want := range map[string]string{"": "tgw_", "sk-ant-api03-abc": "not a provider key"} {
		resp := g.post(t, "/v1/chat/completions", key, chatBody("fast", false))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 401 || !strings.Contains(string(b), want) {
			t.Errorf("key %q: %d %s", key, resp.StatusCode, b)
		}
	}
}

// The admin page iterates these lists; null would break it on a new gateway.
func TestEmptyListsAreArrays(t *testing.T) {
	g := newGateway(t)
	for path, want := range map[string]string{"/api/requests": "[]", "/api/usage?since=1h": `"rows":[]`} {
		req := httptest.NewRequest("GET", "/backstage"+path, nil)
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost:8080"
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %s", path, w.Body)
		}
	}
}

// A wrong method or an unknown path under /v1/ names the routes that exist,
// instead of looking for a provider called "v1".
func TestUnknownUnifiedRouteNamesWhatWorks(t *testing.T) {
	g := newGateway(t)
	for _, tc := range []struct {
		method, path string
		status       int
		want         string
	}{
		{"GET", "/v1/messages", 405, "use POST"},
		{"POST", "/v1/models", 405, "use GET"},
		{"POST", "/v1/responses", 404, "/openai/v1/responses"},
	} {
		req, _ := http.NewRequest(tc.method, g.url+tc.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+g.key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.status || !strings.Contains(string(b), tc.want) || strings.Contains(string(b), "provider named") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, resp.StatusCode, b)
		}
	}
}
