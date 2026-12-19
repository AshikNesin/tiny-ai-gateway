package gateway

import (
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

func deployments() (a, b, c *Deployment) {
	a = &Deployment{ID: "sonnet#0", KeyID: "ant#0", Weight: 1}
	b = &Deployment{ID: "haiku#0", KeyID: "ant#0", Weight: 1}
	c = &Deployment{ID: "gpt#0", KeyID: "oai#0", Weight: 1}
	return a, b, c
}

// Five failures in a row pause the deployment; the pause doubles while
// failures go on, and one success clears it.
func TestHealthPausesAfterFailures(t *testing.T) {
	var r health
	a, _, _ := deployments()
	h := r.of(a)
	now := time.Unix(1000, 0)
	for range failureThreshold - 1 {
		h.failure(now, llm.ClassUnavailable, 0)
	}
	if !r.available(a, now) {
		t.Fatal("paused before the threshold")
	}
	h.failure(now, llm.ClassTimeout, 0)
	if r.available(a, now) || !r.available(a, now.Add(pauseBase)) {
		t.Fatalf("first pause should last %v: %+v", pauseBase, r.all(now))
	}
	if st := r.all(now)["sonnet#0"]; st.State != "open" || st.Failures != failureThreshold || st.Errors != failureThreshold {
		t.Fatalf("status = %+v", st)
	}
	// Still failing after the pause: paused again at once, twice as long.
	now = now.Add(pauseBase)
	h.failure(now, llm.ClassConnect, 0)
	if r.available(a, now.Add(2*pauseBase-time.Second)) || !r.available(a, now.Add(2*pauseBase)) {
		t.Fatal("second pause should double")
	}
	for range 20 {
		h.failure(now, llm.ClassUnavailable, 0)
	}
	if h.dep.pauseFor != pauseMax {
		t.Fatalf("pause = %v, want the cap %v", h.dep.pauseFor, pauseMax)
	}
	h.success()
	if st := r.all(now.Add(pauseMax))["sonnet#0"]; st.State != "closed" || st.Failures != 0 {
		t.Fatalf("after success: %+v", st)
	}
	h.failure(now.Add(pauseMax), llm.ClassUnavailable, 0)
	if !r.available(a, now.Add(pauseMax)) {
		t.Fatal("one failure after a success paused the deployment")
	}
}

// A run of 5xx on one model leaves the other models on the same key alone,
// so a route can fall back to a model of the same provider.
func TestHealthFailuresStayWithTheDeployment(t *testing.T) {
	var r health
	a, b, _ := deployments()
	now := time.Unix(1000, 0)
	for range failureThreshold {
		r.of(a).failure(now, llm.ClassUnavailable, 0)
	}
	if r.available(a, now) || !r.available(b, now) {
		t.Fatal("a 5xx streak on sonnet must pause sonnet only")
	}
}

// A client's mistake says nothing about the provider.
func TestHealthIgnoresClientErrors(t *testing.T) {
	var r health
	a, _, _ := deployments()
	now := time.Unix(1000, 0)
	for range 10 {
		r.of(a).failure(now, llm.ClassBadRequest, 0)
	}
	if !r.available(a, now) {
		t.Fatal("400s paused the deployment")
	}
}

// A 429 pauses the provider key for Retry-After (capped), a refused key for
// longer; every model on the key waits, others do not. Both show as a
// cooldown, not as an open breaker.
func TestHealthKeyCooldowns(t *testing.T) {
	now := time.Unix(1000, 0)
	var r health
	a, b, c := deployments()
	r.of(a).failure(now, llm.ClassRateLimited, 0)
	if r.available(b, now) || !r.available(b, now.Add(rateLimitPause)) || !r.available(c, now) {
		t.Fatal("429 without Retry-After pauses the key, every model on it, and nothing else")
	}
	r.of(a).failure(now, llm.ClassRateLimited, time.Hour)
	if !r.available(a, now.Add(rateLimitMax)) {
		t.Fatal("Retry-After not capped")
	}
	if st := r.all(now)["ant#0"]; st.State != "closed" || st.CooldownUntil.IsZero() {
		t.Fatalf("key status = %+v", st)
	}
	if got := r.until(b); !got.Equal(now.Add(rateLimitMax)) {
		t.Fatalf("until = %v", got)
	}
	var r2 health
	r2.of(c).failure(now, llm.ClassAuth, 0)
	if r2.available(c, now.Add(authPause-time.Second)) || !r2.available(c, now.Add(authPause)) {
		t.Fatal("refused key")
	}
	// A shorter pause never shortens a longer one.
	r2.of(c).failure(now, llm.ClassRateLimited, time.Second)
	if r2.available(c, now.Add(time.Minute)) {
		t.Fatal("a 429 shortened the auth pause")
	}
}

// pick skips tried targets, refused ones and paused ones.
func TestHealthPick(t *testing.T) {
	var r health
	now := time.Unix(1000, 0)
	a, b, c := deployments()
	all := []*Deployment{a, b, c}
	if d := r.pick(all, map[string]bool{"sonnet#0": true, "haiku#0": true}, nil, now); d != c {
		t.Fatalf("tried: %v", d)
	}
	if d := r.pick(all, nil, func(d *Deployment) bool { return d == b }, now); d != b {
		t.Fatalf("ok: %v", d)
	}
	r.of(a).failure(now, llm.ClassAuth, 0)
	for range 20 {
		if d := r.pick(all, nil, nil, now); d != c {
			t.Fatalf("picked %s on a paused key", d.ID)
		}
	}
	if d := r.pick(all, map[string]bool{"gpt#0": true}, nil, now); d != nil {
		t.Fatalf("nothing left, got %v", d)
	}
}

// The admin page's test reports to a throwaway record.
func TestThrowawayHealth(t *testing.T) {
	h := throwawayHealth()
	for range 10 {
		h.failure(time.Unix(1000, 0), llm.ClassUnavailable, 0)
	}
	if h.dep == h.key || h.dep.failures != 10 {
		t.Fatalf("throwaway: %+v", h)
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

// A model that keeps failing is paused, and its route falls back to another
// model on the same provider key, which stays in use (the fallback must not
// be paused along with it).
func TestFallbackToSameKeyAfterPause(t *testing.T) {
	g := newGateway(t)
	for i := range 8 {
		if r := g.post(t, "/v1/chat/completions", g.key, chatBody("resilient", false)); r.StatusCode != 200 {
			t.Fatalf("request %d: %d", i, r.StatusCode)
		}
	}
	if st := g.s.health.all(g.s.now())["broken#0"]; st.State != "open" {
		t.Fatalf("broken#0 = %+v, want paused", st)
	}
	if st := g.s.health.all(g.s.now())["fast#0"]; st.State != "closed" {
		t.Fatalf("fast#0 = %+v, want in use", st)
	}
	// Paused: the route goes straight to its fallback.
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("resilient", false)); r.StatusCode != 200 {
		t.Fatalf("after pause: %d", r.StatusCode)
	}
	if row := g.lastRow(t); row.Attempts != 1 || row.Route != "fast" {
		t.Fatalf("after pause: attempts %d route %q", row.Attempts, row.Route)
	}
}
