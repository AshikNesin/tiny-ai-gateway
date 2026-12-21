package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/kv"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

// clock is the injected time, shared with tick goroutines.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// t0 is 2026-12-20T10:00:00Z.
var t0 = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

type harness struct {
	db    *sql.DB
	clock *clock
	cfg   *config.Config
	ctx   context.Context
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default(config.Env{Mode: "test"}) // jobs disabled: nothing ticks on its own
	return &harness{db: db, clock: &clock{t: t0}, cfg: &cfg, ctx: context.Background()}
}

func (h *harness) queue() *Queue {
	return New(Options{DB: h.db, Config: h.cfg, Now: h.clock.now, Logger: slog.New(slog.DiscardHandler)})
}

func mustAdd(t *testing.T, q *Queue, name string, data any, o SendOptions) string {
	t.Helper()
	id, err := q.Add(context.Background(), name, data, o)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustGet(t *testing.T, q *Queue, id string) Job {
	t.Helper()
	j, err := q.Get(context.Background(), id)
	if err != nil || j == nil {
		t.Fatalf("get %s: %v %v", id, j, err)
	}
	return *j
}

func mustTick(t *testing.T, q *Queue) TickResult {
	t.Helper()
	r, err := q.Tick(context.Background(), TickOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func logMessages(t *testing.T, q *Queue, id string) []string {
	t.Helper()
	logs, err := q.Logs(context.Background(), id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range logs {
		out = append(out, l.Level+": "+l.Message)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSuccessStoresOutputAndLogs(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	type payload struct {
		To string `json:"to"`
	}
	var seen *Context
	var got payload
	Register(q, "send-email", func(ctx context.Context, job *Context, data payload) error {
		seen, got = job, data
		job.Logger.Info("sending", "to", data.To)
		job.Output = map[string]int{"sent": 1}
		return nil
	})
	id := mustAdd(t, q, "send-email", payload{To: "ada@example.com"}, SendOptions{})

	if r := mustTick(t, q); r != (TickResult{Claimed: 1, Completed: 1}) {
		t.Fatalf("tick = %+v", r)
	}
	if got.To != "ada@example.com" || seen.Attempt != 1 || seen.ID != id {
		t.Fatalf("handler saw %+v %+v", seen, got)
	}
	j := mustGet(t, q, id)
	if j.State != StateCompleted || string(j.Output) != `{"sent":1}` || j.Error != nil ||
		!j.StartedAt.Equal(t0) || !j.CompletedAt.Equal(t0) {
		t.Fatalf("job = %+v", j)
	}
	want := []string{"info: Starting job send-email", "info: sending", "info: Job send-email completed"}
	if msgs := logMessages(t, q, id); !equalStrings(msgs, want) {
		t.Fatalf("logs = %q, want %q", msgs, want)
	}
	logs, _ := q.Logs(h.ctx, id, 0, 0)
	if string(logs[1].Data) != `{"to":"ada@example.com"}` {
		t.Fatalf("log data = %s", logs[1].Data)
	}
	// afterId pages forward.
	if after, _ := q.Logs(h.ctx, id, logs[1].ID, 0); len(after) != 1 || after[0].Message != "Job send-email completed" {
		t.Fatalf("logs after %d = %+v", logs[1].ID, after)
	}
}

func TestFailureRetriesWithBackoffThenFails(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	attempts := []int{}
	q.Register("flaky", func(ctx context.Context, job *Context) error {
		attempts = append(attempts, job.Attempt)
		return errors.New("smtp down")
	})
	var reported []map[string]any
	q.report = func(err error, attrs map[string]any) { reported = append(reported, attrs) }
	id := mustAdd(t, q, "flaky", nil, SendOptions{RetryLimit: Int(2), RetryDelaySeconds: Int(10)})

	// Attempt 1 at 10:00:00 fails: back in 10s × 2^0 = 10s.
	if r := mustTick(t, q); r != (TickResult{Claimed: 1, Retried: 1}) {
		t.Fatalf("tick 1 = %+v", r)
	}
	j := mustGet(t, q, id)
	if j.State != StateCreated || j.RetryCount != 1 || !j.RunAt.Equal(t0.Add(10*time.Second)) ||
		j.Error == nil || *j.Error != "smtp down" || j.StartedAt != nil || j.CompletedAt != nil {
		t.Fatalf("after attempt 1: %+v", j)
	}

	h.clock.set(t0.Add(9 * time.Second))
	if r := mustTick(t, q); r.Claimed != 0 {
		t.Fatalf("claimed before the backoff: %+v", r)
	}

	// Attempt 2 at 10:00:10 fails: back in 10s × 2^1 = 20s, at 10:00:30.
	h.clock.set(t0.Add(10 * time.Second))
	mustTick(t, q)
	j = mustGet(t, q, id)
	if j.State != StateCreated || j.RetryCount != 2 || !j.RunAt.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("after attempt 2: %+v", j)
	}

	// Attempt 3 at 10:00:30 fails with no retries left.
	h.clock.set(t0.Add(30 * time.Second))
	if r := mustTick(t, q); r != (TickResult{Claimed: 1, Failed: 1}) {
		t.Fatalf("tick 3 = %+v", r)
	}
	j = mustGet(t, q, id)
	if j.State != StateFailed || j.RetryCount != 2 || !j.CompletedAt.Equal(t0.Add(30*time.Second)) || *j.Error != "smtp down" {
		t.Fatalf("after attempt 3: %+v", j)
	}
	if !equalStrings(intsToStrings(attempts), []string{"1", "2", "3"}) || len(reported) != 3 {
		t.Fatalf("attempts %v, reported %d", attempts, len(reported))
	}
	failed := 0
	for _, m := range logMessages(t, q, id) {
		if m == "error: Job flaky failed" {
			failed++
		}
	}
	if failed != 3 {
		t.Fatalf("logs = %q", logMessages(t, q, id))
	}

	// retry keeps retry_count: one more attempt, not a fresh set.
	if err := q.Retry(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	j = mustGet(t, q, id)
	if j.State != StateCreated || j.RetryCount != 2 || j.Error != nil || j.CompletedAt != nil {
		t.Fatalf("after retry: %+v", j)
	}
}

func intsToStrings(v []int) []string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = string(rune('0' + n))
	}
	return out
}

func TestPanicIsAFailedAttempt(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	q.Register("boom", func(ctx context.Context, job *Context) error { panic("nil map") })
	id := mustAdd(t, q, "boom", nil, SendOptions{RetryLimit: Int(0)})
	mustTick(t, q)
	if j := mustGet(t, q, id); j.State != StateFailed || *j.Error != "panic: nil map" {
		t.Fatalf("job = %+v", j)
	}
}

// Process A claims a job and hangs; process B, past the active timeout,
// times it out. When A's handler finally returns, its write loses the
// compare-and-set and the retry B scheduled stands.
func TestStuckActiveJobTimesOut(t *testing.T) {
	h := newHarness(t)
	a, b := h.queue(), h.queue()
	release, started := make(chan struct{}), make(chan struct{})
	a.Register("hang", func(ctx context.Context, job *Context) error {
		close(started)
		<-release
		return nil
	})
	id := mustAdd(t, a, "hang", nil, SendOptions{RetryLimit: Int(1), RetryDelaySeconds: Int(60)})

	resA := make(chan TickResult)
	go func() { r, _ := a.Tick(context.Background(), TickOptions{}); resA <- r }()
	<-started

	// The default active timeout is 300s: at 299s the job is left alone.
	h.clock.set(t0.Add(299 * time.Second))
	mustTick(t, b)
	if j := mustGet(t, b, id); j.State != StateActive {
		t.Fatalf("at 299s: %+v", j)
	}
	h.clock.set(t0.Add(301 * time.Second))
	mustTick(t, b)
	j := mustGet(t, b, id)
	if j.State != StateCreated || j.RetryCount != 1 || *j.Error != TimeoutError ||
		!j.RunAt.Equal(t0.Add(361*time.Second)) || j.StartedAt != nil {
		t.Fatalf("after timeout: %+v", j)
	}

	close(release)
	if r := <-resA; r != (TickResult{Claimed: 1}) {
		t.Fatalf("A's tick = %+v, want the success not counted", r)
	}
	if j := mustGet(t, a, id); j.State != StateCreated || j.RetryCount != 1 {
		t.Fatalf("A overwrote B's timeout: %+v", j)
	}
	want := []string{"info: Starting job hang", "error: Job hang timed out", "info: Job hang completed"}
	if msgs := logMessages(t, a, id); !equalStrings(msgs, want) {
		t.Fatalf("logs = %q, want %q", msgs, want)
	}
}

func TestScheduleFiresOnTick(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	h.clock.set(t0.Add(15 * time.Minute)) // created 10:15
	s, err := q.Schedule(h.ctx, "digest", map[string]int{"days": 7}, "0 * * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if s.LastRunAt != nil || !s.CreatedAt.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("schedule = %+v", s)
	}
	countJobs := func() int {
		var n int
		h.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE name = 'digest'`).Scan(&n)
		return n
	}

	h.clock.set(t0.Add(59*time.Minute + 59*time.Second))
	if r := mustTick(t, q); r.Scheduled != 0 || countJobs() != 0 {
		t.Fatalf("fired early: %+v", r)
	}
	h.clock.set(t0.Add(time.Hour)) // 11:00
	if r := mustTick(t, q); r.Scheduled != 1 || countJobs() != 1 {
		t.Fatalf("11:00 tick = %+v, jobs %d", r, countJobs())
	}
	list, _ := q.List(h.ctx, ListOptions{Name: "digest"})
	if j := list.Jobs[0]; string(j.Data) != `{"days":7}` || !j.RunAt.Equal(t0.Add(time.Hour)) || j.RetryLimit != 3 {
		t.Fatalf("scheduled job = %+v", j)
	}
	h.clock.set(t0.Add(time.Hour + 30*time.Second))
	if r := mustTick(t, q); r.Scheduled != 0 {
		t.Fatalf("fired twice in one hour: %+v", r)
	}
	// Missed fires (12:00, 13:00, 14:00) collapse into one job.
	h.clock.set(t0.Add(4*time.Hour + 10*time.Minute))
	if r := mustTick(t, q); r.Scheduled != 1 || countJobs() != 2 {
		t.Fatalf("14:10 tick = %+v, jobs %d", r, countJobs())
	}
	// Replacing the schedule keeps last_run_at.
	s, _ = q.Schedule(h.ctx, "digest", nil, "*/5 * * * *", "")
	if s.LastRunAt == nil || !s.LastRunAt.Equal(t0.Add(4*time.Hour+10*time.Minute)) || s.Cron != "*/5 * * * *" || s.Timezone != nil {
		t.Fatalf("replaced schedule = %+v", s)
	}

	if _, err := q.Schedule(h.ctx, "digest", nil, "61 * * * *", ""); apiCode(err) != CodeScheduleValidation ||
		err.(*api.Error).Message != "Invalid cron expression: minute: 61 is out of range 0-59" {
		t.Fatalf("bad cron: %v", err)
	}
	if _, err := q.Schedule(h.ctx, "digest", nil, "0 * * * *", "Mars/Olympus"); apiCode(err) != CodeScheduleValidation {
		t.Fatalf("bad timezone: %v", err)
	}
}

func apiCode(err error) string {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestHousekeeping(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	q.Register("ok", func(ctx context.Context, job *Context) error { return nil })
	q.Register("bad", func(ctx context.Context, job *Context) error { return errors.New("no") })

	// Finished 8 days ago: completed, failed, cancelled. Finished 6 days ago: completed.
	h.clock.set(t0.AddDate(0, 0, -8))
	oldDone := mustAdd(t, q, "ok", nil, SendOptions{})
	oldFailed := mustAdd(t, q, "bad", nil, SendOptions{RetryLimit: Int(0)})
	oldCancelled := mustAdd(t, q, "later", nil, SendOptions{})
	if err := q.Cancel(h.ctx, oldCancelled); err != nil {
		t.Fatal(err)
	}
	mustTick(t, q) // runs the two jobs and claims the housekeeping slot (nothing old yet)
	h.clock.set(t0.AddDate(0, 0, -6))
	recent := mustAdd(t, q, "ok", nil, SendOptions{})
	q.Tick(h.ctx, TickOptions{SkipHousekeeping: true})

	store := kv.New(h.db, h.clock.now)
	h.clock.set(t0.Add(-time.Hour))
	store.Set(h.ctx, "expired", 1, time.Minute)
	h.clock.set(t0)

	if r := mustTick(t, q); r.Claimed != 0 {
		t.Fatalf("tick = %+v", r)
	}
	for id, want := range map[string]bool{oldDone: false, oldCancelled: false, oldFailed: true, recent: true} {
		j, _ := q.Get(h.ctx, id)
		if (j != nil) != want {
			t.Errorf("job %s kept = %v, want %v", id, j != nil, want)
		}
	}
	if msgs := logMessages(t, q, oldDone); len(msgs) != 0 {
		t.Errorf("logs of a deleted job remain: %q", msgs)
	}
	var n int
	h.db.QueryRow(`SELECT COUNT(*) FROM kv WHERE key = 'expired'`).Scan(&n)
	if n != 0 {
		t.Error("expired kv entry not purged")
	}

	// Housekeeping runs at most every 10 minutes.
	h.clock.set(t0.AddDate(0, 0, -9))
	another := mustAdd(t, q, "ok", nil, SendOptions{})
	q.Tick(h.ctx, TickOptions{SkipHousekeeping: true})
	h.clock.set(t0.Add(9 * time.Minute))
	mustTick(t, q)
	if j, _ := q.Get(h.ctx, another); j == nil {
		t.Fatal("housekeeping ran again within 10 minutes")
	}
	h.clock.set(t0.Add(10 * time.Minute))
	mustTick(t, q)
	if j, _ := q.Get(h.ctx, another); j != nil {
		t.Fatal("housekeeping did not run after 10 minutes")
	}
}

func TestPriorityAndSingleton(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	var order []string
	q.Register("work", func(ctx context.Context, job *Context) error {
		var s string
		job.Decode(&s)
		order = append(order, s)
		return nil
	})
	mustAdd(t, q, "work", "low", SendOptions{})
	mustAdd(t, q, "work", "high", SendOptions{Priority: Int(5)})
	mustAdd(t, q, "work", "later", SendOptions{DelaySeconds: 60})
	first := mustAdd(t, q, "work", "once", SendOptions{SingletonKey: "k"})
	if again := mustAdd(t, q, "work", "twice", SendOptions{SingletonKey: "k"}); again != first {
		t.Fatalf("singleton key gave a second job %s", again)
	}
	mustTick(t, q)
	if !equalStrings(order, []string{"high", "low", "once"}) {
		t.Fatalf("order = %v", order)
	}
	// Once the holder finished, the key is free again.
	if next := mustAdd(t, q, "work", "thrice", SendOptions{SingletonKey: "k"}); next == first {
		t.Fatal("finished job still holds the singleton key")
	}
}

func TestOperatorActions(t *testing.T) {
	h := newHarness(t)
	q := h.queue()
	q.Register("ok", func(ctx context.Context, job *Context) error { return nil })
	id := mustAdd(t, q, "ok", json.RawMessage(`{"a":1}`), SendOptions{Priority: Int(3), RetryLimit: Int(7)})
	mustTick(t, q)

	err := q.Cancel(h.ctx, id)
	if apiCode(err) != CodeJobActionNotAllowed || err.(*api.Error).Message != "Cannot cancel a completed job (allowed from: created, active)" {
		t.Fatalf("cancel completed: %v", err)
	}
	if err := q.Resume(h.ctx, "nope"); apiCode(err) != CodeJobNotFound {
		t.Fatalf("resume unknown: %v", err)
	}
	newID, err := q.Rerun(h.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	n := mustGet(t, q, newID)
	if n.State != StateCreated || string(n.Data) != `{"a":1}` || n.Priority != 3 || n.RetryLimit != 7 || n.RetryCount != 0 {
		t.Fatalf("rerun copy = %+v", n)
	}
	if err := q.Cancel(h.ctx, newID); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, q, newID); j.State != StateCancelled || !j.CompletedAt.Equal(t0) {
		t.Fatalf("cancelled = %+v", j)
	}
	if err := q.Resume(h.ctx, newID); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, q, newID); j.State != StateCreated || j.CompletedAt != nil {
		t.Fatalf("resumed = %+v", j)
	}
	if err := q.Delete(h.ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := q.Delete(h.ctx, id); apiCode(err) != CodeJobNotFound {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestInlineTickOnEnqueue(t *testing.T) {
	h := newHarness(t)
	h.cfg.Jobs.Enabled, h.cfg.Jobs.RunInline = true, true
	q := h.queue()
	q.Register("ok", func(ctx context.Context, job *Context) error { return nil })
	id := mustAdd(t, q, "ok", nil, SendOptions{})
	q.Idle()
	if j := mustGet(t, q, id); j.State != StateCompleted {
		t.Fatalf("inline tick did not run the job: %+v", j)
	}
	// No handler: no nudge, the job waits.
	other := mustAdd(t, q, "unhandled", nil, SendOptions{})
	q.Idle()
	if j := mustGet(t, q, other); j.State != StateCreated {
		t.Fatalf("unhandled job = %+v", j)
	}
	// RunInline off: the job waits for a tick.
	h.cfg.Jobs.RunInline = false
	waiting := mustAdd(t, q, "ok", nil, SendOptions{})
	q.Idle()
	if j := mustGet(t, q, waiting); j.State != StateCreated {
		t.Fatalf("ran without RunInline: %+v", j)
	}
}

func TestStartPollsUntilStop(t *testing.T) {
	h := newHarness(t)
	h.cfg.Jobs.Enabled, h.cfg.Jobs.RunInline = true, false
	h.cfg.Jobs.PollInterval = 5 * time.Millisecond
	q := h.queue()
	q.Register("ok", func(ctx context.Context, job *Context) error { return nil })
	if err := q.Start(h.ctx); err != nil {
		t.Fatal(err)
	}
	id := mustAdd(t, q, "ok", nil, SendOptions{})
	deadline := time.Now().Add(5 * time.Second)
	for mustGet(t, q, id).State != StateCompleted {
		if time.Now().After(deadline) {
			t.Fatal("poller never ran the job")
		}
		time.Sleep(5 * time.Millisecond)
	}
	q.Stop()
	after := mustAdd(t, q, "ok", nil, SendOptions{})
	time.Sleep(30 * time.Millisecond)
	if j := mustGet(t, q, after); j.State != StateCreated {
		t.Fatalf("ran after Stop: %+v", j)
	}
}
