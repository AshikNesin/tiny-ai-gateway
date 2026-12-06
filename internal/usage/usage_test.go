package usage

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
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
	var log syncBuffer
	r := New(Options{DB: d, Limits: lim, Log: &log, QueueSize: 2, Interval: 10 * time.Millisecond})
	if err := r.LoadSpend(Month(time.Now())); err != nil {
		t.Fatal(err)
	}
	lim.Get("k").Spend.Add(limits.USDToNano(0.25))
	for i := range 3 {
		r.Submit(db.RequestRow{ID: string(rune('a' + i)), TS: db.Now(), KeyID: "k", InputTokens: 10, Status: 200})
	}
	if r.Dropped() != 1 || r.LogDropped() != 1 {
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
	if n := strings.Count(log.String(), "\n"); n != 2 {
		t.Fatalf("log lines = %d, want 2 (queue of 2)", n)
	}
}

// blockedWriter never returns, like stdout piped into a process that does
// not read.
type blockedWriter struct{}

func (blockedWriter) Write(p []byte) (int, error) { select {} }

func TestBlockedLogNeverBlocksSubmit(t *testing.T) {
	d, _ := db.Open(filepath.Join(t.TempDir(), "t.db"))
	r := New(Options{DB: d, Limits: limits.NewRegistry(), Log: blockedWriter{}, QueueSize: 10, Interval: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	go r.Run(ctx)
	done := make(chan struct{})
	go func() {
		for i := range 1000 {
			r.Submit(db.RequestRow{ID: fmt.Sprint(i), TS: db.Now(), KeyID: "k"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Submit blocked on a stalled log writer")
	}
	if r.LogDropped() == 0 {
		t.Fatal("expected dropped log lines")
	}
	time.Sleep(50 * time.Millisecond)
	if r.Written() == 0 {
		t.Fatal("database writes stalled behind the log")
	}
	cancel()
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
