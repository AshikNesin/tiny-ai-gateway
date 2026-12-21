package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The runner. One pass over the queue (a tick): enqueue due schedules,
// recover crashed jobs, claim a batch, run it, clean up. Only one tick runs
// at a time per Queue: a Tick while one runs waits for it and asks for one
// more inline pass after it.

const (
	// HousekeepingInterval is how often housekeeping runs, across processes.
	HousekeepingInterval = 10 * time.Minute
	// housekeepingRecheck is how long to wait after another process held the slot.
	housekeepingRecheck = time.Minute
	// HousekeepingKey is the kv row holding the last housekeeping run.
	HousekeepingKey = "jobs:housekeeping:lastRunAt"
)

// TickOptions shape one tick. The zero value is a full tick.
type TickOptions struct {
	Limit            int  // max jobs to claim; 0: Config.Jobs.BatchSize
	SkipSchedules    bool // do not enqueue due schedules
	SkipHousekeeping bool // do not run periodic cleanup
}

// inlineTick runs what is due now, without schedules or housekeeping.
var inlineTick = TickOptions{SkipSchedules: true, SkipHousekeeping: true}

// TickResult counts what one tick did.
type TickResult struct {
	Scheduled int `json:"scheduled"`
	Claimed   int `json:"claimed"`
	Completed int `json:"completed"`
	Retried   int `json:"retried"`
	Failed    int `json:"failed"`
}

type tickSlot struct {
	done   chan struct{}
	rerun  bool
	result TickResult
	err    error
}

type poller struct {
	stop, done chan struct{}
}

// Tick runs one tick and returns its result. While a tick is running it
// waits for that one instead (returning its result) and asks for one more
// inline pass after it, so a job that became due mid-tick does not wait for
// the next poll. The tick itself is not cancelled with ctx; ctx only stops
// the wait.
func (q *Queue) Tick(ctx context.Context, opts TickOptions) (TickResult, error) {
	q.mu.Lock()
	s := q.cur
	if s != nil {
		s.rerun = true
	} else {
		s = q.launchLocked(opts)
	}
	q.mu.Unlock()
	select {
	case <-s.done:
		return s.result, s.err
	case <-ctx.Done():
		return TickResult{}, ctx.Err()
	}
}

// launchLocked starts a tick in the slot; q.mu is held.
func (q *Queue) launchLocked(opts TickOptions) *tickSlot {
	s := &tickSlot{done: make(chan struct{})}
	q.cur = s
	go func() {
		res, err := q.tick(context.Background(), opts)
		if err != nil {
			q.log.Error("Job tick failed", "err", err)
			q.reportErr(err, map[string]any{"component": "jobs"})
		}
		q.mu.Lock()
		s.result, s.err = res, err
		q.cur = nil
		if s.rerun {
			q.launchLocked(inlineTick)
		}
		q.mu.Unlock()
		close(s.done)
	}()
	return s
}

// Idle returns when no tick is running, including a re-run a tick asked for.
func (q *Queue) Idle() {
	for {
		q.mu.Lock()
		s := q.cur
		q.mu.Unlock()
		if s == nil {
			return
		}
		<-s.done
	}
}

// nudge starts an inline tick for a job that just landed created and due,
// when the queue runs inline and a handler can take it.
func (q *Queue) nudge(job *Job) {
	if !q.cfg.Jobs.Enabled || !q.cfg.Jobs.RunInline {
		return
	}
	if _, ok := q.handler(job.Name); !ok {
		return
	}
	q.mu.Lock()
	if q.cur != nil {
		q.cur.rerun = true
	} else {
		q.launchLocked(inlineTick)
	}
	q.mu.Unlock()
}

// Start polls the queue: one tick now, then one every
// Config.Jobs.PollInterval until Stop or ctx ends. It does nothing when
// Config.Jobs.Enabled is false, and logs an error and does nothing when no
// handler is registered (right only for a process that enqueues but never
// runs jobs). Register handlers first.
func (q *Queue) Start(ctx context.Context) error {
	if !q.cfg.Jobs.Enabled {
		q.log.Info("Jobs disabled: workers not started")
		return nil
	}
	q.mu.Lock()
	if q.poller != nil {
		q.mu.Unlock()
		q.log.Warn("Job workers already running")
		return nil
	}
	if len(q.handlers) == 0 {
		q.mu.Unlock()
		q.log.Error("No job handlers registered: workers NOT started. Register handlers before Start.")
		return nil
	}
	p := &poller{stop: make(chan struct{}), done: make(chan struct{})}
	q.poller = p
	count := len(q.handlers)
	q.mu.Unlock()

	interval := q.cfg.Jobs.PollInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if _, err := q.Tick(ctx, TickOptions{}); err != nil && ctx.Err() != nil {
		return err
	}
	go func() {
		defer close(p.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_, _ = q.Tick(context.Background(), TickOptions{})
			case <-p.stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	q.log.Info("Job workers started", "workerCount", count, "interval", interval.String())
	return nil
}

// Stop stops polling and waits for the in-flight tick; a re-run that tick
// asked for is dropped.
func (q *Queue) Stop() {
	q.mu.Lock()
	p := q.poller
	q.poller = nil
	if q.cur != nil {
		q.cur.rerun = false
	}
	q.mu.Unlock()
	if p != nil {
		close(p.stop)
		<-p.done
	}
	// A poll tick may have started a slot before seeing stop.
	q.mu.Lock()
	if q.cur != nil {
		q.cur.rerun = false
	}
	q.mu.Unlock()
	q.Idle()
}

func (q *Queue) tick(ctx context.Context, opts TickOptions) (TickResult, error) {
	var res TickResult
	now := q.now()

	if !opts.SkipSchedules {
		n, err := q.materializeSchedules(ctx, now)
		res.Scheduled = n
		if err != nil {
			return res, err
		}
	}
	if err := q.recoverStuckJobs(ctx, now); err != nil {
		return res, err
	}

	limit := opts.Limit
	if limit == 0 {
		limit = q.cfg.Jobs.BatchSize
	}
	claimed, err := q.claim(ctx, q.HandlerNames(), limit, now)
	if err != nil {
		return res, err
	}
	res.Claimed = len(claimed)
	for i := range claimed {
		next, err := q.run(ctx, &claimed[i])
		if err != nil {
			return res, err
		}
		switch {
		case next == nil:
			// The job moved on meanwhile (cancelled, deleted, recovered).
		case next.State == StateCompleted:
			res.Completed++
		case next.State == StateCreated:
			res.Retried++
		default:
			res.Failed++
		}
	}

	if !opts.SkipHousekeeping {
		owned, err := q.claimHousekeeping(ctx, now)
		if err != nil {
			return res, err
		}
		if owned {
			if err := q.Housekeeping(ctx); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// materializeSchedules enqueues a job for every schedule due since its last
// fire. A compare-and-set on last_run_at keeps two ticks from enqueuing the
// same fire; fires missed while nothing ticked collapse into one job.
func (q *Queue) materializeSchedules(ctx context.Context, now time.Time) (int, error) {
	schedules, err := q.Schedules(ctx)
	if err != nil {
		return 0, err
	}
	enqueued := 0
	for _, s := range schedules {
		from := s.CreatedAt
		if s.LastRunAt != nil {
			from = *s.LastRunAt
		}
		tz := ""
		if s.Timezone != nil {
			tz = *s.Timezone
		}
		next, ok, err := NextCronRun(s.Cron, from, tz)
		if err != nil {
			q.log.Error("Job schedule has an invalid cron", "name", s.Name, "cron", s.Cron, "err", err)
			continue
		}
		if !ok || next.After(now) {
			continue
		}
		var last any
		if s.LastRunAt != nil {
			last = s.LastRunAt.UnixMilli()
		}
		res, err := q.db.ExecContext(ctx, `UPDATE job_schedules SET last_run_at = ? WHERE name = ? AND last_run_at IS ?`,
			now.UnixMilli(), s.Name, last)
		if err != nil {
			return enqueued, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if _, err := q.enqueue(ctx, s.Name, s.Data, SendOptions{RunAt: now}); err != nil {
			return enqueued, err
		}
		enqueued++
	}
	return enqueued, nil
}

// recoverStuckJobs times out jobs left active past Config.Jobs.ActiveTimeout
// (their process crashed or hung): the retry policy, as if the handler failed.
func (q *Queue) recoverStuckJobs(ctx context.Context, now time.Time) error {
	cutoff := now.Add(-q.cfg.Jobs.ActiveTimeout)
	stuck, err := q.queryJobs(ctx, `SELECT `+jobColumns+` FROM jobs WHERE state = 'active' AND started_at < ?`, cutoff.UnixMilli())
	if err != nil {
		return err
	}
	for i := range stuck {
		if _, err := q.failAttempt(ctx, &stuck[i], errors.New(TimeoutError), true, 0); err != nil {
			return err
		}
	}
	return nil
}

var errNoHandler = errors.New("No handler registered")

// run runs one claimed job and records the outcome.
func (q *Queue) run(ctx context.Context, job *Job) (*Job, error) {
	h, ok := q.handler(job.Name)
	if !ok {
		return q.failAttempt(ctx, job, errNoHandler, false, 0)
	}
	logger := q.JobLogger(job.ID, job.Name)
	attempt := job.RetryCount + 1
	var data any
	if len(job.Data) > 0 {
		_ = json.Unmarshal(job.Data, &data)
	}
	logger.Info("Starting job "+job.Name, "data", data, "attempt", attempt)
	jc := &Context{ID: job.ID, Name: job.Name, Data: rawOrNull(job.Data), Attempt: attempt, Logger: logger}
	start := time.Now()
	err := runHandler(ctx, h, jc)
	duration := time.Since(start)
	if err != nil {
		return q.failAttempt(ctx, job, err, false, duration)
	}
	logger.Info(fmt.Sprintf("Job %s completed", job.Name), "duration", fmt.Sprintf("%dms", duration.Milliseconds()))
	return q.succeed(ctx, job, jc.Output)
}

func runHandler(ctx context.Context, h Handler, jc *Context) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return h(ctx, jc)
}

// claimHousekeeping reports whether this tick owns the housekeeping slot:
// one compare-and-set kv claim per HousekeepingInterval across processes;
// the in-memory check spares a query on most ticks.
func (q *Queue) claimHousekeeping(ctx context.Context, now time.Time) (bool, error) {
	if now.Before(q.nextHousekeeping) {
		return false, nil
	}
	owned, err := q.kv.Claim(ctx, HousekeepingKey, HousekeepingInterval)
	if err != nil {
		return false, err
	}
	if owned {
		q.nextHousekeeping = now.Add(HousekeepingInterval)
	} else {
		q.nextHousekeeping = now.Add(housekeepingRecheck)
	}
	return owned, nil
}

// Housekeeping deletes completed and cancelled jobs whose completed_at is
// older than Config.Jobs.KeepCompletedDays, with their logs, and expired kv
// entries. Failed jobs stay until purged.
func (q *Queue) Housekeeping(ctx context.Context) error {
	cutoff := q.now().AddDate(0, 0, -q.cfg.Jobs.KeepCompletedDays)
	if _, err := q.deleteJobsWhere(ctx, `state IN ('completed', 'cancelled') AND completed_at < ?`, cutoff.UnixMilli()); err != nil {
		return err
	}
	_, err := q.kv.PurgeExpired(ctx)
	return err
}
