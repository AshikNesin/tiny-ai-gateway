// Package reliability decides where a request goes and whether to try
// again: a circuit breaker and cooldown per deployment, weighted random
// selection among healthy deployments, exponential backoff with full
// jitter, and a retry budget that stops retries from multiplying load
// during an outage. See learn/09-retries-and-fallbacks.md and ADR-0009.
package reliability

import (
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

// Breaker settings.
const (
	FailureThreshold = 5                // consecutive failures that open the breaker
	OpenBase         = 30 * time.Second // first open period
	OpenMax          = 5 * time.Minute  // open periods double up to this
	DefaultCooldown  = 5 * time.Second  // a 429 without Retry-After
	MaxCooldown      = 2 * time.Minute
	AuthCooldown     = 5 * time.Minute // provider rejected our key
)

// State of a breaker.
type State int

const (
	Closed   State = iota // normal
	Open                  // failing: skip until openUntil
	HalfOpen              // one probe request allowed
)

func (s State) String() string { return [...]string{"closed", "open", "half_open"}[s] }

// Health is the live state of one deployment. It is small and guarded by a
// mutex: it changes only when a request finishes, which is rare compared
// with reads of the config.
type Health struct {
	mu        sync.Mutex
	state     State
	failures  int
	openFor   time.Duration
	openUntil time.Time
	probing   bool
	cooldown  time.Time // 429 or auth failure: skip until then

	Requests atomic.Int64
	Errors   atomic.Int64
}

// Available reports whether a request may be sent now. In half-open state
// only one caller gets true until that probe reports back.
func (h *Health) Available(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if now.Before(h.cooldown) {
		return false
	}
	switch h.state {
	case Open:
		if now.Before(h.openUntil) {
			return false
		}
		h.state = HalfOpen
		h.probing = false
		fallthrough
	case HalfOpen:
		if h.probing {
			return false
		}
		h.probing = true
	}
	return true
}

// Success records a good response.
func (h *Health) Success() {
	h.Requests.Add(1)
	h.mu.Lock()
	h.state, h.failures, h.openFor, h.probing = Closed, 0, 0, false
	h.mu.Unlock()
}

// Failure records a failed attempt. Only failures that say something about
// the deployment count: a 400 is the client's fault, a cancel is nobody's.
func (h *Health) Failure(now time.Time, class schema.ErrClass, retryAfter time.Duration) {
	h.Requests.Add(1)
	h.Errors.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch class {
	case schema.ClassRateLimited:
		d := retryAfter
		if d <= 0 {
			d = DefaultCooldown
		}
		h.cooldown = now.Add(min(d, MaxCooldown))
		h.probing = false
		return
	case schema.ClassAuth:
		h.cooldown = now.Add(AuthCooldown)
		h.probing = false
		return
	case schema.ClassUnavailable, schema.ClassTimeout, schema.ClassConnect, schema.ClassTruncated:
	default:
		h.probing = false
		return
	}
	h.failures++
	if h.state == HalfOpen || h.failures >= FailureThreshold {
		if h.openFor == 0 {
			h.openFor = OpenBase
		} else {
			h.openFor = min(h.openFor*2, OpenMax)
		}
		h.state, h.openUntil, h.probing = Open, now.Add(h.openFor), false
	}
}

// Release gives back a half-open probe slot that was taken but not used
// (for example the client cancelled before the request was sent).
func (h *Health) Release() {
	h.mu.Lock()
	h.probing = false
	h.mu.Unlock()
}

// Status is a read-only view for the admin API.
type Status struct {
	State         string    `json:"state"`
	Failures      int       `json:"consecutive_failures"`
	OpenUntil     time.Time `json:"open_until,omitzero"`
	CooldownUntil time.Time `json:"cooldown_until,omitzero"`
	Requests      int64     `json:"requests"`
	Errors        int64     `json:"errors"`
}

// Snapshot returns the current status.
func (h *Health) Snapshot() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := Status{State: h.state.String(), Failures: h.failures, Requests: h.Requests.Load(), Errors: h.Errors.Load()}
	if h.state != Closed {
		s.OpenUntil = h.openUntil
	}
	if time.Now().Before(h.cooldown) {
		s.CooldownUntil = h.cooldown
	}
	return s
}

// Registry holds Health by deployment id, outside the config snapshot.
type Registry struct{ m sync.Map }

// Get returns the health for a deployment id.
func (r *Registry) Get(id string) *Health {
	if v, ok := r.m.Load(id); ok {
		return v.(*Health)
	}
	v, _ := r.m.LoadOrStore(id, &Health{})
	return v.(*Health)
}

// All returns every known deployment's status.
func (r *Registry) All() map[string]Status {
	out := map[string]Status{}
	r.m.Range(func(k, v any) bool { out[k.(string)] = v.(*Health).Snapshot(); return true })
	return out
}

// Pick chooses a deployment from targets by weight, skipping those that are
// excluded (already tried), rejected by ok (capabilities), or unavailable.
// It returns nil when none is left.
func (r *Registry) Pick(targets []*config.Deployment, tried map[string]bool, ok func(*config.Deployment) bool, now time.Time) *config.Deployment {
	cand := make([]*config.Deployment, 0, len(targets))
	total := 0
	for _, d := range targets {
		if tried[d.ID] || (ok != nil && !ok(d)) {
			continue
		}
		cand = append(cand, d)
		total += d.Weight
	}
	// Draw by weight; if the drawn one is unavailable, drop it and redraw.
	for len(cand) > 0 {
		n := rand.IntN(total)
		i := 0
		for ; n >= cand[i].Weight; i++ {
			n -= cand[i].Weight
		}
		d := cand[i]
		if r.Get(d.ID).Available(now) {
			return d
		}
		total -= d.Weight
		cand = append(cand[:i], cand[i+1:]...)
	}
	return nil
}

// Backoff returns how long to wait before attempt n (1 = first retry):
// a random time between 0 and min(max, base*2^(n-1)). "Full jitter" spreads
// retries from many clients so they do not arrive together. A Retry-After
// from the provider wins if it is longer and still under max.
func Backoff(n int, base, maxWait, retryAfter time.Duration) time.Duration {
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

// Budget limits retries to a fraction of traffic. Every request deposits
// ratio tokens; every retry withdraws one. During an outage, when every
// request fails, retries stop after the balance is spent instead of
// multiplying load on a provider that is already struggling.
type Budget struct {
	milli atomic.Int64 // tokens * 1000
}

const budgetCap = 100 * 1000 // at most 100 retries saved up

// NewBudget starts with ten retries available.
func NewBudget() *Budget {
	b := &Budget{}
	b.milli.Store(10 * 1000)
	return b
}

// Deposit adds ratio tokens for one request.
func (b *Budget) Deposit(ratio float64) {
	add := int64(ratio * 1000)
	for {
		old := b.milli.Load()
		next := min(old+add, budgetCap)
		if b.milli.CompareAndSwap(old, next) {
			return
		}
	}
}

// Withdraw takes one retry token, reporting false if none are left.
func (b *Budget) Withdraw() bool {
	for {
		old := b.milli.Load()
		if old < 1000 {
			return false
		}
		if b.milli.CompareAndSwap(old, old-1000) {
			return true
		}
	}
}
