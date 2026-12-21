// Package jobs is groot's job queue (packages/jobs) in Go. The jobs table
// is the queue: Add inserts a row, Tick claims due rows with one
// UPDATE … RETURNING and runs them in-process. Start polls every
// Config.Jobs.PollInterval; with Config.Jobs.RunInline, any write that
// leaves a job created and due (Add, a retry, a resume, a rerun, a schedule
// fire, a zero-delay retry) starts a tick at once. Every state change is a
// compare-and-set UPDATE, so a racing writer is never overwritten.
//
// Routes (RegisterRoutes; signed-in admins only, as groot's requireSession
// + requireAdmin):
//
//	POST   {prefix}/jobs                    {jobName, data?, options?} → 201 {jobId, jobName, data}
//	POST   {prefix}/jobs/bulk-rerun         {jobIds} → [{jobId, success, newJobId?, error?}]
//	GET    {prefix}/jobs/schedule           schedules, by name
//	POST   {prefix}/jobs/schedule           {jobName, cron, data?, options?: {timezone}} → 201 the schedule
//	DELETE {prefix}/jobs/schedule/{jobName} {success: true}; 404 when there is none
//	GET    {prefix}/jobs/stats              a count for every state
//	GET    {prefix}/jobs/available          {jobs: names seen + registered}
//	DELETE {prefix}/jobs/state/{state}      {count} purged, with their logs
//	GET    {prefix}/jobs                    ?state&name&search&startDate&endDate&limit&offset → {jobs, total}
//	GET    {prefix}/jobs/{jobId}            the job
//	GET    {prefix}/jobs/{jobId}/logs       ?afterId&limit → log rows
//	DELETE {prefix}/jobs/{jobId}            {success: true}
//	POST   {prefix}/jobs/{jobId}/retry      {success: true}  (also /cancel, /resume)
//	POST   {prefix}/jobs/{jobId}/rerun      {newJobId}
//
// Timestamps are Unix milliseconds in the database and ISO strings on the
// wire, as groot's wire types.
package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/kv"
)

// Job is one row of the jobs table. It marshals to groot's wire Job.
type Job struct {
	ID           string
	Name         string
	Data         json.RawMessage // nil: null
	State        State
	Priority     int
	RetryLimit   int
	RetryCount   int
	RetryDelay   int // base delay between retries, seconds
	RunAt        time.Time
	StartedAt    *time.Time
	CompletedAt  *time.Time
	CreatedAt    time.Time
	Output       json.RawMessage // nil: null
	Error        *string
	SingletonKey *string
}

// Schedule is one row of job_schedules: the recurring schedule of a job name.
type Schedule struct {
	Name      string
	Cron      string
	Data      json.RawMessage
	Timezone  *string
	LastRunAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Log is one row of job_logs.
type Log struct {
	ID        int64
	JobID     string
	JobName   *string
	Level     string
	Message   string
	Data      json.RawMessage
	Timestamp time.Time
}

// Stats counts jobs per state; every state is present.
type Stats map[State]int

// BulkRerunResult is one entry of RerunMany's (and POST /bulk-rerun's) answer.
type BulkRerunResult struct {
	JobID    string `json:"jobId"`
	Success  bool   `json:"success"`
	NewJobID string `json:"newJobId,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Context is what a handler receives.
type Context struct {
	ID      string
	Name    string
	Data    json.RawMessage // the payload as JSON (null when none)
	Attempt int             // 1 for the first run, 2 for the first retry, ...
	// Logger writes to the process log and persists info and above to
	// job_logs, which the dashboard shows.
	Logger *slog.Logger
	// Output, when set, is stored as the job's output (if it marshals).
	Output any
}

// Decode unmarshals the payload into v.
func (c *Context) Decode(v any) error {
	if len(c.Data) == 0 {
		return json.Unmarshal([]byte("null"), v)
	}
	return json.Unmarshal(c.Data, v)
}

// Handler runs one job. A returned error (or a panic) is a failed attempt.
type Handler func(ctx context.Context, job *Context) error

// Register registers a handler whose payload is decoded into T first; a
// payload that does not decode fails the attempt.
func Register[T any](q *Queue, name string, fn func(ctx context.Context, job *Context, data T) error) {
	q.Register(name, func(ctx context.Context, job *Context) error {
		var data T
		if err := job.Decode(&data); err != nil {
			return err
		}
		return fn(ctx, job, data)
	})
}

// Options configure a Queue.
type Options struct {
	DB     *sql.DB
	Config *config.Config // Jobs settings, read on every use
	// KV is the store housekeeping claims its slot in and purges; nil: the
	// root kv store over DB.
	KV *kv.Store
	// Now is the clock; nil: time.Now.
	Now func() time.Time
	// Logger is the process logger; nil: slog.Default().
	Logger *slog.Logger
	// ReportError, when set, is called for every failed attempt the queue
	// records and every failed tick (groot's reportError, e.g. Sentry).
	ReportError func(err error, attrs map[string]any)
}

// Queue owns the handler registry, the tick slot, the poller and every write
// to the job tables.
type Queue struct {
	db     *sql.DB
	cfg    *config.Config
	kv     *kv.Store
	now    func() time.Time
	log    *slog.Logger
	report func(error, map[string]any)

	mu       sync.Mutex
	handlers map[string]Handler
	cur      *tickSlot // the running tick, or nil
	poller   *poller

	nextHousekeeping time.Time // when this process next asks for the slot
}

// New returns a queue.
func New(opts Options) *Queue {
	q := &Queue{db: opts.DB, cfg: opts.Config, kv: opts.KV, now: opts.Now, log: opts.Logger,
		report: opts.ReportError, handlers: map[string]Handler{}}
	if q.now == nil {
		q.now = time.Now
	}
	if q.log == nil {
		q.log = slog.Default()
	}
	if q.kv == nil {
		q.kv = kv.New(opts.DB, q.now)
	}
	if q.cfg == nil {
		c := config.Default(config.Env{Mode: "test"})
		q.cfg = &c
	}
	return q
}

// Register registers (or replaces) the handler for name.
func (q *Queue) Register(name string, h Handler) {
	q.mu.Lock()
	q.handlers[name] = h
	q.mu.Unlock()
	q.log.Debug("Job handler registered", "jobName", name)
}

// HandlerNames returns the registered job names, sorted.
func (q *Queue) HandlerNames() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	names := make([]string, 0, len(q.handlers))
	for n := range q.handlers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (q *Queue) handler(name string) (Handler, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	h, ok := q.handlers[name]
	return h, ok
}

func (q *Queue) reportErr(err error, attrs map[string]any) {
	if q.report != nil {
		q.report(err, attrs)
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// isoTime is JavaScript's Date#toISOString.
func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := isoTime(*t)
	return &s
}

func rawOrNull(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("null")
	}
	return r
}

// MarshalJSON writes groot's wire Job.
func (j Job) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID           string          `json:"id"`
		Name         string          `json:"name"`
		Data         json.RawMessage `json:"data"`
		State        State           `json:"state"`
		Priority     int             `json:"priority"`
		RetryLimit   int             `json:"retryLimit"`
		RetryCount   int             `json:"retryCount"`
		RetryDelay   int             `json:"retryDelay"`
		RunAt        string          `json:"runAt"`
		StartedAt    *string         `json:"startedAt"`
		CompletedAt  *string         `json:"completedAt"`
		CreatedAt    string          `json:"createdAt"`
		Output       json.RawMessage `json:"output"`
		Error        *string         `json:"error"`
		SingletonKey *string         `json:"singletonKey"`
	}{j.ID, j.Name, rawOrNull(j.Data), j.State, j.Priority, j.RetryLimit, j.RetryCount, j.RetryDelay,
		isoTime(j.RunAt), isoPtr(j.StartedAt), isoPtr(j.CompletedAt), isoTime(j.CreatedAt),
		rawOrNull(j.Output), j.Error, j.SingletonKey})
}

// MarshalJSON writes groot's wire JobSchedule.
func (s Schedule) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name      string          `json:"name"`
		Cron      string          `json:"cron"`
		Data      json.RawMessage `json:"data"`
		Timezone  *string         `json:"timezone"`
		LastRunAt *string         `json:"lastRunAt"`
		CreatedAt string          `json:"createdAt"`
		UpdatedAt string          `json:"updatedAt"`
	}{s.Name, s.Cron, rawOrNull(s.Data), s.Timezone, isoPtr(s.LastRunAt), isoTime(s.CreatedAt), isoTime(s.UpdatedAt)})
}

// MarshalJSON writes groot's wire JobLog.
func (l Log) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID        int64           `json:"id"`
		JobID     string          `json:"jobId"`
		JobName   *string         `json:"jobName"`
		Level     string          `json:"level"`
		Message   string          `json:"message"`
		Data      json.RawMessage `json:"data"`
		Timestamp string          `json:"timestamp"`
	}{l.ID, l.JobID, l.JobName, l.Level, l.Message, rawOrNull(l.Data), isoTime(l.Timestamp)})
}
