package spa

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

var built = fstest.MapFS{
	"index.html":        {Data: []byte("<html>app</html>")},
	"favicon.svg":       {Data: []byte("<svg/>")},
	"assets/app-ab1.js": {Data: []byte("console.log(1)")},
}

func get(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHandlerServesFilesAndFallsBackToIndex(t *testing.T) {
	h := Handler(built, Options{CSP: DefaultCSP})
	cases := []struct {
		target, body, cache string
		status              int
	}{
		{"/", "<html>app</html>", "no-cache", 200},
		{"/todos/42", "<html>app</html>", "no-cache", 200},
		{"/favicon.svg", "<svg/>", "no-cache", 200},
		{"/assets/app-ab1.js", "console.log(1)", "public, max-age=31536000, immutable", 200},
	}
	for _, c := range cases {
		rec := get(h, http.MethodGet, c.target)
		if rec.Code != c.status || rec.Body.String() != c.body || rec.Header().Get("Cache-Control") != c.cache {
			t.Errorf("GET %s = %d %q cache %q, want %d %q cache %q",
				c.target, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"), c.status, c.body, c.cache)
		}
		if rec.Header().Get("Content-Security-Policy") != DefaultCSP {
			t.Errorf("GET %s: CSP header missing", c.target)
		}
	}
}

func TestHandlerAnswersAStaleChunkWith404(t *testing.T) {
	rec := get(Handler(built, Options{}), http.MethodGet, "/assets/app-old.js")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestHandlerRefusesWrites(t *testing.T) {
	rec := get(Handler(built, Options{}), http.MethodPost, "/")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", rec.Code)
	}
}

func TestHandlerExplainsAMissingBuild(t *testing.T) {
	rec := get(Handler(fstest.MapFS{}, Options{Name: "<demo>"}), http.MethodGet, "/")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "The UI is not built") || !strings.Contains(body, "<title>&lt;demo&gt;</title>") {
		t.Fatalf("status %d body %q", rec.Code, body)
	}
}
