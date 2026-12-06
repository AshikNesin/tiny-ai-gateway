package usage

import (
	"bytes"
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

func TestCost(t *testing.T) {
	p := config.Price{Input: 3, Output: 15, CachedInput: 0.3, CacheWrite: 3.75}
	u := schema.Usage{Input: 1_000_000, CachedInput: 500_000, CacheWrite: 100_000, Output: 10_000}
	want := 0.4*3 + 0.5*0.3 + 0.1*3.75 + 0.01*15
	if got := Cost(u, p); math.Abs(got-want) > 1e-9 {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}

func TestRecorder(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	lim := limits.NewRegistry()
	var log bytes.Buffer
	r := New(Options{DB: d, Limits: lim, Log: &log, QueueSize: 2, Interval: 10 * time.Millisecond})
	if err := r.LoadSpend(Month(time.Now())); err != nil {
		t.Fatal(err)
	}
	lim.Get("k").Spend.Add(limits.USDToNano(0.25))
	for i := range 3 {
		r.Submit(db.RequestRow{ID: string(rune('a' + i)), TS: db.Now(), KeyID: "k", InputTokens: 10, Status: 200})
	}
	if r.Dropped() != 1 {
		t.Fatalf("dropped = %d, want 1", r.Dropped())
	}
	ctx, cancel := context.WithCancel(context.Background())
	go r.Run(ctx)
	cancel()
	r.Wait()
	rows, _ := d.LoadSpend(Month(time.Now()))
	if len(rows) != 1 || rows[0].Requests != 2 || rows[0].CostUSD != 0.25 || rows[0].InputTokens != 20 {
		t.Fatalf("spend = %+v", rows)
	}
	if strings.Count(log.String(), "\n") != 3 {
		t.Fatal("log lines")
	}
}
