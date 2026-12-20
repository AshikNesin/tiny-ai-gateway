package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
)

// JobLogger returns a logger for one job: it writes to the queue's logger
// with jobId and jobName attached, and persists info and above to job_logs
// (whatever the process log level), synchronously, so a row is there before
// the job's state changes. The row's data holds the call's attributes, not
// jobId and jobName.
func (q *Queue) JobLogger(jobID, jobName string) *slog.Logger {
	base := q.log.Handler().WithAttrs([]slog.Attr{slog.String("jobId", jobID), slog.String("jobName", jobName)})
	return slog.New(&jobLogHandler{q: q, base: base, jobID: jobID, jobName: jobName})
}

type jobLogHandler struct {
	q              *Queue
	base           slog.Handler
	jobID, jobName string
	attrs          []slog.Attr
	group          string
}

func (h *jobLogHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelInfo || h.base.Enabled(ctx, l)
}

func (h *jobLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelInfo {
		h.persist(r)
	}
	if h.base.Enabled(ctx, r.Level) {
		return h.base.Handle(ctx, r)
	}
	return nil
}

func (h *jobLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.base = h.base.WithAttrs(attrs)
	c.attrs = append(append([]slog.Attr{}, h.attrs...), h.grouped(attrs)...)
	return &c
}

func (h *jobLogHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.base = h.base.WithGroup(name)
	if c.group != "" {
		c.group += "."
	}
	c.group += name
	return &c
}

// grouped nests attrs under the handler's open groups.
func (h *jobLogHandler) grouped(attrs []slog.Attr) []slog.Attr {
	if h.group == "" {
		return attrs
	}
	parts := strings.Split(h.group, ".")
	out := slog.Attr{Key: parts[len(parts)-1], Value: slog.GroupValue(attrs...)}
	for i := len(parts) - 2; i >= 0; i-- {
		out = slog.Attr{Key: parts[i], Value: slog.GroupValue(out)}
	}
	return []slog.Attr{out}
}

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "error"
	case l >= slog.LevelWarn:
		return "warn"
	case l >= slog.LevelInfo:
		return "info"
	}
	return "debug"
}

func attrValue(v slog.Value) any {
	v = v.Resolve()
	if v.Kind() == slog.KindGroup {
		m := map[string]any{}
		for _, a := range v.Group() {
			m[a.Key] = attrValue(a.Value)
		}
		return m
	}
	if err, ok := v.Any().(error); ok {
		return err.Error()
	}
	return v.Any()
}

func (h *jobLogHandler) persist(r slog.Record) {
	var own []slog.Attr
	r.Attrs(func(a slog.Attr) bool { own = append(own, a); return true })
	data := map[string]any{}
	for _, a := range append(append([]slog.Attr{}, h.attrs...), h.grouped(own)...) {
		if a.Key == "" {
			continue
		}
		data[a.Key] = attrValue(a.Value)
	}
	var raw any
	if len(data) > 0 {
		if b, err := json.Marshal(data); err == nil {
			raw = string(b)
		}
	}
	_, err := h.q.db.ExecContext(context.Background(), `INSERT INTO job_logs (job_id, job_name, level, message, data, timestamp)
		VALUES (?, ?, ?, ?, ?, ?)`, h.jobID, h.jobName, levelName(r.Level), r.Message, raw, h.q.now().UnixMilli())
	if err != nil {
		h.q.log.Error("Failed to persist job log", "err", err, "jobId", h.jobID)
	}
}
