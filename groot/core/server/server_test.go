package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

func newApp(ready *string) *App {
	return New(Options{
		Env: config.Env{Origin: "https://app.example.com", CORSOrigins: []string{"https://other.example.com"}},
		Routes: func(rt *api.Router) {
			rt.Post("/echo", func(w http.ResponseWriter, r *http.Request) error {
				var in map[string]any
				if err := api.Parse(r, &in); err != nil {
					return err
				}
				return api.Send(w, in)
			})
		},
		Readiness:      func() string { return *ready },
		BodyLimitBytes: 64,
		OpenCORSPaths:  []string{"/api/v1/public/*"},
		Fallback:       http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "spa") }),
		Now:            func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
	})
}

func call(h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestProbes(t *testing.T) {
	ready := ""
	a := newApp(&ready)
	if r := call(a, "GET", "/health", "", nil); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"status":"ok","timestamp":"2026-01-02T03:04:05.000Z"}` {
		t.Fatalf("health = %d %s", r.Code, r.Body)
	}
	ready = "migrating"
	if r := call(a, "GET", "/ready", "", nil); r.Code != 503 || strings.TrimSpace(r.Body.String()) != `{"ready":false,"reason":"migrating"}` {
		t.Fatalf("ready = %d %s", r.Code, r.Body)
	}
	ready = ""
	a.MarkShuttingDown()
	if r := call(a, "GET", "/health", "", nil); r.Code != 503 || !strings.Contains(r.Body.String(), `"status":"shutting_down"`) {
		t.Fatalf("health draining = %d %s", r.Code, r.Body)
	}
	if r := call(a, "GET", "/ready", "", nil); strings.TrimSpace(r.Body.String()) != `{"ready":false,"reason":"shutting_down"}` {
		t.Fatalf("ready draining = %s", r.Body)
	}
}

func TestNotFoundAndFallback(t *testing.T) {
	ready := ""
	a := newApp(&ready)
	r := call(a, "GET", "/api/v1/nope", "", nil)
	if r.Code != 404 || strings.TrimSpace(r.Body.String()) != `{"error":{"code":"NOT_FOUND","message":"Cannot GET /api/v1/nope"},"success":false}` {
		t.Fatalf("404 = %d %s", r.Code, r.Body)
	}
	if r := call(a, "GET", "/settings", "", nil); r.Body.String() != "spa" {
		t.Fatalf("fallback = %s", r.Body)
	}
}

func TestBodyLimit(t *testing.T) {
	ready := ""
	a := newApp(&ready)
	if r := call(a, "POST", "/api/v1/echo", `{"a":1}`, nil); r.Code != 200 {
		t.Fatalf("small = %d %s", r.Code, r.Body)
	}
	big := `{"a":"` + strings.Repeat("x", 100) + `"}`
	r := call(a, "POST", "/api/v1/echo", big, nil)
	if r.Code != 413 || !strings.Contains(r.Body.String(), `"code":"PAYLOAD_TOO_LARGE"`) {
		t.Fatalf("big = %d %s", r.Code, r.Body)
	}
}

func TestCORS(t *testing.T) {
	ready := ""
	a := newApp(&ready)
	r := call(a, "OPTIONS", "/api/v1/echo", "", map[string]string{"Origin": "https://other.example.com", "Access-Control-Request-Method": "POST"})
	if r.Code != 204 || r.Header().Get("Access-Control-Allow-Origin") != "https://other.example.com" || r.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("allowed preflight = %d %v", r.Code, r.Header())
	}
	r = call(a, "GET", "/health", "", map[string]string{"Origin": "https://evil.example.com"})
	if r.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("evil origin allowed: %v", r.Header())
	}
	r = call(a, "GET", "/api/v1/public/x", "", map[string]string{"Origin": "https://evil.example.com"})
	if r.Header().Get("Access-Control-Allow-Origin") != "*" || r.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("open path = %v", r.Header())
	}
}
