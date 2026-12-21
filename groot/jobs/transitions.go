package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
)

// Transitions: every write that creates a job row or moves one between
// states. enqueue is the only insert into jobs; each state change is one
// compare-and-set UPDATE … RETURNING, so no transaction is needed and a
// racing writer is never overwritten. Every event that lands a job in
// created with run_at ≤ now nudges the inline tick.

// MaxRetryDelay caps the retry backoff.
const MaxRetryDelay = 24 * time.Hour

// TimeoutError is the error stored on a job that timed out while active.
const TimeoutError = "Timed out while active"

// Error codes this package answers with.
const (
	CodeJobNotFound         = "JOB_NOT_FOUND"
	CodeJobActionNotAllowed = "JOB_ACTION_NOT_ALLOWED"
	CodeJobNameInvalid      = "JOB_NAME_INVALID"
	CodeScheduleValidation  = "JOB_SCHEDULE_VALIDATION_ERROR"
)

const (
	deleteLogsChunk = 500
	jobColumns      = `id, name, data, state, priority, retry_limit, retry_count, retry_delay, run_at, started_at, completed_at, created_at, output, error, singleton_key`
	scheduleColumns = `name, cron, data, timezone, last_run_at, created_at, updated_at`
	logColumns      = `id, job_id, job_name, level, message, data, timestamp`
)

// JobNotFound is the 404 for an unknown job id.
func JobNotFound(id string) *api.Error {
	return api.NewError(http.StatusNotFound, CodeJobNotFound, "Job not found: "+id)
}

// ActionNotAllowed is the 400 for an action the job's state does not allow.
func ActionNotAllowed(action Action, state State) *api.Error {
	from := make([]string, len(AllowedFrom[action]))
	for i, s := range AllowedFrom[action] {
		from[i] = string(s)
	}
	return api.NewError(http.StatusBadRequest, CodeJobActionNotAllowed,
		fmt.Sprintf("Cannot %s a %s job (allowed from: %s)", action, state, strings.Join(from, ", ")))
}

func assertJobName(name string) error {
	if name == "" {
		return api.NewError(http.StatusBadRequest, CodeJobNameInvalid, "Invalid job name: "+name)
	}
	return nil
}

type scanner interface{ Scan(...any) error }

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64)
	return &t
}

func strPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func rawJSON(v sql.NullString) json.RawMessage {
	if !v.Valid {
		return nil
	}
	return json.RawMessage(v.String)
}

func scanJob(row scanner) (Job, error) {
	var j Job
	var data, output, errMsg, key sql.NullString
	var started, completed sql.NullInt64
	var runAt, created int64
	err := row.Scan(&j.ID, &j.Name, &data, &j.State, &j.Priority, &j.RetryLimit, &j.RetryCount, &j.RetryDelay,
		&runAt, &started, &completed, &created, &output, &errMsg, &key)
	j.Data, j.Output, j.Error, j.SingletonKey = rawJSON(data), rawJSON(output), strPtr(errMsg), strPtr(key)
	j.RunAt, j.CreatedAt = time.UnixMilli(runAt), time.UnixMilli(created)
	j.StartedAt, j.CompletedAt = msPtr(started), msPtr(completed)
	return j, err
}

func scanSchedule(row scanner) (Schedule, error) {
	var s Schedule
	var data, tz sql.NullString
	var last sql.NullInt64
	var created, updated int64
	err := row.Scan(&s.Name, &s.Cron, &data, &tz, &last, &created, &updated)
	s.Data, s.Timezone, s.LastRunAt = rawJSON(data), strPtr(tz), msPtr(last)
	s.CreatedAt, s.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return s, err
}

func (q *Queue) queryJobs(ctx context.Context, query string, args ...any) ([]Job, error) {
	rows, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (q *Queue) queryJob(ctx context.Context, query string, args ...any) (*Job, error) {
	jobs, err := q.queryJobs(ctx, query, args...)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

// Get returns the job with id, or nil when there is none.
func (q *Queue) Get(ctx context.Context, id string) (*Job, error) {
	return q.queryJob(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id)
}

// deleteJobsWhere deletes the jobs where matches, with their logs, and
// returns them. Every job delete goes through here, so no path leaves
// orphaned log rows.
func (q *Queue) deleteJobsWhere(ctx context.Context, where string, args ...any) ([]Job, error) {
	deleted, err := q.queryJobs(ctx, `DELETE FROM jobs WHERE `+where+` RETURNING `+jobColumns, args...)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(deleted))
	for i, j := range deleted {
		ids[i] = j.ID
	}
	return deleted, q.deleteLogs(ctx, ids)
}

// deleteLogs deletes the job_logs rows of the given jobs.
func (q *Queue) deleteLogs(ctx context.Context, ids []string) error {
	for start := 0; start < len(ids); start += deleteLogsChunk {
		chunk := ids[start:min(start+deleteLogsChunk, len(ids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if _, err := q.db.ExecContext(ctx, `DELETE FROM job_logs WHERE job_id IN (`+placeholders(len(chunk))+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// SendOptions are Add's options. Nil pointers take the defaults.
type SendOptions struct {
	RetryLimit        *int      // retries after the first failure; default Config.Jobs.RetryLimit
	RetryDelaySeconds *int      // base delay between retries, doubling per attempt; default Config.Jobs.RetryDelay
	Priority          *int      // higher runs first; default 0
	DelaySeconds      int       // delay the first run
	RunAt             time.Time // absolute alternative to DelaySeconds (zero: unset)
	SingletonKey      string    // at most one created/active job per name + key
}

// Int returns &v, for SendOptions.
func Int(v int) *int { return &v }

func marshalData(data any) (any, error) {
	switch d := data.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		if len(d) == 0 || string(d) == "null" {
			return nil, nil
		}
		return string(d), nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("job data is not JSON: %w", err)
	}
	if string(raw) == "null" {
		return nil, nil
	}
	return string(raw), nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// enqueue inserts a created job and returns it; with a SingletonKey that a
// created or active job of the same name holds, it returns that job.
func (q *Queue) enqueue(ctx context.Context, name string, data any, o SendOptions) (*Job, error) {
	if err := assertJobName(name); err != nil {
		return nil, err
	}
	payload, err := marshalData(data)
	if err != nil {
		return nil, err
	}
	holder := func() (*Job, error) {
		if o.SingletonKey == "" {
			return nil, nil
		}
		return q.queryJob(ctx, `SELECT `+jobColumns+` FROM jobs WHERE name = ? AND singleton_key = ?
			AND state IN ('created', 'active') LIMIT 1`, name, o.SingletonKey)
	}
	// A fast path; jobs_singleton_idx is what keeps the rule under races.
	if existing, err := holder(); err != nil || existing != nil {
		return existing, err
	}

	retryLimit := q.cfg.Jobs.RetryLimit
	if o.RetryLimit != nil {
		retryLimit = *o.RetryLimit
	}
	retryDelay := int(q.cfg.Jobs.RetryDelay / time.Second)
	if o.RetryDelaySeconds != nil {
		retryDelay = *o.RetryDelaySeconds
	}
	priority := 0
	if o.Priority != nil {
		priority = *o.Priority
	}
	now := q.now()
	runAt := o.RunAt
	if runAt.IsZero() {
		runAt = now.Add(time.Duration(o.DelaySeconds) * time.Second)
	}
	job, err := q.queryJob(ctx, `INSERT INTO jobs (id, name, data, state, priority, retry_limit, retry_count, retry_delay, run_at, created_at, singleton_key)
		VALUES (?, ?, ?, 'created', ?, ?, 0, ?, ?, ?, ?) RETURNING `+jobColumns,
		newUUID(), name, payload, priority, retryLimit, retryDelay, runAt.UnixMilli(), now.UnixMilli(), nullable(o.SingletonKey))
	if err != nil {
		// Another enqueue won the race for this key: its job is the one to return.
		if o.SingletonKey != "" && strings.Contains(err.Error(), "UNIQUE constraint failed") {
			if winner, herr := holder(); herr == nil && winner != nil {
				return winner, nil
			}
		}
		return nil, err
	}
	q.log.Info("Job queued", "jobId", job.ID, "name", name)
	return q.landed(job), nil
}

// landed nudges the inline tick when job is created and due.
func (q *Queue) landed(job *Job) *Job {
	if job != nil && job.State == StateCreated && !job.RunAt.After(q.now()) {
		q.nudge(job)
	}
	return job
}

// set is the SET clause of one transition.
type set struct {
	cols []string
	args []any
}

func (s *set) add(col string, v any) *set {
	s.cols = append(s.cols, col+" = ?")
	s.args = append(s.args, v)
	return s
}

func (s *set) sql() string { return strings.Join(s.cols, ", ") }

// toCreated is what every move back to created writes: a queued job has
// neither started nor finished this attempt.
func toCreated(runAt time.Time) *set {
	return (&set{}).add("state", string(StateCreated)).add("run_at", runAt.UnixMilli()).
		add("started_at", nil).add("completed_at", nil)
}

// RetryDelayFor is the retry policy's backoff before retry number
// retryCount+1: retryDelaySeconds × 2^retryCount, capped at MaxRetryDelay.
func RetryDelayFor(retryDelaySeconds, retryCount int) time.Duration {
	d := time.Duration(retryDelaySeconds) * time.Second
	for i := 0; i < retryCount && d < MaxRetryDelay; i++ {
		d *= 2
	}
	return min(d, MaxRetryDelay)
}

// afterFailedAttempt is the retry policy, for a handler failure and a
// timeout alike: while retry_count < retry_limit the job goes back to
// created after the backoff with retry_count + 1; after that it is failed.
func afterFailedAttempt(job *Job, msg string, now time.Time) *set {
	if job.RetryCount < job.RetryLimit {
		return toCreated(now.Add(RetryDelayFor(job.RetryDelay, job.RetryCount))).
			add("retry_count", job.RetryCount+1).add("error", msg)
	}
	return (&set{}).add("state", string(StateFailed)).add("completed_at", now.UnixMilli()).add("error", msg)
}

// operatorUpdate runs retry, resume or cancel as one compare-and-set from
// the states the action is allowed from; when no row changes, a follow-up
// read tells "not found" from "wrong state".
func (q *Queue) operatorUpdate(ctx context.Context, action Action, id string) (*Job, error) {
	now := q.now()
	var s *set
	switch action {
	case ActionRetry:
		s = toCreated(now).add("error", nil)
	case ActionResume:
		s = toCreated(now)
	case ActionCancel:
		s = (&set{}).add("state", string(StateCancelled)).add("completed_at", now.UnixMilli())
	default:
		return nil, fmt.Errorf("jobs: %s is not an in-place action", action)
	}
	allowed := AllowedFrom[action]
	args := append(slices.Clone(s.args), id)
	for _, st := range allowed {
		args = append(args, string(st))
	}
	changed, err := q.queryJob(ctx, `UPDATE jobs SET `+s.sql()+` WHERE id = ? AND state IN (`+placeholders(len(allowed))+`) RETURNING `+jobColumns, args...)
	if err != nil {
		return nil, err
	}
	if changed != nil {
		return q.landed(changed), nil
	}
	job, err := q.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, JobNotFound(id)
	}
	return nil, ActionNotAllowed(action, job.State)
}

// Apply runs one operator action and returns the row it produced: the
// updated job, the deleted row (delete) or the new copy (rerun). An unknown
// id is a 404 (JOB_NOT_FOUND), an action the job's state does not allow a
// 400 (JOB_ACTION_NOT_ALLOWED).
func (q *Queue) Apply(ctx context.Context, id string, action Action) (*Job, error) {
	switch action {
	case ActionDelete:
		deleted, err := q.deleteJobsWhere(ctx, `id = ?`, id)
		if err != nil {
			return nil, err
		}
		if len(deleted) == 0 {
			return nil, JobNotFound(id)
		}
		return &deleted[0], nil
	case ActionRerun:
		job, err := q.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if job == nil {
			return nil, JobNotFound(id)
		}
		if !CanApply(ActionRerun, job.State) {
			return nil, ActionNotAllowed(ActionRerun, job.State)
		}
		return q.enqueue(ctx, job.Name, job.Data, SendOptions{
			Priority: Int(job.Priority), RetryLimit: Int(job.RetryLimit), RetryDelaySeconds: Int(job.RetryDelay),
		})
	default:
		return q.operatorUpdate(ctx, action, id)
	}
}

// finish writes a tick outcome while the claimed attempt is still current
// (still active, same started_at). It returns nil when the job moved on
// meanwhile; a job deleted mid-run takes the logs its handler wrote after
// the delete with it.
func (q *Queue) finish(ctx context.Context, job *Job, s *set) (*Job, error) {
	var started any
	if job.StartedAt != nil {
		started = job.StartedAt.UnixMilli()
	}
	args := append(slices.Clone(s.args), job.ID, started)
	updated, err := q.queryJob(ctx, `UPDATE jobs SET `+s.sql()+` WHERE id = ? AND state = 'active' AND started_at IS ? RETURNING `+jobColumns, args...)
	if err != nil || updated != nil {
		return updated, err
	}
	if still, err := q.Get(ctx, job.ID); err == nil && still == nil {
		return nil, q.deleteLogs(ctx, []string{job.ID})
	}
	return nil, nil
}

func (q *Queue) succeed(ctx context.Context, job *Job, output any) (*Job, error) {
	var out any
	if output != nil {
		if raw, err := json.Marshal(output); err == nil && string(raw) != "null" {
			out = string(raw)
		}
	}
	s := (&set{}).add("state", string(StateCompleted)).add("completed_at", q.now().UnixMilli()).add("output", out).add("error", nil)
	return q.finish(ctx, job, s)
}

// failAttempt is the one failure path, for a handler error and a timeout.
// The error line is persisted before the state changes, so a dashboard that
// sees the new state also sees why; only the writer that wins the
// compare-and-set reports the error.
func (q *Queue) failAttempt(ctx context.Context, job *Job, cause error, timedOut bool, duration time.Duration) (*Job, error) {
	attempt := job.RetryCount + 1
	verb := "failed"
	attrs := []any{"err", cause.Error(), "attempt", attempt}
	if timedOut {
		verb = "timed out"
	} else {
		attrs = append(attrs, "duration", fmt.Sprintf("%dms", duration.Milliseconds()))
	}
	q.JobLogger(job.ID, job.Name).Error("Job "+job.Name+" "+verb, attrs...)
	next, err := q.finish(ctx, job, afterFailedAttempt(job, cause.Error(), q.now()))
	if err != nil || next == nil {
		return nil, err
	}
	q.reportErr(cause, map[string]any{"component": "jobs", "jobName": job.Name, "jobId": job.ID, "attempt": attempt})
	return q.landed(next), nil
}

// claim moves up to limit due created jobs named in names to active,
// highest priority first.
func (q *Queue) claim(ctx context.Context, names []string, limit int, now time.Time) ([]Job, error) {
	if len(names) == 0 || limit <= 0 {
		return nil, nil
	}
	args := []any{now.UnixMilli(), now.UnixMilli()}
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, limit)
	claimed, err := q.queryJobs(ctx, `UPDATE jobs SET state = 'active', started_at = ?
		WHERE state = 'created' AND id IN (
			SELECT id FROM jobs WHERE state = 'created' AND run_at <= ? AND name IN (`+placeholders(len(names))+`)
			ORDER BY priority DESC, run_at ASC, created_at ASC LIMIT ?)
		RETURNING `+jobColumns, args...)
	if err != nil {
		return nil, err
	}
	// RETURNING does not keep the subquery's order.
	slices.SortStableFunc(claimed, func(a, b Job) int {
		if a.Priority != b.Priority {
			return b.Priority - a.Priority
		}
		if c := a.RunAt.Compare(b.RunAt); c != 0 {
			return c
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	return claimed, nil
}
