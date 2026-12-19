package gateway

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// When a provider key is paused (ADR-0043). One rule set per provider key
// ("anthropic#0"): every model on the key and passthrough share it.
const (
	failureThreshold = 5                // failures in a row that pause a key
	pauseBase        = 30 * time.Second // the first pause after failures
	pauseMax         = 5 * time.Minute  // failure pauses double up to this
	rateLimitPause   = 5 * time.Second  // a 429 without Retry-After
	rateLimitMax     = 2 * time.Minute
	authPause        = 5 * time.Minute // the provider refused the key
)

// keyHealth is the live state of one provider key. It changes only when an
// attempt finishes, so a mutex is simple and cheap enough.
type keyHealth struct {
	mu       sync.Mutex
	failures int           // 5xx, timeouts, connect errors in a row
	pauseFor time.Duration // the last failure pause; doubles while failures go on
	until    time.Time     // paused until then
	cause    string        // why: "failures", "rate_limited" or "upstream_auth"

	requests, errors atomic.Int64
}

// available reports whether the key may be used now.
func (h *keyHealth) available(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !now.Before(h.until)
}

func (h *keyHealth) success() {
	h.requests.Add(1)
	h.mu.Lock()
	h.failures, h.pauseFor = 0, 0
	h.mu.Unlock()
}

// failure records a failed attempt. Only failures that say something about
// the provider count: a 400 is the client's fault, a cancel nobody's.
func (h *keyHealth) failure(now time.Time, class llm.ErrClass, retryAfter time.Duration) {
	h.requests.Add(1)
	h.errors.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch class {
	case llm.ClassRateLimited:
		d := retryAfter
		if d <= 0 {
			d = rateLimitPause
		}
		h.pause(now, min(d, rateLimitMax), "rate_limited")
	case llm.ClassAuth:
		h.pause(now, authPause, "upstream_auth")
	case llm.ClassUnavailable, llm.ClassTimeout, llm.ClassConnect, llm.ClassTruncated:
		h.failures++
		// Past the threshold every further failure pauses again, twice as
		// long: a key that comes back from a pause still failing is paused
		// at once, without another five failures.
		if h.failures >= failureThreshold {
			h.pauseFor = min(max(h.pauseFor*2, pauseBase), pauseMax)
			h.pause(now, h.pauseFor, "failures")
		}
	}
}

func (h *keyHealth) pause(now time.Time, d time.Duration, cause string) {
	if t := now.Add(d); t.After(h.until) {
		h.until, h.cause = t, cause
	}
}

// HealthStatus is a provider key's state for the admin API. State is
// "open" while paused after failures (a circuit breaker's word),
// CooldownUntil is set while paused by a 429 or a refused key.
type HealthStatus struct {
	State         string    `json:"state"` // closed | open
	Failures      int       `json:"consecutive_failures"`
	OpenUntil     time.Time `json:"open_until,omitzero"`
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
	Requests      int64     `json:"requests"`
	Errors        int64     `json:"errors"`
}

func (h *keyHealth) status(now time.Time) HealthStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := HealthStatus{State: "closed", Failures: h.failures, Requests: h.requests.Load(), Errors: h.errors.Load()}
	if now.Before(h.until) {
		if h.cause == "failures" {
			s.State, s.OpenUntil = "open", h.until
		} else {
			s.CooldownUntil = h.until
		}
	}
	return s
}

// health holds every provider key's state, outside the config snapshot so
// it survives reloads. The zero value is ready to use.
type health struct{ m sync.Map } // key id -> *keyHealth

func (r *health) of(keyID string) *keyHealth {
	if v, ok := r.m.Load(keyID); ok {
		return v.(*keyHealth)
	}
	v, _ := r.m.LoadOrStore(keyID, &keyHealth{})
	return v.(*keyHealth)
}

func (r *health) all(now time.Time) map[string]HealthStatus {
	out := map[string]HealthStatus{}
	r.m.Range(func(k, v any) bool { out[k.(string)] = v.(*keyHealth).status(now); return true })
	return out
}

// pick chooses a target by weight, skipping those already tried, those
// rejected by ok (capabilities), and those whose key is paused. It returns
// nil when none is left.
func (r *health) pick(targets []*Deployment, tried map[string]bool, ok func(*Deployment) bool, now time.Time) *Deployment {
	cand := make([]*Deployment, 0, len(targets))
	total := 0
	for _, d := range targets {
		if tried[d.ID] || (ok != nil && !ok(d)) || !r.of(d.KeyID).available(now) {
			continue
		}
		cand = append(cand, d)
		total += d.Weight
	}
	if len(cand) == 0 {
		return nil
	}
	n := rand.IntN(total)
	i := 0
	for ; n >= cand[i].Weight; i++ {
		n -= cand[i].Weight
	}
	return cand[i]
}

// backoff returns how long to wait before retry n (1 = the first): a
// random time between 0 and min(maxWait, base*2^(n-1)) ("full jitter", so
// retries from many clients do not arrive together). A Retry-After from the
// provider wins if it is longer and still under maxWait.
func backoff(n int, base, maxWait, retryAfter time.Duration) time.Duration {
	ceil := base << min(n-1, 16)
	if ceil > maxWait || ceil <= 0 {
		ceil = maxWait
	}
	d := time.Duration(rand.Int64N(int64(ceil) + 1))
	if retryAfter > d && retryAfter <= maxWait {
		d = retryAfter
	}
	return d
}
