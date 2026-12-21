package logger

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Request is the per-request context (groot's RequestContext): the
// request id, when it started, the fields added to every record logged
// with the request's context, and the breadcrumb trail.
type Request struct {
	ID    string
	Start time.Time

	attrs  []slog.Attr
	mu     sync.Mutex
	crumbs []Breadcrumb
}

// Breadcrumb is one step on a request's trail, attached to error reports
// so a failure shows what led up to it.
type Breadcrumb struct {
	Timestamp string         `json:"timestamp"`
	Category  string         `json:"category"`
	Message   string         `json:"message"`
	Level     string         `json:"level"` // debug | info | warn | error
	Data      map[string]any `json:"data,omitempty"`
}

// MaxBreadcrumbs is how many breadcrumbs a request keeps (the oldest go).
const MaxBreadcrumbs = 50

type requestKey struct{}

// WithRequest returns ctx carrying a request context. Every record logged
// through a Handler with the returned context gets attrs.
func WithRequest(ctx context.Context, id string, start time.Time, attrs ...slog.Attr) (context.Context, *Request) {
	req := &Request{ID: id, Start: start, attrs: attrs}
	return context.WithValue(ctx, requestKey{}, req), req
}

// RequestFrom returns ctx's request context, or nil outside a request.
func RequestFrom(ctx context.Context) *Request {
	if ctx == nil {
		return nil
	}
	req, _ := ctx.Value(requestKey{}).(*Request)
	return req
}

// RequestID returns ctx's request id, or "" outside a request.
func RequestID(ctx context.Context) string {
	if req := RequestFrom(ctx); req != nil {
		return req.ID
	}
	return ""
}

// AddBreadcrumb records a step on the current request's trail; outside a
// request it is dropped. level "" is "info".
func AddBreadcrumb(ctx context.Context, category, message, level string, data map[string]any) {
	req := RequestFrom(ctx)
	if req == nil {
		return
	}
	if level == "" {
		level = "info"
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	req.crumbs = append(req.crumbs, Breadcrumb{
		Timestamp: isoTime(time.Now()), Category: category, Message: message, Level: level, Data: data,
	})
	if len(req.crumbs) > MaxBreadcrumbs {
		req.crumbs = append([]Breadcrumb(nil), req.crumbs[len(req.crumbs)-MaxBreadcrumbs:]...)
	}
}

// Breadcrumbs returns a copy of the current request's trail.
func Breadcrumbs(ctx context.Context) []Breadcrumb {
	req := RequestFrom(ctx)
	if req == nil {
		return nil
	}
	req.mu.Lock()
	defer req.mu.Unlock()
	return append([]Breadcrumb(nil), req.crumbs...)
}
