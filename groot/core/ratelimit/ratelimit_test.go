package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

func TestMiddlewareLimitsPerAddressAndWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	l := &Limiter{Name: "auth", Message: "Too many attempts", Store: NewMemory(clock), Now: clock,
		Window: func() config.RateLimitWindow { return config.RateLimitWindow{Window: time.Minute, Max: 2} }}
	mux := http.NewServeMux()
	api.NewRouter(mux).Post("/login", func(w http.ResponseWriter, r *http.Request) error { return api.Send(w, "ok") }, l.Middleware())

	hit := func(addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/login", nil)
		r.RemoteAddr = addr + ":1"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	for i := 1; i <= 2; i++ {
		if rec := hit("192.0.2.1"); rec.Code != 200 {
			t.Fatalf("hit %d: %d", i, rec.Code)
		}
	}
	rec := hit("192.0.2.1")
	want := `{"error":{"code":"RATE_LIMIT_EXCEEDED","message":"Too many attempts"},"success":false}` + "\n"
	if rec.Code != 429 || rec.Body.String() != want || rec.Header().Get("Retry-After") != "60" || rec.Header().Get("RateLimit-Remaining") != "0" {
		t.Fatalf("third hit: %d %q headers %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if rec := hit("192.0.2.2"); rec.Code != 200 {
		t.Fatalf("another address: %d", rec.Code)
	}
	now = now.Add(time.Minute)
	if rec := hit("192.0.2.1"); rec.Code != 200 {
		t.Fatalf("next window: %d", rec.Code)
	}
}
