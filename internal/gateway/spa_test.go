package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The admin UI (ADR-0024): real files as they are, the browser's own routes
// get index.html, and a missing chunk is a 404, not the page.
func TestSPA(t *testing.T) {
	ui := fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html><div id=root>")},
		"favicon.svg":     {Data: []byte("<svg/>")},
		"assets/index.js": {Data: []byte("console.log(1)")},
	}
	s := &Server{ui: ui, token: "secret"}
	h := s.adminAuth(spaHandler(s.ui))
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	for path, want := range map[string]string{
		"/":                "id=root",
		"/keys":            "id=root", // a route of the UI, reloaded
		"/settings/limits": "id=root",
		"/assets/index.js": "console.log",
		"/favicon.svg":     "<svg/>",
	} {
		w := get(path)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %q", path, w.Code, w.Body)
		}
		// The gateway's CSP, widened for the Quickfix widget (ADR-0058).
		if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'self'; script-src 'self' https://rocket.ashiknesin.com; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' https://rocket.ashiknesin.com; frame-ancestors 'none'" {
			t.Errorf("%s: CSP %q", path, got)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q", path, got)
		}
	}
	if w := get("/assets/index.js"); !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("assets not cached: %q", w.Header().Get("Cache-Control"))
	}
	if w := get("/"); w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("index cached: %q", w.Header().Get("Cache-Control"))
	}
	if w := get("/assets/old-chunk.js"); w.Code != 404 {
		t.Errorf("missing chunk: %d", w.Code)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/keys", nil))
	if w.Code != 405 {
		t.Errorf("POST to the UI: %d", w.Code)
	}
	// The UI's files need no token; the API does.
	if w := get("/api/keys"); w.Code != 401 {
		t.Errorf("API without token: %d", w.Code)
	}
}

// A binary built without `make web` still answers, and says how to fix it.
func TestSPANotBuilt(t *testing.T) {
	w := httptest.NewRecorder()
	spaHandler(fstest.MapFS{}).ServeHTTP(w, httptest.NewRequest("GET", "/keys", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "The admin page is not built into this binary") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
