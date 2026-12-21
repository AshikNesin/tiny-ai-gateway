package jobs

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
)

// Upper bounds for what one request may ask for (groot's validation.ts).
const (
	maxRetries      = 100
	maxDelaySeconds = 365 * 24 * 60 * 60
	maxPriority     = 1_000_000
	maxBulkRerun    = 500
	maxListLimit    = 500
)

// RegisterRoutes serves the dashboard API under rt's prefix + /jobs. Every
// route is admin-only: requireSession (auth.Service.RequireSession) signs
// the request in and auth.RequireAdmin refuses a non-admin with 403. It is
// required: the API creates jobs with any handler, rewrites schedules and
// purges the queue.
func (q *Queue) RegisterRoutes(rt *api.Router, requireSession api.Middleware) {
	if requireSession == nil {
		panic("jobs.RegisterRoutes: requireSession is required")
	}
	g := rt.Group("/jobs", requireSession, auth.RequireAdmin)

	g.Post("/", q.createJob)
	g.Post("/bulk-rerun", q.bulkRerun)

	g.Get("/schedule", func(w http.ResponseWriter, r *http.Request) error {
		s, err := q.Schedules(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, s)
	})
	g.Post("/schedule", q.createSchedule)
	g.Delete("/schedule/{jobName}", func(w http.ResponseWriter, r *http.Request) error {
		if err := q.CancelSchedule(r.Context(), r.PathValue("jobName")); err != nil {
			return err
		}
		return api.Send(w, success)
	})

	g.Get("/stats", func(w http.ResponseWriter, r *http.Request) error {
		s, err := q.Stats(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, s)
	})
	g.Get("/available", func(w http.ResponseWriter, r *http.Request) error {
		names, err := q.Available(r.Context())
		if err != nil {
			return err
		}
		return api.Send(w, map[string][]string{"jobs": names})
	})
	g.Delete("/state/{state}", func(w http.ResponseWriter, r *http.Request) error {
		n, err := q.PurgeState(r.Context(), r.PathValue("state"))
		if err != nil {
			return err
		}
		return api.Send(w, map[string]int{"count": n})
	})

	g.Get("/", q.listJobs)

	g.Get("/{jobId}", func(w http.ResponseWriter, r *http.Request) error {
		id := r.PathValue("jobId")
		job, err := q.Get(r.Context(), id)
		if err != nil {
			return err
		}
		if job == nil {
			return JobNotFound(id)
		}
		return api.Send(w, job)
	})
	g.Get("/{jobId}/logs", func(w http.ResponseWriter, r *http.Request) error {
		f := api.Fields{}
		query := r.URL.Query()
		afterID := queryInt(query, "afterId", 0, math.MaxInt64, f)
		limit := queryInt(query, "limit", 1, MaxLogs, f)
		if err := f.Err(); err != nil {
			return err
		}
		logs, err := q.Logs(r.Context(), r.PathValue("jobId"), int64(afterID), limit)
		if err != nil {
			return err
		}
		return api.Send(w, logs)
	})
	g.Delete("/{jobId}", q.action(ActionDelete))
	g.Post("/{jobId}/retry", q.action(ActionRetry))
	g.Post("/{jobId}/cancel", q.action(ActionCancel))
	g.Post("/{jobId}/resume", q.action(ActionResume))
	g.Post("/{jobId}/rerun", func(w http.ResponseWriter, r *http.Request) error {
		id, err := q.Rerun(r.Context(), r.PathValue("jobId"))
		if err != nil {
			return err
		}
		return api.Send(w, map[string]string{"newJobId": id})
	})
}

var success = map[string]bool{"success": true}

func (q *Queue) action(a Action) api.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if _, err := q.Apply(r.Context(), r.PathValue("jobId"), a); err != nil {
			return err
		}
		return api.Send(w, success)
	}
}

// Validation messages in zod's words, as groot answers them.
func tooSmallString(f api.Fields, field string) {
	f.Add(field, "Too small: expected string to have >=1 characters")
}

func requiredString(f api.Fields, field string, v *string) string {
	switch {
	case v == nil:
		f.Add(field, "Invalid input: expected string, received undefined")
	case *v == "":
		tooSmallString(f, field)
	default:
		return *v
	}
	return ""
}

// coerceInt reads an optional integer the way z.coerce.number().int() does:
// a JSON number or a numeric string, within lo..hi.
func coerceInt(raw json.RawMessage, field string, lo, hi int, f api.Fields) *int {
	if len(raw) == 0 {
		return nil
	}
	var n float64
	var s string
	switch {
	case json.Unmarshal(raw, &n) == nil:
	case json.Unmarshal(raw, &s) == nil:
		if strings.TrimSpace(s) == "" {
			n = 0
		} else if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			n = v
		} else {
			n = math.NaN()
		}
	case string(raw) == "null":
		return nil
	default:
		n = math.NaN()
	}
	return checkInt(n, field, lo, hi, f)
}

func checkInt(n float64, field string, lo, hi int, f api.Fields) *int {
	switch {
	case math.IsNaN(n):
		f.Add(field, "Invalid input: expected number, received NaN")
	case n != math.Trunc(n) || math.IsInf(n, 0):
		f.Add(field, "Invalid input: expected int, received number")
	case n < float64(lo):
		f.Add(field, fmt.Sprintf("Too small: expected number to be >=%d", lo))
	case n > float64(hi):
		f.Add(field, fmt.Sprintf("Too big: expected number to be <=%d", hi))
	default:
		v := int(n)
		return &v
	}
	return nil
}

// queryInt reads an optional integer query parameter (0 when absent).
func queryInt(query url.Values, key string, lo, hi int, f api.Fields) int {
	if !query.Has(key) {
		return 0
	}
	s := strings.TrimSpace(query.Get(key))
	n := 0.0
	if s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			v = math.NaN()
		}
		n = v
	}
	if v := checkInt(n, key, lo, hi, f); v != nil {
		return *v
	}
	return 0
}

type sendOptionsInput struct {
	RetryLimit        json.RawMessage `json:"retryLimit"`
	RetryDelaySeconds json.RawMessage `json:"retryDelaySeconds"`
	Priority          json.RawMessage `json:"priority"`
	DelaySeconds      json.RawMessage `json:"delaySeconds"`
	SingletonKey      *string         `json:"singletonKey"`
}

type createJobInput struct {
	JobName *string           `json:"jobName"`
	Data    json.RawMessage   `json:"data"`
	Options *sendOptionsInput `json:"options"`

	opts SendOptions
}

func (in *createJobInput) Validate() error {
	f := api.Fields{}
	requiredString(f, "jobName", in.JobName)
	if o := in.Options; o != nil {
		in.opts.RetryLimit = coerceInt(o.RetryLimit, "options.retryLimit", 0, maxRetries, f)
		in.opts.RetryDelaySeconds = coerceInt(o.RetryDelaySeconds, "options.retryDelaySeconds", 0, maxDelaySeconds, f)
		in.opts.Priority = coerceInt(o.Priority, "options.priority", -maxPriority, maxPriority, f)
		if d := coerceInt(o.DelaySeconds, "options.delaySeconds", 0, maxDelaySeconds, f); d != nil {
			in.opts.DelaySeconds = *d
		}
		if o.SingletonKey != nil {
			if *o.SingletonKey == "" {
				tooSmallString(f, "options.singletonKey")
			}
			in.opts.SingletonKey = *o.SingletonKey
		}
	}
	return f.Err()
}

func (q *Queue) createJob(w http.ResponseWriter, r *http.Request) error {
	var in createJobInput
	if err := api.Parse(r, &in); err != nil {
		return err
	}
	id, err := q.Add(r.Context(), *in.JobName, in.Data, in.opts)
	if err != nil {
		return err
	}
	return api.Created(w, struct {
		JobID   string          `json:"jobId"`
		JobName string          `json:"jobName"`
		Data    json.RawMessage `json:"data,omitempty"`
	}{id, *in.JobName, in.Data})
}

type bulkRerunInput struct {
	JobIDs *[]string `json:"jobIds"`
}

func (in *bulkRerunInput) Validate() error {
	f := api.Fields{}
	switch {
	case in.JobIDs == nil:
		f.Add("jobIds", "Invalid input: expected array, received undefined")
	case len(*in.JobIDs) == 0:
		f.Add("jobIds", "Too small: expected array to have >=1 items")
	case len(*in.JobIDs) > maxBulkRerun:
		f.Add("jobIds", fmt.Sprintf("Too big: expected array to have <=%d items", maxBulkRerun))
	default:
		for i, id := range *in.JobIDs {
			if id == "" {
				tooSmallString(f, fmt.Sprintf("jobIds.%d", i))
			}
		}
	}
	return f.Err()
}

func (q *Queue) bulkRerun(w http.ResponseWriter, r *http.Request) error {
	var in bulkRerunInput
	if err := api.Parse(r, &in); err != nil {
		return err
	}
	return api.Send(w, q.RerunMany(r.Context(), *in.JobIDs))
}

type scheduleInput struct {
	JobName *string         `json:"jobName"`
	Cron    *string         `json:"cron"`
	Data    json.RawMessage `json:"data"`
	Options *struct {
		Timezone *string `json:"timezone"`
	} `json:"options"`
}

func (in *scheduleInput) Validate() error {
	f := api.Fields{}
	requiredString(f, "jobName", in.JobName)
	requiredString(f, "cron", in.Cron)
	if in.Options != nil && in.Options.Timezone != nil && *in.Options.Timezone == "" {
		tooSmallString(f, "options.timezone")
	}
	return f.Err()
}

func (q *Queue) createSchedule(w http.ResponseWriter, r *http.Request) error {
	var in scheduleInput
	if err := api.Parse(r, &in); err != nil {
		return err
	}
	tz := ""
	if in.Options != nil && in.Options.Timezone != nil {
		tz = *in.Options.Timezone
	}
	s, err := q.Schedule(r.Context(), *in.JobName, in.Data, *in.Cron, tz)
	if err != nil {
		return err
	}
	return api.Created(w, s)
}

func (q *Queue) listJobs(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	f := api.Fields{}
	o := ListOptions{
		State: query.Get("state"), Name: query.Get("name"), Search: query.Get("search"),
		StartDate: query.Get("startDate"), EndDate: query.Get("endDate"),
		Limit:  queryInt(query, "limit", 1, maxListLimit, f),
		Offset: queryInt(query, "offset", 0, math.MaxInt32, f),
	}
	if err := f.Err(); err != nil {
		return err
	}
	res, err := q.List(r.Context(), o)
	if err != nil {
		return err
	}
	return api.Send(w, res)
}
