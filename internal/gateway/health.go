package gateway

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// When a deployment or a provider key is paused (ADR-0043). A run of
// failures is about one deployment (model × key, "sonnet#0"): one model can
// be overloaded while others on the key answer. A rate limit or a refused
// key is about the provider key ("anthropic#0"): every model on it, and
// passthrough, waits.
const (
	failureThreshold = 5                // failures in a row that pause a deployment
	pauseBase        = 30 * time.Second // the first pause after failures
	pauseMax         = 5 * time.Minute  // failure pauses double up to this
	rateLimitPause   = 5 * time.Second  // a 429 without Retry-After
	rateLimitMax     = 2 * time.Minute
	authPause        = 5 * time.Minute // the provider refused the key
)

// record is the live state of one deployment or one provider key. It
// changes only when an attempt finishes, so a mutex is simple and cheap
// enough.
type record struct {
	mu       sync.Mutex
	failures int           // 5xx, timeouts, connect errors in a row
	pauseFor time.Duration // the last failure pause; doubles while failures go on
	until    time.Time     // paused until then
	cause    string        // why: "failures", "rate_limited" or "upstream_auth"

	requests, errors atomic.Int64
}

// available reports whether the deployment or key may be used now.
func (h *record) available(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !now.Before(h.until)
}

func (h *record) pause(now time.Time, d time.Duration, cause string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := now.Add(d); t.After(h.until) {
		h.until, h.cause = t, cause
	}
}

// streak counts one more failure in a row. Past the threshold every
// further failure pauses again, twice as long: a deployment that comes back
// from a pause still failing is paused at once, without another five
// failures.
func (h *record) streak(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failures++
	if h.failures >= failureThreshold {
		h.pauseFor = min(max(h.pauseFor*2, pauseBase), pauseMax)
		if t := now.Add(h.pauseFor); t.After(h.until) {
			h.until, h.cause = t, "failures"
		}
	}
}

// attemptHealth is what one attempt reports to: its deployment and its
// provider key. For passthrough both are the same record.
type attemptHealth struct{ dep, key *record }

// throwawayHealth is for attempts that must not pause anything clients use
// (the admin page's model test).
func throwawayHealth() *attemptHealth { return &attemptHealth{dep: &record{}, key: &record{}} }

func (h *attemptHealth) success() {
	h.dep.requests.Add(1)
	h.dep.mu.Lock()
	h.dep.failures, h.dep.pauseFor = 0, 0
	h.dep.mu.Unlock()
}

// failure records a failed attempt. Only failures that say something about
// the provider count: a 400 is the client's fault, a cancel nobody's.
func (h *attemptHealth) failure(now time.Time, class llm.ErrClass, retryAfter time.Duration) {
	h.dep.requests.Add(1)
	h.dep.errors.Add(1)
	switch class {
	case llm.ClassRateLimited:
		d := retryAfter
		if d <= 0 {
			d = rateLimitPause
		}
		h.key.pause(now, min(d, rateLimitMax), "rate_limited")
	case llm.ClassAuth:
		h.key.pause(now, authPause, "upstream_auth")
	case llm.ClassUnavailable, llm.ClassTimeout, llm.ClassConnect, llm.ClassTruncated:
		h.dep.streak(now)
	}
}

// HealthStatus is a deployment's or a provider key's state for the admin
// API. State is "open" while paused after failures (a circuit breaker's
// word); CooldownUntil is set while paused by a 429 or a refused key.
type HealthStatus struct {
	State         string    `json:"state"` // closed | open
	Failures      int       `json:"consecutive_failures"`
	OpenUntil     time.Time `json:"open_until,omitzero"`
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
	Requests      int64     `json:"requests"`
	Errors        int64     `json:"errors"`
}

func (h *record) status(now time.Time) HealthStatus {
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

// health holds every deployment's and provider key's record, outside the
// config snapshot so it survives reloads. The zero value is ready to use.
type health struct{ m sync.Map } // deployment or key id -> *record

func (r *health) get(id string) *record {
	if v, ok := r.m.Load(id); ok {
		return v.(*record)
	}
	v, _ := r.m.LoadOrStore(id, &record{})
	return v.(*record)
}

// of returns the records an attempt on d reports to.
func (r *health) of(d *Deployment) *attemptHealth {
	return &attemptHealth{dep: r.get(d.ID), key: r.get(d.KeyID)}
}

// available reports whether neither d nor its key is paused.
func (r *health) available(d *Deployment, now time.Time) bool {
	return r.get(d.ID).available(now) && r.get(d.KeyID).available(now)
}

// until is when d may be used again: the later of its own pause and its
// key's.
func (r *health) until(d *Deployment) time.Time {
	a, b := r.get(d.ID).pausedUntil(), r.get(d.KeyID).pausedUntil()
	if b.After(a) {
		return b
	}
	return a
}

func (h *record) pausedUntil() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.until
}

func (r *health) all(now time.Time) map[string]HealthStatus {
	out := map[string]HealthStatus{}
	r.m.Range(func(k, v any) bool { out[k.(string)] = v.(*record).status(now); return true })
	return out
}

// pick chooses a target by weight, skipping those already tried, those
// rejected by ok (capabilities), and those paused (themselves or their
// key). It returns nil when none is left.
func (r *health) pick(targets []*Deployment, tried map[string]bool, ok func(*Deployment) bool, now time.Time) *Deployment {
	cand := make([]*Deployment, 0, len(targets))
	total := 0
	for _, d := range targets {
		if tried[d.ID] || (ok != nil && !ok(d)) || !r.available(d, now) {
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
