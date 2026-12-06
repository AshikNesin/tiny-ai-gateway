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
func Month(t time.Time) string { return t.UTC().Format("2006-01") }

// Options configure a Recorder.
type Options struct {
	DB        *db.DB
	Limits    *limits.Registry
	Log       io.Writer // one JSON line per request; nil = no log
	QueueSize int       // default 10000
	BatchSize int       // default 500
	Interval  time.Duration
}

// Recorder receives finished requests on a bounded channel and writes them
// in batches from one goroutine.
//
// Log lines have their own queue and goroutine, so a stalled stdout (a full
// pipe, a slow log shipper) cannot hold up the database, and neither can
// hold up a request.
type Recorder struct {
	o          Options
	ch         chan db.RequestRow
	logCh      chan db.RequestRow
	dropped    atomic.Int64
	logDropped atomic.Int64
	written    atomic.Int64
	totals     map[string]*db.SpendRow // writer goroutine only
	done       chan struct{}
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
	return &Recorder{o: o, ch: make(chan db.RequestRow, o.QueueSize), logCh: make(chan db.RequestRow, o.QueueSize),
		totals: map[string]*db.SpendRow{}, done: make(chan struct{})}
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
		r.totals[row.KeyID] = &row
		usd[row.KeyID] = row.CostUSD
	}
	r.o.Limits.LoadSpend(month, usd)
	return nil
}

// Submit queues a row. It never blocks: when the queue is full the row is
// dropped and counted. Losing a log row is better than slowing a request.
func (r *Recorder) Submit(row db.RequestRow) bool {
	if r.o.Log != nil {
		select {
		case r.logCh <- row:
		default:
			r.logDropped.Add(1)
		}
	}
	select {
	case r.ch <- row:
		return true
	default:
		r.dropped.Add(1)
		return false
	}
}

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
	batch := make([]db.RequestRow, 0, r.o.BatchSize)
	for {
		select {
		case row := <-r.ch:
			batch = append(batch, row)
			if len(batch) >= r.o.BatchSize {
				batch = r.flush(batch)
			}
		case <-t.C:
			batch = r.flush(batch)
		case <-ctx.Done():
			for {
				select {
				case row := <-r.ch:
					batch = append(batch, row)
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

func (r *Recorder) flush(batch []db.RequestRow) []db.RequestRow {
	if len(batch) == 0 {
		return batch
	}
	month := r.o.Limits.Month()
	if m := Month(time.Now()); m != month {
		r.o.Limits.RollMonth(m)
		r.totals = map[string]*db.SpendRow{}
		month = m
	}
	dirty := map[string]bool{}
	for _, row := range batch {
		if row.KeyID == "" {
			continue
		}
		s := r.totals[row.KeyID]
		if s == nil {
			s = &db.SpendRow{KeyID: row.KeyID, Month: month}
			r.totals[row.KeyID] = s
		}
		s.InputTokens += int64(row.InputTokens)
		s.OutputTokens += int64(row.OutputTokens)
		s.Requests++
		dirty[row.KeyID] = true
	}
	spend := make([]db.SpendRow, 0, len(dirty))
	for id := range dirty {
		s := r.totals[id]
		// Cost comes from the live counter that budgets check, so the
		// database and the enforcement never disagree.
		s.CostUSD = limits.NanoToUSD(r.o.Limits.Get(id).Spend.Load())
		spend = append(spend, *s)
	}
	if err := r.o.DB.WriteBatch(batch, spend); err != nil {
		slog.Error("usage: write batch", "rows", len(batch), "err", err)
	} else {
		r.written.Add(int64(len(batch)))
	}
	return batch[:0]
}
