package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// waitBody waits for the stored bodies of a request.
func (g *gw) waitBody(t *testing.T, id string) store.BodyRow {
	t.Helper()
	for range 200 {
		if b, err := g.db.RequestBody(id); err == nil {
			return b
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no body stored for %s", id)
	return store.BodyRow{}
}

// A key stores bodies only after it opts in (ADR-0028). What is stored is
// what the client sent and what the client received, for unified and
// passthrough routes, streams included.
func TestBodiesOptIn(t *testing.T) {
	g := newGateway(t)
	admin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w
	}

	// Off by default: the row is written, the body is not.
	resp := g.post(t, "/v1/chat/completions", g.key, chatBody("fast", false))
	io.ReadAll(resp.Body)
	off := g.lastRow(t)
	if off.HasBody {
		t.Fatal("body stored for a key that did not opt in")
	}
	if w := admin("GET", "/backstage/api/requests/"+off.ID+"/body", ""); w.Code != 404 {
		t.Fatalf("body of an opted-out request: %d", w.Code)
	}

	keys, _ := g.db.ListKeys()
	id := keys[0].ID
	if w := admin("PATCH", "/backstage/api/keys/"+id, `{"log_bodies":true}`); w.Code != 200 {
		t.Fatalf("turn on: %d %s", w.Code, w.Body)
	}
	if w := admin("PATCH", "/backstage/api/keys/nope", `{"log_bodies":true}`); w.Code != 404 {
		t.Fatalf("missing key: %d", w.Code)
	}
	if w := admin("PATCH", "/backstage/api/keys/"+id, `{}`); w.Code != 400 {
		t.Fatalf("empty patch: %d", w.Code)
	}

	// Unified, streamed: the stored response is the SSE the client got.
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("fast", true))
	got, _ := io.ReadAll(resp.Body)
	rid := resp.Header.Get("X-Gateway-Request-Id")
	b := g.waitBody(t, rid)
	if b.Request != chatBody("fast", true) || b.Response != string(got) || b.RequestTruncated || b.ResponseTruncated {
		t.Fatalf("stream body = %+v\nclient got %q", b, got)
	}

	// Passthrough: the request as sent (before the gateway adds
	// stream_options), the response byte for byte.
	resp = g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_tokens2", true))
	got, _ = io.ReadAll(resp.Body)
	b = g.waitBody(t, resp.Header.Get("X-Gateway-Request-Id"))
	if b.Request != chatBody("mock_tokens2", true) || b.Response != string(got) {
		t.Fatalf("passthrough body = %+v", b)
	}

	// A large prompt, like an agent's whole conversation, is stored whole
	// (ADR-0032): it was cut at 256 KiB before.
	big := `{"model":"fast","messages":[{"role":"user","content":"` + strings.Repeat("a", 600<<10) + `"}]}`
	resp = g.post(t, "/v1/chat/completions", g.key, big)
	io.ReadAll(resp.Body)
	b = g.waitBody(t, resp.Header.Get("X-Gateway-Request-Id"))
	if b.Request != big || b.RequestTruncated {
		t.Fatalf("large request stored %d of %d bytes, truncated %v", len(b.Request), len(big), b.RequestTruncated)
	}

	// A refusal after authentication is stored too: the client saw it.
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("no-such-model", false))
	got, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 404 {
		t.Fatalf("unknown model: %d", resp.StatusCode)
	}
	b = g.waitBody(t, resp.Header.Get("X-Gateway-Request-Id"))
	if b.Response != string(got) {
		t.Fatalf("error body = %q, client got %q", b.Response, got)
	}

	// The admin API serves it, and the request list says it exists.
	w := admin("GET", "/backstage/api/requests/"+rid+"/body", "")
	var out store.BodyRow
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.RequestID != rid {
		t.Fatalf("admin body: %d %s", w.Code, w.Body)
	}
	var list []store.RequestRow
	json.Unmarshal(admin("GET", "/backstage/api/requests", "").Body.Bytes(), &list)
	for _, r := range list {
		if r.ID == rid && !r.HasBody {
			t.Fatal("has_body not set in the request list")
		}
	}

	// Off again: new requests are not stored.
	admin("PATCH", "/backstage/api/keys/"+id, `{"log_bodies":false}`)
	resp = g.post(t, "/v1/chat/completions", g.key, chatBody("fast", false))
	io.ReadAll(resp.Body)
	last := resp.Header.Get("X-Gateway-Request-Id")
	g.rows(t, 5)
	time.Sleep(30 * time.Millisecond)
	if _, err := g.db.RequestBody(last); err != store.ErrNotFound {
		t.Fatalf("body stored after turning off: %v", err)
	}
}

// Responses larger than maxStoredResponse are cut and marked, and the client
// still receives the whole response.
func TestBodyCapture(t *testing.T) {
	rec := httptest.NewRecorder()
	c := &bodyCapture{ResponseWriter: rec}
	chunk := strings.Repeat("a", maxStoredResponse/2+1)
	c.Write([]byte(chunk))
	c.Write([]byte(chunk))
	c.Write([]byte("tail"))
	if len(c.buf) != maxStoredResponse || !c.truncated {
		t.Fatalf("kept %d, truncated %v", len(c.buf), c.truncated)
	}
	if rec.Body.Len() != 2*len(chunk)+4 {
		t.Fatalf("client got %d bytes", rec.Body.Len())
	}
	// Flushes reach the real writer through Unwrap.
	if err := http.NewResponseController(c).Flush(); err != nil {
		t.Fatalf("flush through capture: %v", err)
	}
}
