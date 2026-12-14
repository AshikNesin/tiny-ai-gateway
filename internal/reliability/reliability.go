// Package reliability decides where a request goes and whether to try
// again: a circuit breaker and cooldown per deployment, weighted random
// selection among healthy deployments, exponential backoff with full
// jitter, and a retry budget that stops retries from multiplying load
// during an outage. See learn/07-reliability.md and ADR-0009.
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
//
// Two kinds of trouble are tracked apart. 5xx, timeouts and connection
// failures say the model on that provider is struggling: they feed this
// deployment's breaker. A 401/403 or a 429 says the provider key was
// refused or is over its limit, whatever model was asked for: that is a
// cooldown on the key, shared by every deployment of the key and by
// passthrough (see Registry.For).
type Health struct {
	mu        sync.Mutex
	state     State
	failures  int
	openFor   time.Duration
	openUntil time.Time
	probing   bool

	key      atomic.Pointer[KeyHealth] // shared per provider key; nil uses own
	own      KeyHealth
	lastUsed atomic.Int64 // unix nanoseconds, for pruning

	Requests atomic.Int64
	Errors   atomic.Int64
}

// KeyHealth is the cooldown of one provider key: after a 429 or an auth
// failure, skip the key until then.
type KeyHealth struct {
	until    atomic.Int64 // unix nanoseconds
	lastUsed atomic.Int64
}

func (h *Health) cool() *KeyHealth {
	if k := h.key.Load(); k != nil {
		return k
	}
	return &h.own
}

// Available reports whether a request may be sent now. In half-open state
// only one caller gets true until that probe reports back.
func (h *Health) Available(now time.Time) bool {
	if now.UnixNano() < h.cool().until.Load() {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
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
		h.cool().until.Store(now.Add(min(d, MaxCooldown)).UnixNano())
		h.probing = false
		return
	case schema.ClassAuth:
		h.cool().until.Store(now.Add(AuthCooldown).UnixNano())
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
	if until := h.cool().until.Load(); time.Now().UnixNano() < until {
		s.CooldownUntil = time.Unix(0, until)
	}
	return s
}

// idle reports whether the health holds nothing worth keeping: a closed
// breaker with no failures, and no cooldown running.
func (h *Health) idle(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state == Closed && h.failures == 0 && !h.probing && now.UnixNano() >= h.cool().until.Load()
}

// Pruning: names like "anthropic/<anything>" are not configured, so every
// new one a client sends makes a Health. Entries not used for IdleAfter
// and holding no failure state are dropped; the check runs at most every
// SweepEvery, from For.
const (
	IdleAfter  = time.Hour
	SweepEvery = 10 * time.Minute
)

// Registry holds Health by deployment id and KeyHealth by provider key id,
// outside the config snapshot. The zero value is ready to use.
type Registry struct {
	m         sync.Map // deployment id -> *Health
	keys      sync.Map // key id -> *KeyHealth
	lastSweep atomic.Int64
	// Now is the clock; nil means time.Now. Tests set it.
	Now func() time.Time
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// For returns the health of a deployment, linked to the cooldown of its
// provider key (d.KeyID; a deployment without one has its own).
func (r *Registry) For(d *config.Deployment) *Health {
	now := r.now()
	if last := r.lastSweep.Load(); now.UnixNano()-last >= int64(SweepEvery) && r.lastSweep.CompareAndSwap(last, now.UnixNano()) {
		r.sweep(now)
	}
	v, ok := r.m.Load(d.ID)
	if !ok {
		v, _ = r.m.LoadOrStore(d.ID, &Health{})
	}
	h := v.(*Health)
	h.lastUsed.Store(now.UnixNano())
	if d.KeyID != "" {
		// Looked up every time, so a key entry pruned or renumbered by a
		// reload is relinked instead of left stale.
		kv, ok := r.keys.Load(d.KeyID)
		if !ok {
			kv, _ = r.keys.LoadOrStore(d.KeyID, &KeyHealth{})
		}
		k := kv.(*KeyHealth)
		k.lastUsed.Store(now.UnixNano())
		if h.key.Load() != k {
			h.key.Store(k)
		}
	}
	return h
}

// sweep drops entries idle for IdleAfter.
func (r *Registry) sweep(now time.Time) {
	cutoff := now.Add(-IdleAfter).UnixNano()
	r.m.Range(func(id, v any) bool {
		if h := v.(*Health); h.lastUsed.Load() < cutoff && h.idle(now) {
			r.m.Delete(id)
		}
		return true
	})
	r.keys.Range(func(id, v any) bool {
		if k := v.(*KeyHealth); k.lastUsed.Load() < cutoff && k.until.Load() <= now.UnixNano() {
			r.keys.Delete(id)
		}
		return true
	})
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
		if r.For(d).Available(now) {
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
