// Package ratelimit counts requests per client address in fixed windows,
// in process memory (groot's memoryRateLimitStore), and provides the
// middleware that answers 429 with RateLimit-* and Retry-After headers.
package ratelimit

import (
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// Result is one hit's outcome.
type Result struct {
	Allowed   bool
	Limit     int
	Remaining int
	ResetAt   time.Time
}

// Store counts hits. Memory is the default; a multi-process deployment can
// supply its own.
type Store interface {
	Hit(name, key string, w config.RateLimitWindow) Result
}

// Memory is an in-memory Store.
type Memory struct {
	mu      sync.Mutex
	now     func() time.Time
	windows map[string]*window
	sweep   time.Time
}

type window struct {
	count int
	reset time.Time
}

// NewMemory returns an empty Memory store. now may be nil.
func NewMemory(now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{now: now, windows: map[string]*window{}}
}

// Hit counts one request for key under limiter name.
func (m *Memory) Hit(name, key string, w config.RateLimitWindow) Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if now.After(m.sweep) { // drop finished windows now and then
		for k, win := range m.windows {
			if !now.Before(win.reset) {
				delete(m.windows, k)
			}
		}
		m.sweep = now.Add(time.Minute)
	}
	id := name + "\x00" + key
	win := m.windows[id]
	if win == nil || !now.Before(win.reset) {
		win = &window{reset: now.Add(w.Window)}
		m.windows[id] = win
	}
	win.count++
	return Result{Allowed: win.count <= w.Max, Limit: w.Max, Remaining: max(0, w.Max-win.count), ResetAt: win.reset}
}

// Limiter is one named limit.
type Limiter struct {
	Name    string
	Window  func() config.RateLimitWindow // read per request, so config overrides apply
	Message string
	Code    string // default RATE_LIMIT_EXCEEDED
	Store   Store
	Trusted []netip.Prefix
	Now     func() time.Time
}

// Middleware counts each request against the client's address.
func (l *Limiter) Middleware() api.Middleware {
	code := l.Code
	if code == "" {
		code = api.CodeRateLimitExceeded
	}
	now := l.Now
	if now == nil {
		now = time.Now
	}
	return func(next api.HandlerFunc) api.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) error {
			key := api.RateLimitKey(api.ClientAddress(r, l.Trusted))
			res := l.Store.Hit(l.Name, key, l.Window())
			reset := strconv.Itoa(max(0, int((res.ResetAt.Sub(now())+time.Second-1)/time.Second)))
			w.Header().Set("RateLimit-Limit", strconv.Itoa(res.Limit))
			w.Header().Set("RateLimit-Remaining", strconv.Itoa(res.Remaining))
			w.Header().Set("RateLimit-Reset", reset)
			if !res.Allowed {
				w.Header().Set("Retry-After", reset)
				return api.NewError(http.StatusTooManyRequests, code, l.Message)
			}
			return next(w, r)
		}
	}
}

// Set is groot's standard limiters, built from config.
type Set struct {
	Auth, Admin, Storage, Upload, OAuth *Limiter
}

// NewSet builds the standard limiters over one store.
func NewSet(c *config.Config, trusted []netip.Prefix, store Store) *Set {
	mk := func(name, msg, code string, w func() config.RateLimitWindow) *Limiter {
		return &Limiter{Name: name, Window: w, Message: msg, Code: code, Store: store, Trusted: trusted}
	}
	return &Set{
		Auth:    mk("auth", "Too many attempts", "", func() config.RateLimitWindow { return c.RateLimits.Auth }),
		Admin:   mk("admin", "Too many attempts", "", func() config.RateLimitWindow { return c.RateLimits.Admin }),
		Storage: mk("storage", "Too many storage operations from this IP, please try again later.", "", func() config.RateLimitWindow { return c.RateLimits.Storage }),
		Upload:  mk("upload", "Too many file uploads from this IP, please try again later.", "UPLOAD_RATE_LIMIT_EXCEEDED", func() config.RateLimitWindow { return c.RateLimits.Upload }),
		OAuth:   mk("oauth", "Too many OAuth requests from this IP, please try again later.", "", func() config.RateLimitWindow { return c.RateLimits.OAuth }),
	}
}

func (r Result) String() string {
	return fmt.Sprintf("allowed=%v %d/%d reset=%s", r.Allowed, r.Limit-r.Remaining, r.Limit, r.ResetAt.Format(time.RFC3339))
}
