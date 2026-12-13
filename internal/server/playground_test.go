package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
)

// The playground runs a chat through the real pipeline as its own identity:
// no virtual key, but the admin guard still applies, and the request log
// says it came from the playground (ADR-0035).
func TestPlaygroundChat(t *testing.T) {
	g := newGateway(t)
	body := `{"model":"claude","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/admin/api/playground/chat", strings.NewReader(body))
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("playground: %d %s", w.Code, w.Body)
	}
	if got := streamedText(t, sseData(t, w.Body)); got != "tok0 tok1 tok2 tok3 " {
		t.Errorf("text %q", got)
	}
	id := w.Header().Get("X-Gateway-Request-Id")
	row := g.lastRow(t)
	if row.ID != id || row.KeyID != PlaygroundKeyID || row.Mode != "playground" || row.Path != "/admin/api/playground/chat" || row.Status != 200 || row.OutputTokens == 0 {
		t.Errorf("row %+v", row)
	}

	// From another machine, without the admin token: refused like the rest
	// of the admin API.
	req = httptest.NewRequest("POST", "/admin/api/playground/chat", strings.NewReader(body))
	req.RemoteAddr = "203.0.113.5:5000"
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("remote playground without token: %d", w.Code)
	}

	// An unknown model is the gateway's usual error, in OpenAI's shape.
	req = httptest.NewRequest("POST", "/admin/api/playground/chat", strings.NewReader(chatBody("nope", false)))
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	if w.Code != 404 || !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("unknown model: %d %s", w.Code, w.Body)
	}
}

// With ?key=<id> the playground runs as that key: its allowlist and rate
// limit apply and the request is logged under it.
func TestPlaygroundAsKey(t *testing.T) {
	g := newGateway(t)
	rpm := int64(1)
	_, rec, err := auth.Create(g.db, nil, auth.CreateRequest{Name: "app", Models: []string{"fast"}, RPM: &rpm})
	if err != nil {
		t.Fatal(err)
	}
	g.st.ReloadKeys()
	send := func(query, model string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/admin/api/playground/chat"+query, strings.NewReader(chatBody(model, false)))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}
	as := "?key=" + rec.ID
	if w := send(as, "claude"); w.Code != 403 {
		t.Fatalf("outside the allowlist: %d %s", w.Code, w.Body)
	}
	if w := send(as, "fast"); w.Code != 200 {
		t.Fatalf("allowed model: %d %s", w.Code, w.Body)
	}
	if row := g.lastRow(t); row.KeyID != rec.ID || row.Mode != "playground" {
		t.Errorf("row %+v", row)
	}
	if w := send(as, "fast"); w.Code != 429 {
		t.Fatalf("rpm: %d", w.Code)
	}
	if w := send("?key=nope1234", "fast"); w.Code != 404 {
		t.Fatalf("unknown key: %d", w.Code)
	}
}
