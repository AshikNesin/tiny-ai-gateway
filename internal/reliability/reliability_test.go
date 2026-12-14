package reliability

import (
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

func TestBreaker(t *testing.T) {
	var h Health
	now := time.Unix(1000, 0)
	for range FailureThreshold {
		if !h.Available(now) {
			t.Fatal("closed breaker unavailable")
		}
		h.Failure(now, schema.ClassUnavailable, 0)
	}
	if h.Available(now) {
		t.Fatal("breaker did not open")
	}
	later := now.Add(OpenBase)
	if !h.Available(later) || h.Available(later) {
		t.Fatal("half-open must allow exactly one probe")
	}
	h.Failure(later, schema.ClassTimeout, 0)
	if h.Available(later.Add(OpenBase)) || !h.Available(later.Add(2*OpenBase)) {
		t.Fatal("second open period should double")
	}
	h.Success()
	if !h.Available(later) || !h.Available(later) {
		t.Fatal("success should close")
	}
	h.Failure(now, schema.ClassBadRequest, 0)
	if h.Snapshot().Failures != 0 {
		t.Fatal("400 counted against deployment")
	}
}

func TestCooldown(t *testing.T) {
	var h Health
	now := time.Unix(1000, 0)
	h.Failure(now, schema.ClassRateLimited, 3*time.Second)
	if h.Available(now.Add(2*time.Second)) || !h.Available(now.Add(3*time.Second)) {
		t.Fatal("cooldown")
	}
}

func TestPick(t *testing.T) {
	var r Registry
	a := &config.Deployment{ID: "a", Weight: 1}
	b := &config.Deployment{ID: "b", Weight: 3}
	now := time.Now()
	counts := map[string]int{}
	for range 4000 {
		counts[r.Pick([]*config.Deployment{a, b}, nil, nil, now).ID]++
	}
	if counts["b"] < 2700 || counts["b"] > 3300 {
		t.Fatalf("weights ignored: %v", counts)
	}
	if d := r.Pick([]*config.Deployment{a, b}, map[string]bool{"b": true}, nil, now); d != a {
		t.Fatal("tried not excluded")
	}
	r.For(a).Failure(now, schema.ClassRateLimited, time.Minute)
	if d := r.Pick([]*config.Deployment{a}, nil, nil, now); d != nil {
		t.Fatal("cooled-down deployment picked")
	}
}

func TestBudget(t *testing.T) {
	b := NewBudget()
	n := 0
	for b.Withdraw() {
		n++
	}
	if n != 10 {
		t.Fatalf("initial retries = %d", n)
	}
	for range 5 {
		b.Deposit(0.2)
	}
	if !b.Withdraw() || b.Withdraw() {
		t.Fatal("5 requests at 0.2 should buy exactly one retry")
	}
}

func TestBackoff(t *testing.T) {
	for n := 1; n < 30; n++ {
		if d := Backoff(n, 100*time.Millisecond, time.Second, 0); d < 0 || d > time.Second {
			t.Fatalf("backoff(%d) = %v", n, d)
		}
	}
	if Backoff(1, time.Millisecond, time.Second, 500*time.Millisecond) != 500*time.Millisecond {
		t.Fatal("retry-after ignored")
	}
}

// A 429 or 401 is about the provider key: it must pause every deployment
// of that key and passthrough too, while a 5xx stays with its model.
func TestKeyCooldownIsShared(t *testing.T) {
	var r Registry
	now := time.Unix(1000, 0)
	pass := &config.Deployment{ID: "anthropic#0", KeyID: "anthropic#0", Weight: 1}
	modelA := &config.Deployment{ID: "anthropic/a#0", KeyID: "anthropic#0", Weight: 1}
	modelB := &config.Deployment{ID: "anthropic/b#0", KeyID: "anthropic#0", Weight: 1}
	other := &config.Deployment{ID: "anthropic/a#1", KeyID: "anthropic#1", Weight: 1}

	r.For(pass).Failure(now, schema.ClassAuth, 0)
	if r.For(modelA).Available(now) || r.For(modelB).Available(now) {
		t.Fatal("auth failure on passthrough did not cool down the unified door")
	}
	if !r.For(other).Available(now) {
		t.Fatal("another key was cooled down")
	}
	if r.Pick([]*config.Deployment{modelA, other}, nil, nil, now) != other {
		t.Fatal("Pick chose the cooled key")
	}

	// A 5xx opens only that model's breaker.
	for range FailureThreshold {
		r.For(other).Failure(now, schema.ClassUnavailable, 0)
	}
	sameKeyOtherModel := &config.Deployment{ID: "anthropic/b#1", KeyID: "anthropic#1", Weight: 1}
	if r.For(other).Available(now) || !r.For(sameKeyOtherModel).Available(now) {
		t.Fatal("5xx breaker should be per model")
	}
}

// Entries for names nobody uses any more are dropped; ones holding a
// failure state are kept.
func TestRegistryPrunesIdle(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := Registry{Now: func() time.Time { return now }}
	idle := &config.Deployment{ID: "openrouter/typo#0", KeyID: "openrouter#0"}
	broken := &config.Deployment{ID: "openrouter/x#0", KeyID: "openrouter#0"}
	r.For(idle)
	r.For(broken).Failure(now, schema.ClassUnavailable, 0)

	now = now.Add(IdleAfter + SweepEvery)
	r.For(&config.Deployment{ID: "fresh#0"}) // triggers the sweep
	if _, ok := r.m.Load(idle.ID); ok {
		t.Fatal("idle entry not pruned")
	}
	if _, ok := r.m.Load(broken.ID); !ok {
		t.Fatal("entry with failures pruned")
	}
	if _, ok := r.keys.Load("openrouter#0"); ok {
		t.Fatal("idle key entry not pruned")
	}
	// The kept entry is relinked to a fresh key entry on its next use.
	h := r.For(broken)
	h.Failure(now, schema.ClassRateLimited, time.Minute)
	if r.For(&config.Deployment{ID: "openrouter/y#0", KeyID: "openrouter#0"}).Available(now) {
		t.Fatal("relinked key cooldown not shared")
	}
}
