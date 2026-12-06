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
	r.Get("a").Failure(now, schema.ClassRateLimited, time.Minute)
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
