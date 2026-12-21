package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
)

// The queue API (groot's queue.ts and queries.ts). Every job write is a
// transition, so these share the retry policy, the not-found and
// wrong-state errors and the inline-tick nudge.

// Add queues a job and returns its id (the existing one for a held
// SingletonKey). data is marshalled to JSON (a json.RawMessage is stored as
// it is). A due job starts an inline tick when the queue runs inline.
func (q *Queue) Add(ctx context.Context, name string, data any, opts SendOptions) (string, error) {
	job, err := q.enqueue(ctx, name, data, opts)
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// MaxLogs is the most log rows one Logs call returns.
const MaxLogs = 500

func scheduleError(msg string) *api.Error {
	return api.NewError(http.StatusBadRequest, CodeScheduleValidation, "Invalid cron expression: "+msg)
}

// Schedule creates or replaces the recurring schedule for name. Replacing
// keeps last_run_at, so editing a schedule does not re-fire a run it
// already made. timezone is an IANA name; "" is the process's local zone.
// A bad expression or zone is a 400 (JOB_SCHEDULE_VALIDATION_ERROR).
func (q *Queue) Schedule(ctx context.Context, name string, data any, cron, timezone string) (Schedule, error) {
	if err := assertJobName(name); err != nil {
		return Schedule{}, err
	}
	if _, err := ParseCron(cron); err != nil {
		return Schedule{}, scheduleError(err.Error())
	}
	if _, err := loadLocation(timezone); err != nil {
		return Schedule{}, scheduleError(err.Error())
	}
	payload, err := marshalData(data)
	if err != nil {
		return Schedule{}, err
	}
	now := q.now().UnixMilli()
	s, err := scanSchedule(q.db.QueryRowContext(ctx, `INSERT INTO job_schedules (name, cron, data, timezone, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET cron = excluded.cron, data = excluded.data, timezone = excluded.timezone, updated_at = excluded.updated_at
		RETURNING `+scheduleColumns, name, cron, payload, nullable(timezone), now, now))
	if err != nil {
		return Schedule{}, err
	}
	q.log.Info("Job scheduled", "name", name, "cron", cron)
	return s, nil
}

// CancelSchedule deletes the schedule for name; 404 when there is none.
func (q *Queue) CancelSchedule(ctx context.Context, name string) error {
	res, err := q.db.ExecContext(ctx, `DELETE FROM job_schedules WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return api.NotFound("Schedule not found: " + name)
	}
	q.log.Info("Job schedule removed", "name", name)
	return nil
}

// Delete removes a job (any state) with its logs.
func (q *Queue) Delete(ctx context.Context, id string) error {
	_, err := q.Apply(ctx, id, ActionDelete)
	return err
}

// Retry puts a failed or cancelled job back on the queue, error cleared.
// retry_count is kept: a job that used up its retries gets one more attempt.
func (q *Queue) Retry(ctx context.Context, id string) error {
	_, err := q.Apply(ctx, id, ActionRetry)
	return err
}

// Cancel cancels a created or active job (a running handler is not interrupted).
func (q *Queue) Cancel(ctx context.Context, id string) error {
	_, err := q.Apply(ctx, id, ActionCancel)
	return err
}

// Resume puts a cancelled job back on the queue.
func (q *Queue) Resume(ctx context.Context, id string) error {
	_, err := q.Apply(ctx, id, ActionResume)
	return err
}

// Rerun queues a fresh copy of a completed or failed job (same name, data,
// priority and retry settings) and returns the new job's id.
func (q *Queue) Rerun(ctx context.Context, id string) (string, error) {
	job, err := q.Apply(ctx, id, ActionRerun)
	if err != nil {
		return "", err
	}
	return job.ID, nil
}

// RerunMany reruns each job, reporting each outcome; it never fails as a whole.
func (q *Queue) RerunMany(ctx context.Context, ids []string) []BulkRerunResult {
	out := make([]BulkRerunResult, 0, len(ids))
	for _, id := range ids {
		newID, err := q.Rerun(ctx, id)
		if err != nil {
			msg := err.Error()
			var e *api.Error
			if errors.As(err, &e) {
				msg = e.Message
			}
			out = append(out, BulkRerunResult{JobID: id, Error: msg})
			continue
		}
		out = append(out, BulkRerunResult{JobID: id, Success: true, NewJobID: newID})
	}
	return out
}

func invalidState(state string) *api.Error {
	valid := make([]string, len(States))
	for i, s := range States {
		valid[i] = string(s)
	}
	return api.BadRequest(fmt.Sprintf("Invalid job state: %s. Valid states: %s", state, strings.Join(valid, ", ")))
}

// Stats counts jobs per state; every state is present.
func (q *Queue) Stats(ctx context.Context) (Stats, error) {
	stats := Stats{}
	for _, s := range States {
		stats[s] = 0
	}
	rows, err := q.db.QueryContext(ctx, `SELECT state, COUNT(*) FROM jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s State
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		stats[s] = n
	}
	return stats, rows.Err()
}

// Available returns the job names seen in the queue plus every registered
// handler, sorted.
func (q *Queue) Available(ctx context.Context) ([]string, error) {
	seen := map[string]bool{}
	for _, n := range q.HandlerNames() {
		seen[n] = true
	}
	rows, err := q.db.QueryContext(ctx, `SELECT DISTINCT name FROM jobs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		seen[n] = true
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// ListOptions filter List. Zero values do not filter; Limit 0 is 50.
type ListOptions struct {
	State     string
	Name      string
	Search    string // substring of the name or id, case-insensitive
	StartDate string // created at or after (an ISO date or date-time)
	EndDate   string // created at or before
	Limit     int
	Offset    int
}

// ListResult is a page of jobs and the count of every match.
type ListResult struct {
	Jobs  []Job `json:"jobs"`
	Total int   `json:"total"`
}

// parseDate reads a date as JavaScript's Date constructor does for the
// ISO forms the dashboard sends.
func parseDate(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z07:00", "2006-01-02T15:04Z07:00", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// List returns jobs newest first.
func (q *Queue) List(ctx context.Context, o ListOptions) (ListResult, error) {
	var where []string
	var args []any
	if o.State != "" {
		if !ValidState(o.State) {
			return ListResult{}, invalidState(o.State)
		}
		where, args = append(where, "state = ?"), append(args, o.State)
	}
	if o.Name != "" {
		where, args = append(where, "name = ?"), append(args, o.Name)
	}
	if search := strings.TrimSpace(o.Search); search != "" {
		pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(search) + "%"
		where, args = append(where, `(name LIKE ? ESCAPE '\' OR id LIKE ? ESCAPE '\')`), append(args, pattern, pattern)
	}
	if o.StartDate != "" {
		t, ok := parseDate(o.StartDate)
		if !ok {
			return ListResult{}, api.BadRequest("Invalid startDate: " + o.StartDate)
		}
		where, args = append(where, "created_at >= ?"), append(args, t.UnixMilli())
	}
	if o.EndDate != "" {
		t, ok := parseDate(o.EndDate)
		if !ok {
			return ListResult{}, api.BadRequest("Invalid endDate: " + o.EndDate)
		}
		where, args = append(where, "created_at <= ?"), append(args, t.UnixMilli())
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	limit := o.Limit
	if limit <= 0 {
		limit = 50
	}
	jobs, err := q.queryJobs(ctx, `SELECT `+jobColumns+` FROM jobs`+cond+` ORDER BY created_at DESC LIMIT ? OFFSET ?`,
		append(append([]any{}, args...), limit, o.Offset)...)
	if err != nil {
		return ListResult{}, err
	}
	var total int
	if err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs`+cond, args...).Scan(&total); err != nil {
		return ListResult{}, err
	}
	return ListResult{Jobs: jobs, Total: total}, nil
}

// PurgeState deletes every job in state, with their logs, and returns how many.
func (q *Queue) PurgeState(ctx context.Context, state string) (int, error) {
	if !ValidState(state) {
		return 0, invalidState(state)
	}
	deleted, err := q.deleteJobsWhere(ctx, `state = ?`, state)
	return len(deleted), err
}

// Schedules returns every schedule, by name.
func (q *Queue) Schedules(ctx context.Context) ([]Schedule, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT `+scheduleColumns+` FROM job_schedules ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Logs returns a job's log rows with an id above afterID (0: from the
// start), oldest first, at most limit (0: MaxLogs).
func (q *Queue) Logs(ctx context.Context, jobID string, afterID int64, limit int) ([]Log, error) {
	if limit <= 0 {
		limit = MaxLogs
	}
	rows, err := q.db.QueryContext(ctx, `SELECT `+logColumns+` FROM job_logs WHERE job_id = ? AND id > ? ORDER BY id ASC LIMIT ?`,
		jobID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Log{}
	for rows.Next() {
		var l Log
		var name, data sql.NullString
		var ts int64
		if err := rows.Scan(&l.ID, &l.JobID, &name, &l.Level, &l.Message, &data, &ts); err != nil {
			return nil, err
		}
		l.JobName, l.Data, l.Timestamp = strPtr(name), rawJSON(data), time.UnixMilli(ts)
		out = append(out, l)
	}
	return out, rows.Err()
}
