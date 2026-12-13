// Package limits enforces per-key limits: requests per minute and tokens
// per minute (GCRA), concurrent requests (a counter), and a monthly budget.
// Everything here is in memory and lock-free on the request path. See
// learn/08-rate-limiting.md and ADR-0010.
package limits

import (
	"sync"
	"sync/atomic"
	"time"
)

// GCRA is the Generic Cell Rate Algorithm. It stores one number, the
// theoretical arrival time (TAT): when the bucket would be empty again if
// requests kept arriving at exactly the allowed rate.
//
// A request of cost n is allowed if TAT - now <= burst window, and then
// TAT moves forward by n * interval. With limit L per minute,
// interval = 1m / L and the burst window is one full minute, so a client
// may spend its whole minute at once, then refills smoothly.
type GCRA struct {
	tat atomic.Int64 // unix nanoseconds
}

// Allow tries to take cost units under limit-per-period. It returns 0 when
// allowed, or how long to wait until it would be.
func (g *GCRA) Allow(now time.Time, cost, limit int64, period time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	interval := int64(period) / limit
	burst := int64(period)
	t := now.UnixNano()
	for {
		old := g.tat.Load()
		tat := max(old, t)
		next := tat + cost*interval
		if next-t > burst {
			return time.Duration(next - t - burst)
		}
		if g.tat.CompareAndSwap(old, next) {
			return 0
		}
	}
}

// Adjust moves the TAT by delta units (negative gives tokens back). Used to
// settle a token reservation once the real usage is known.
func (g *GCRA) Adjust(delta, limit int64, period time.Duration) {
	if limit <= 0 || delta == 0 {
		return
	}
	g.tat.Add(delta * (int64(period) / limit))
}

// KeyState is the live limit state of one virtual key. It lives outside the
// config snapshot so a reload does not reset counters.
type KeyState struct {
	Requests GCRA
	Tokens   GCRA
	Inflight atomic.Int64
	// Spend this month in nano-USD (1e-9 USD), so it can be an atomic int.
	Spend atomic.Int64
}

// Registry holds KeyState by key id.
//
// Spend is for the calendar month (UTC). The month rolls over by the
// clock, checked on every Get, so the first request of a new month is
// admitted against a fresh budget, not last month's spend.
type Registry struct {
	m        sync.Map // id -> *KeyState
	mu       sync.Mutex
	month    string       // "2026-12"; spend resets when it changes
	monthEnd atomic.Int64 // unix nanoseconds when month ends; 0 = not set
	// Now is the clock; nil means time.Now. Tests set it.
	Now func() time.Time
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Month returns the spend month of t, in UTC ("2026-12").
func Month(t time.Time) string { return t.UTC().Format("2006-01") }

// Get returns the state for a key id, creating it on first use.
func (r *Registry) Get(id string) *KeyState {
	r.roll()
	if v, ok := r.m.Load(id); ok {
		return v.(*KeyState)
	}
	v, _ := r.m.LoadOrStore(id, &KeyState{})
	return v.(*KeyState)
}

// roll starts a new month when the clock has passed the end of the
// current one. It costs one atomic read when there is nothing to do.
func (r *Registry) roll() {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	t := now()
	if end := r.monthEnd.Load(); end != 0 && t.UnixNano() < end {
		return
	}
	r.RollMonth(Month(t))
}

// LoadSpend sets the month and seeds spend from the database at start.
func (r *Registry) LoadSpend(month string, usd map[string]float64) {
	r.mu.Lock()
	r.setMonth(month)
	r.mu.Unlock()
	for id, v := range usd {
		r.Get(id).Spend.Store(USDToNano(v))
	}
}

// RollMonth resets spend counters when the calendar month moves forward.
// It reports whether it did.
func (r *Registry) RollMonth(month string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if month <= r.month { // "2026-12" < "2027-01" as text too
		if r.monthEnd.Load() == 0 {
			r.setMonth(r.month)
		}
		return false
	}
	r.setMonth(month)
	r.m.Range(func(_, v any) bool { v.(*KeyState).Spend.Store(0); return true })
	return true
}

// setMonth records month and when it ends. r.mu must be held.
func (r *Registry) setMonth(month string) {
	r.month = month
	start, err := time.Parse("2006-01", month)
	if err != nil {
		r.monthEnd.Store(0)
		return
	}
	r.monthEnd.Store(start.AddDate(0, 1, 0).UnixNano())
}

// Month returns the current spend month.
func (r *Registry) Month() string {
	r.roll()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.month
}

// USDToNano converts dollars to nano-dollars.
func USDToNano(v float64) int64 { return int64(v * 1e9) }

// NanoToUSD converts nano-dollars to dollars.
func NanoToUSD(n int64) float64 { return float64(n) / 1e9 }

// EstimateTokens guesses a request's token cost before it runs: about four
// bytes of JSON per input token, plus the output the client allows.
func EstimateTokens(bodyBytes int, maxTokens int) int64 {
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	return int64(bodyBytes/4 + maxTokens)
}
