package gateway

import (
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// Five failures in a row pause the key; the pause doubles while failures
// go on, and one success clears it.
func TestHealthPausesAfterFailures(t *testing.T) {
	var h keyHealth
	now := time.Unix(1000, 0)
	for range failureThreshold - 1 {
		h.failure(now, llm.ClassUnavailable, 0)
	}
	if !h.available(now) {
		t.Fatal("paused before the threshold")
	}
	h.failure(now, llm.ClassTimeout, 0)
	if h.available(now) || !h.available(now.Add(pauseBase)) {
		t.Fatalf("first pause should last %v: %+v", pauseBase, h.status(now))
	}
	if st := h.status(now); st.State != "open" || st.Failures != failureThreshold || st.Errors != failureThreshold {
		t.Fatalf("status = %+v", st)
	}
	// Still failing after the pause: paused again at once, twice as long.
	now = now.Add(pauseBase)
	h.failure(now, llm.ClassConnect, 0)
	if h.available(now.Add(2*pauseBase-time.Second)) || !h.available(now.Add(2*pauseBase)) {
		t.Fatal("second pause should double")
	}
	for range 20 {
		h.failure(now, llm.ClassUnavailable, 0)
	}
	if h.pauseFor != pauseMax {
		t.Fatalf("pause = %v, want the cap %v", h.pauseFor, pauseMax)
	}
	h.success()
	if st := h.status(now.Add(pauseMax)); st.State != "closed" || st.Failures != 0 {
		t.Fatalf("after success: %+v", st)
	}
	h.failure(now.Add(pauseMax), llm.ClassUnavailable, 0)
	if !h.available(now.Add(pauseMax)) {
		t.Fatal("one failure after a success paused the key")
	}
}

// A client's mistake says nothing about the provider.
func TestHealthIgnoresClientErrors(t *testing.T) {
	var h keyHealth
	now := time.Unix(1000, 0)
	for range 10 {
		h.failure(now, llm.ClassBadRequest, 0)
	}
	if !h.available(now) {
		t.Fatal("400s paused the key")
	}
}

// A 429 pauses for Retry-After (capped), a refused key for longer; both
// show as a cooldown, not as an open breaker.
func TestHealthCooldowns(t *testing.T) {
	now := time.Unix(1000, 0)
	var h keyHealth
	h.failure(now, llm.ClassRateLimited, 0)
	if h.available(now) || !h.available(now.Add(rateLimitPause)) {
		t.Fatal("429 without Retry-After")
	}
	h.failure(now, llm.ClassRateLimited, time.Hour)
	if !h.available(now.Add(rateLimitMax)) {
		t.Fatal("Retry-After not capped")
	}
	if st := h.status(now); st.State != "closed" || st.CooldownUntil.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	var a keyHealth
	a.failure(now, llm.ClassAuth, 0)
	if a.available(now.Add(authPause-time.Second)) || !a.available(now.Add(authPause)) {
		t.Fatal("refused key")
	}
	// A shorter pause never shortens a longer one.
	a.failure(now, llm.ClassRateLimited, time.Second)
	if a.available(now.Add(time.Minute)) {
		t.Fatal("a 429 shortened the auth pause")
	}
}

// pick skips tried targets, refused ones and paused keys, and shares two
// models on one key: a paused key pauses both.
func TestHealthPick(t *testing.T) {
	var r health
	now := time.Unix(1000, 0)
	a := &Deployment{ID: "a#0", KeyID: "oai#0", Weight: 1}
	b := &Deployment{ID: "b#0", KeyID: "oai#0", Weight: 1}
	c := &Deployment{ID: "c#0", KeyID: "ant#0", Weight: 1}
	all := []*Deployment{a, b, c}
	if d := r.pick(all, map[string]bool{"a#0": true, "b#0": true}, nil, now); d != c {
		t.Fatalf("tried: %v", d)
	}
	if d := r.pick(all, nil, func(d *Deployment) bool { return d == b }, now); d != b {
		t.Fatalf("ok: %v", d)
	}
	r.of("oai#0").failure(now, llm.ClassAuth, 0)
	for range 20 {
		if d := r.pick(all, nil, nil, now); d != c {
			t.Fatalf("picked %s on a paused key", d.ID)
		}
	}
	if d := r.pick(all, map[string]bool{"c#0": true}, nil, now); d != nil {
		t.Fatalf("nothing left, got %v", d)
	}
	if st := r.all(now)["oai#0"]; st.CooldownUntil.IsZero() {
		t.Fatalf("all = %+v", r.all(now))
	}
}

func TestBackoff(t *testing.T) {
	for n := 1; n < 40; n++ {
		if d := backoff(n, 100*time.Millisecond, 2*time.Second, 0); d < 0 || d > 2*time.Second {
			t.Fatalf("backoff(%d) = %v", n, d)
		}
	}
	if d := backoff(1, 10*time.Millisecond, 2*time.Second, time.Second); d != time.Second {
		t.Fatalf("Retry-After under the cap is used: %v", d)
	}
	if d := backoff(1, 10*time.Millisecond, 2*time.Second, time.Minute); d > 10*time.Millisecond {
		t.Fatalf("Retry-After over the cap is ignored: %v", d)
	}
}
