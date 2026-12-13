// Package usage turns finished requests into cost, log lines and database
// rows without ever blocking the request path. See
// learn/09-usage-and-cost.md and ADR-0011.
package usage

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
)

// Cost prices normalized usage. Input already includes cached and
// cache-write tokens, so those are taken out and charged at their own rate:
//
//	(Input - Cached - CacheWrite) x input + Cached x cached
//	  + CacheWrite x cache_write + Output x output      (all per million)
func Cost(u schema.Usage, p config.Price) float64 {
	plain := max(u.Input-u.CachedInput-u.CacheWrite, 0)
	return (float64(plain)*p.Input + float64(u.CachedInput)*p.CachedInput +
		float64(u.CacheWrite)*p.CacheWrite + float64(u.Output)*p.Output) / 1e6
}

// Month returns the spend month of t, in UTC ("2026-12").
func Month(t time.Time) string { return limits.Month(t) }

// spendKey names one key's total for one month.
type spendKey struct{ keyID, month string }

// Options configure a Recorder.
type Options struct {
	DB        *db.DB
	Limits    *limits.Registry
	Log       io.Writer // one JSON line per request; nil = no log
	QueueSize int       // default 10000
	BatchSize int       // default 500
	Interval  time.Duration
	// BodyQueueBytes caps the bytes of stored bodies (ADR-0028) waiting
	// in the queue. Rows are small and the queue is counted in rows;
	// bodies are large (whole agent prompts, ADR-0032), so they get their
	// own limit in bytes.
	BodyQueueBytes int64 // default 256 MiB
}

// entry is one queued request: its row and, for a key that stores
// bodies, its bodies.
type entry struct {
	row  db.RequestRow
	body *db.BodyRow
}

// Recorder receives finished requests on a bounded channel and writes them
// in batches from one goroutine.
//
// Log lines have their own queue and goroutine, so a stalled stdout (a full
// pipe, a slow log shipper) cannot hold up the database, and neither can
// hold up a request.
type Recorder struct {
	o           Options
	ch          chan entry
	logCh       chan db.RequestRow
	dropped     atomic.Int64
	logDropped  atomic.Int64
	bodyDropped atomic.Int64
	bodyBytes   atomic.Int64 // bytes of bodies in the queue
	written     atomic.Int64
	totals      map[spendKey]*db.SpendRow // writer goroutine only
	done        chan struct{}
}

// New creates a Recorder. Call Run in a goroutine.
func New(o Options) *Recorder {
	if o.QueueSize <= 0 {
		o.QueueSize = 10000
	}
	if o.BatchSize <= 0 {
		o.BatchSize = 500
	}
	if o.Interval <= 0 {
		o.Interval = time.Second
	}
	if o.BodyQueueBytes <= 0 {
		o.BodyQueueBytes = 256 << 20
	}
	return &Recorder{o: o, ch: make(chan entry, o.QueueSize), logCh: make(chan db.RequestRow, o.QueueSize),
		totals: map[spendKey]*db.SpendRow{}, done: make(chan struct{})}
}

// LoadSpend seeds the in-memory totals for the current month.
func (r *Recorder) LoadSpend(month string) error {
	rows, err := r.o.DB.LoadSpend(month)
	if err != nil {
		return err
	}
	usd := map[string]float64{}
	for _, row := range rows {
		row := row
		r.totals[spendKey{row.KeyID, month}] = &row
		usd[row.KeyID] = row.CostUSD
	}
	r.o.Limits.LoadSpend(month, usd)
	return nil
}

// Submit queues a row and, if body is not nil, the request's bodies. It
// never blocks: when the queue is full the row is dropped and counted.
// Losing a log row is better than slowing a request.
//
// Bodies go only to the database, never to the log line on stdout. When
// the bodies already queued pass BodyQueueBytes, the bodies are dropped
// and counted but the row is still queued.
func (r *Recorder) Submit(row db.RequestRow, body *db.BodyRow) bool {
	if r.o.Log != nil {
		select {
		case r.logCh <- row:
		default:
			r.logDropped.Add(1)
		}
	}
	if body != nil {
		n := bodySize(body)
		if r.bodyBytes.Add(n) > r.o.BodyQueueBytes {
			r.bodyBytes.Add(-n)
			r.bodyDropped.Add(1)
			body = nil
		}
	}
	select {
	case r.ch <- entry{row, body}:
		return true
	default:
		if body != nil {
			r.bodyBytes.Add(-bodySize(body))
			r.bodyDropped.Add(1)
		}
		r.dropped.Add(1)
		return false
	}
}

func bodySize(b *db.BodyRow) int64 { return int64(len(b.Request) + len(b.Response)) }

// BodyDropped returns how many requests' bodies were not stored because
// the queue held too many body bytes or was full.
func (r *Recorder) BodyDropped() int64 { return r.bodyDropped.Load() }

// Dropped returns how many rows were lost because the queue was full.
func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Written returns how many rows reached the database.
func (r *Recorder) Written() int64 { return r.written.Load() }

// QueueLen returns the current queue length.
func (r *Recorder) QueueLen() int { return len(r.ch) }

// LogDropped returns how many log lines were lost because stdout was
// not keeping up.
func (r *Recorder) LogDropped() int64 { return r.logDropped.Load() }

// writeLogs prints one JSON line per request until the log queue is closed.
// Rows hold metadata only: never the prompt, the response, or a key secret.
func (r *Recorder) writeLogs(done chan<- struct{}) {
	defer close(done)
	for row := range r.logCh {
		b, _ := json.Marshal(row)
		r.o.Log.Write(append(b, '\n'))
	}
}

// Run writes batches until ctx is done, then drains what is queued.
func (r *Recorder) Run(ctx context.Context) {
	defer close(r.done)
	if r.o.Log != nil {
		logDone := make(chan struct{})
		go r.writeLogs(logDone)
		defer func() {
			close(r.logCh)
			select { // flush what is queued, but never hang shutdown on stdout
			case <-logDone:
			case <-time.After(2 * time.Second):
			}
		}()
	}
	t := time.NewTicker(r.o.Interval)
	defer t.Stop()
	batch := make([]entry, 0, r.o.BatchSize)
	for {
		select {
		case e := <-r.ch:
			batch = append(batch, e)
			if len(batch) >= r.o.BatchSize {
				batch = r.flush(batch)
			}
		case <-t.C:
			batch = r.flush(batch)
		case <-ctx.Done():
			for {
				select {
				case e := <-r.ch:
					batch = append(batch, e)
					if len(batch) >= r.o.BatchSize {
						batch = r.flush(batch)
					}
				default:
					r.flush(batch)
					return
				}
			}
		}
	}
}

// Wait blocks until Run has returned.
func (r *Recorder) Wait() { <-r.done }

func (r *Recorder) flush(batch []entry) []entry {
	if len(batch) == 0 {
		return batch
	}
	rows := make([]db.RequestRow, 0, len(batch))
	var bodies []db.BodyRow
	var bodyBytes int64
	for _, e := range batch {
		rows = append(rows, e.row)
		if e.body != nil {
			bodies = append(bodies, *e.body)
			bodyBytes += bodySize(e.body)
		}
	}
	// The bodies have left the queue: their bytes no longer count against
	// BodyQueueBytes, even if the write below fails.
	defer r.bodyBytes.Add(-bodyBytes)
	// Each row counts toward the month it started in, so the last batch
	// of a month is booked under that month even when it is written after
	// midnight. The current month's totals stay in memory; another month's
	// are read from the database for this batch only.
	current := r.o.Limits.Month() // rolls over by the clock
	dirty := map[spendKey]bool{}
	for _, row := range rows {
		if row.KeyID == "" {
			continue
		}
		k := spendKey{row.KeyID, rowMonth(row, current)}
		s := r.total(k)
		s.InputTokens += int64(row.InputTokens)
		s.OutputTokens += int64(row.OutputTokens)
		s.Requests++
		if k.month != current {
			s.CostUSD += row.CostUSD
		}
		dirty[k] = true
	}
	spend := make([]db.SpendRow, 0, len(dirty))
	for k := range dirty {
		s := r.totals[k]
		if k.month == current {
			// Cost comes from the live counter that budgets check, so the
			// database and the enforcement never disagree.
			s.CostUSD = limits.NanoToUSD(r.o.Limits.Get(k.keyID).Spend.Load())
		}
		spend = append(spend, *s)
	}
	defer func() {
		for k := range r.totals {
			if k.month != current {
				delete(r.totals, k)
			}
		}
	}()
	if err := r.o.DB.WriteBatch(rows, bodies, spend); err != nil {
		slog.Error("usage: write batch", "rows", len(batch), "err", err)
	} else {
		r.written.Add(int64(len(batch)))
	}
	return batch[:0]
}

// total returns the running total for a key and month, reading it from
// the database the first time it is needed.
func (r *Recorder) total(k spendKey) *db.SpendRow {
	if s := r.totals[k]; s != nil {
		return s
	}
	s := &db.SpendRow{KeyID: k.keyID, Month: k.month}
	if rows, err := r.o.DB.LoadSpend(k.month); err == nil {
		for _, row := range rows {
			if row.KeyID == k.keyID {
				*s = row
			}
		}
	} else {
		slog.Error("usage: load spend", "month", k.month, "err", err)
	}
	r.totals[k] = s
	return s
}

// rowMonth is the month a request started in, from its timestamp.
func rowMonth(row db.RequestRow, fallback string) string {
	t, err := time.Parse(db.TimeFormat, row.TS)
	if err != nil {
		return fallback
	}
	return Month(t)
}
