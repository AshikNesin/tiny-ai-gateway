package limits

import (
	"sync"
	"testing"
	"time"
)

func TestGCRA(t *testing.T) {
	var g GCRA
	now := time.Unix(1000, 0)
	for i := range 60 {
		if w := g.Allow(now, 1, 60, time.Minute); w != 0 {
			t.Fatalf("request %d denied", i)
		}
	}
	w := g.Allow(now, 1, 60, time.Minute)
	if w != time.Second {
		t.Fatalf("61st wait = %v, want 1s", w)
	}
	if g.Allow(now.Add(time.Second), 1, 60, time.Minute) != 0 {
		t.Fatal("not refilled after 1s")
	}
	// Token bucket: settle a reservation.
	var tok GCRA
	if tok.Allow(now, 900, 1000, time.Minute) != 0 {
		t.Fatal("reserve")
	}
	if tok.Allow(now, 200, 1000, time.Minute) == 0 {
		t.Fatal("over limit allowed")
	}
	tok.Adjust(-500, 1000, time.Minute) // used 400, not 900
	if tok.Allow(now, 200, 1000, time.Minute) != 0 {
		t.Fatal("refund not applied")
	}
}

func TestGCRAConcurrent(t *testing.T) {
	var g GCRA
	now := time.Unix(1000, 0)
	var mu sync.Mutex
	ok := 0
	var wg sync.WaitGroup
	for range 500 {
		wg.Go(func() {
			if g.Allow(now, 1, 100, time.Minute) == 0 {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if ok != 100 {
		t.Fatalf("allowed %d, want 100", ok)
	}
}

func TestRegistryMonth(t *testing.T) {
	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	r := &Registry{Now: func() time.Time { return now }}
	r.LoadSpend("2026-11", map[string]float64{"a": 1.5})
	if r.Get("a").Spend.Load() != 1_500_000_000 || r.Month() != "2026-11" {
		t.Fatal("load")
	}
	// The clock alone rolls the month: the first Get of December, the
	// one admission does, already sees a fresh budget.
	now = now.Add(2 * time.Minute)
	if r.Get("a").Spend.Load() != 0 || r.Month() != "2026-12" {
		t.Fatal("roll by clock")
	}
	if r.RollMonth("2026-11") {
		t.Fatal("rolled backwards")
	}
}
