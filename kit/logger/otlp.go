package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/kit/config"
)

// OTLP log export over HTTP/JSON (groot's logger/otlp.ts).
//
// Off unless OTEL_EXPORTER_OTLP_LOGS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT
// (+ "/v1/logs") is set and OTEL_LOGS_EXPORTER, if set, names otlp and not
// none. Records are queued (2048 at most; overflow is dropped), exported
// in batches of up to 512 every 2 s, and after a failed export batches are
// dropped for a doubling wait (1 s to 60 s) instead of piling up against a
// collector that is down. Headers come from OTEL_EXPORTER_OTLP_HEADERS
// and OTEL_EXPORTER_OTLP_LOGS_HEADERS; the resource's service.name from
// OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES, or the app name.

// Plan is where to export logs.
type Plan struct {
	// URL is the full logs URL.
	URL string
	// Protocol is always "http/json": this port has no protobuf encoder.
	Protocol string
}

const logsPath = "/v1/logs"

// PlanFromEnv decides from the standard OTEL_* variables whether and where
// to export logs. With no plan, reason says why export stays off; it is ""
// when no endpoint is set (the quiet default). getenv reads the variables
// Env does not carry (OTEL_EXPORTER_OTLP_(LOGS_)PROTOCOL); nil is os.Getenv.
func PlanFromEnv(env config.Env, getenv config.Getenv) (plan *Plan, reason string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	u := env.OTLPLogsEndpt
	if u == "" && env.OTLPEndpoint != "" {
		u = strings.TrimRight(env.OTLPEndpoint, "/") + logsPath
	}
	if u == "" {
		return nil, ""
	}
	exporters := env.OTELLogsExport
	if exporters == "" {
		exporters = "otlp"
	}
	names := map[string]bool{}
	for _, n := range strings.Split(exporters, ",") {
		names[strings.ToLower(strings.TrimSpace(n))] = true
	}
	if names["none"] {
		return nil, "OTEL_LOGS_EXPORTER is none, so no logs are exported."
	}
	if !names["otlp"] {
		return nil, fmt.Sprintf("OTEL_LOGS_EXPORTER is %s; only otlp is supported.", env.OTELLogsExport)
	}
	protocol := strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL"))
	if protocol == "" {
		protocol = strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_PROTOCOL"))
	}
	if protocol == "" {
		protocol = "http/json"
	}
	if protocol != "http/json" {
		return nil, fmt.Sprintf("OTLP protocol %s is not supported; use http/json.", protocol)
	}
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Sprintf("The OTLP logs endpoint %q is not an http:// or https:// URL.", u)
	}
	return &Plan{URL: u, Protocol: protocol}, ""
}

// ParseKeyValues parses the OTEL list format "k=v,k2=v2" (values
// percent-decoded), as OTEL_EXPORTER_OTLP_HEADERS and
// OTEL_RESOURCE_ATTRIBUTES use it. Malformed entries are skipped.
func ParseKeyValues(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			continue
		}
		if dk, err := url.PathUnescape(k); err == nil {
			k = dk
		}
		if dv, err := url.PathUnescape(v); err == nil {
			v = dv
		}
		out[k] = v
	}
	return out
}

// ExportOptions configures NewExporter. Every field but ServiceName is
// optional.
type ExportOptions struct {
	// ServiceName is service.name unless OTEL_SERVICE_NAME or
	// OTEL_RESOURCE_ATTRIBUTES sets one (groot: config.app.name).
	ServiceName string
	// Headers go on every export request (see HeadersFromEnv).
	Headers map[string]string
	// ResourceAttributes are OTEL_RESOURCE_ATTRIBUTES, parsed.
	ResourceAttributes map[string]string
	// EnvServiceName is OTEL_SERVICE_NAME; it wins over everything.
	EnvServiceName string

	Client         *http.Client     // default: a client with ExportTimeout
	Now            func() time.Time // default time.Now; drives the backoff
	ExportTimeout  time.Duration    // default 10 s
	ScheduledDelay time.Duration    // default 2 s
	MaxQueueSize   int              // default 2048
	MaxBatchSize   int              // default 512
	// OnError receives export failures (default: dropped silently, since
	// logging them would feed the exporter).
	OnError func(error)
}

// HeadersFromEnv merges OTEL_EXPORTER_OTLP_HEADERS with
// OTEL_EXPORTER_OTLP_LOGS_HEADERS (the logs ones win).
func HeadersFromEnv(env config.Env) map[string]string {
	h := ParseKeyValues(env.OTLPHeaders)
	for k, v := range ParseKeyValues(env.OTLPLogsHeaders) {
		h[k] = v
	}
	return h
}

// Exporter is an slog.Handler that batches records and ships them to an
// OTLP/HTTP collector as JSON. Add it to a Handler with AddForwarder (it
// then sees what the console sees, after redaction), or use it on its own.
type Exporter struct {
	s      *exportState
	prefix string
	bound  []slog.Attr
}

type exportState struct {
	plan     Plan
	opts     ExportOptions
	resource []kv

	mu     sync.Mutex
	queue  []logRecord
	kick   chan struct{}
	done   chan struct{}
	exited chan struct{}
	closed bool
	detach func()

	exportMu sync.Mutex // one export at a time
	failures int
	resumeAt time.Time
}

// NewExporter starts the batch loop for plan.
func NewExporter(plan Plan, opts ExportOptions) *Exporter {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ExportTimeout <= 0 {
		opts.ExportTimeout = 10 * time.Second
	}
	if opts.ScheduledDelay <= 0 {
		opts.ScheduledDelay = 2 * time.Second
	}
	if opts.MaxQueueSize <= 0 {
		opts.MaxQueueSize = 2048
	}
	if opts.MaxBatchSize <= 0 {
		opts.MaxBatchSize = 512
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: opts.ExportTimeout}
	}
	s := &exportState{plan: plan, opts: opts, kick: make(chan struct{}, 1), done: make(chan struct{}), exited: make(chan struct{})}
	s.resource = resourceAttributes(opts)
	go s.loop()
	return &Exporter{s: s}
}

func resourceAttributes(opts ExportOptions) []kv {
	attrs := map[string]string{"service.name": opts.ServiceName}
	for k, v := range opts.ResourceAttributes {
		attrs[k] = v
	}
	if opts.EnvServiceName != "" {
		attrs["service.name"] = opts.EnvServiceName
	}
	out := []kv{{Key: "service.name", Value: anyValue{StringValue: ptr(attrs["service.name"])}}}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		if k != "service.name" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, kv{Key: k, Value: anyValue{StringValue: ptr(attrs[k])}})
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// Plan returns the exporter's plan.
func (e *Exporter) Plan() Plan { return e.s.plan }

// Enabled implements slog.Handler: the parent Handler filters by level.
func (e *Exporter) Enabled(context.Context, slog.Level) bool { return true }

// WithAttrs implements slog.Handler.
func (e *Exporter) WithAttrs(attrs []slog.Attr) slog.Handler {
	n := &Exporter{s: e.s, prefix: e.prefix, bound: append([]slog.Attr{}, e.bound...)}
	for _, a := range attrs {
		n.bound = appendAttr(n.bound, e.prefix, a)
	}
	return n
}

// WithGroup implements slog.Handler.
func (e *Exporter) WithGroup(name string) slog.Handler {
	if name == "" {
		return e
	}
	return &Exporter{s: e.s, prefix: e.prefix + name + ".", bound: e.bound}
}

// Handle implements slog.Handler: it queues the record and never waits on
// the collector. A full queue drops the record.
func (e *Exporter) Handle(ctx context.Context, r slog.Record) error {
	attrs := append([]slog.Attr{}, e.bound...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = appendAttr(attrs, e.prefix, a)
		return true
	})
	rec := toOTLP(r, attrs, RequestID(ctx), e.s.opts.Now())
	s := e.s
	s.mu.Lock()
	if s.closed || len(s.queue) >= s.opts.MaxQueueSize {
		s.mu.Unlock()
		return nil
	}
	s.queue = append(s.queue, rec)
	full := len(s.queue) >= s.opts.MaxBatchSize
	s.mu.Unlock()
	if full {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *exportState) loop() {
	defer close(s.exited)
	t := time.NewTicker(s.opts.ScheduledDelay)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		case <-s.kick:
		}
		_ = s.exportQueued(context.Background(), true)
	}
}

// exportQueued sends what is queued now, in batches. With onlyOne it
// sends at most one batch (the scheduled path).
func (s *exportState) exportQueued(ctx context.Context, onlyOne bool) error {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	var first error
	for {
		s.mu.Lock()
		n := min(len(s.queue), s.opts.MaxBatchSize)
		batch := append([]logRecord(nil), s.queue[:n]...)
		s.queue = s.queue[n:]
		s.mu.Unlock()
		if n == 0 {
			return first
		}
		if err := s.export(ctx, batch); err != nil {
			if first == nil {
				first = err
			}
			if s.opts.OnError != nil {
				s.opts.OnError(err)
			}
		}
		if onlyOne {
			return first
		}
	}
}

// ErrBackingOff is returned for a batch dropped while the collector is in
// its backoff window.
var ErrBackingOff = fmt.Errorf("the collector failed recently; logs are dropped until it is retried")

func (s *exportState) export(ctx context.Context, batch []logRecord) error {
	if s.opts.Now().Before(s.resumeAt) {
		return ErrBackingOff
	}
	err := s.post(ctx, batch)
	if err == nil {
		s.failures = 0
		return nil
	}
	s.failures++
	wait := time.Minute
	if s.failures <= 7 {
		wait = min(time.Minute, time.Second<<(s.failures-1))
	}
	s.resumeAt = s.opts.Now().Add(wait)
	return err
}

func (s *exportState) post(ctx context.Context, batch []logRecord) error {
	body, err := json.Marshal(exportRequest{ResourceLogs: []resourceLogs{{
		Resource:  resource{Attributes: s.resource},
		ScopeLogs: []scopeLogs{{Scope: scope{Name: "groot"}, LogRecords: batch}},
	}}})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.ExportTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.plan.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range s.opts.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.opts.Client.Do(req)
	if err != nil {
		return fmt.Errorf("otlp export: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("otlp export: collector answered %d", res.StatusCode)
	}
	return nil
}

// Flush sends everything queued now and returns the first export error.
func (e *Exporter) Flush(ctx context.Context) error {
	return e.s.exportQueued(ctx, false)
}

// ShutdownWait bounds Shutdown when ctx has no deadline.
const ShutdownWait = 5 * time.Second

// Shutdown stops forwarding (when started by StartExportFromEnv), stops
// the batch loop, and flushes what is queued, waiting at most ctx's
// deadline or ShutdownWait. Safe to call on a nil Exporter and twice.
func (e *Exporter) Shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	s := e.s
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	detach := s.detach
	s.mu.Unlock()
	if detach != nil {
		detach()
	}
	close(s.done)
	<-s.exited
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ShutdownWait)
		defer cancel()
	}
	return s.exportQueued(ctx, false)
}

// StartExportFromEnv starts export to h when the environment asks for it
// and returns nil when it does not (logging a warning when a setting
// keeps it off). getenv reads the OTEL_* variables Env does not carry
// (protocol, OTEL_RESOURCE_ATTRIBUTES); nil is os.Getenv.
func StartExportFromEnv(env config.Env, cfg *config.Config, getenv config.Getenv, h *Handler) *Exporter {
	if getenv == nil {
		getenv = os.Getenv
	}
	log := slog.New(h)
	plan, reason := PlanFromEnv(env, getenv)
	if plan == nil {
		if reason != "" {
			log.Warn(reason)
		}
		return nil
	}
	exp := NewExporter(*plan, ExportOptions{
		ServiceName:        cfg.App.Name,
		EnvServiceName:     env.OTELServiceName,
		ResourceAttributes: ParseKeyValues(getenv("OTEL_RESOURCE_ATTRIBUTES")),
		Headers:            HeadersFromEnv(env),
	})
	exp.s.detach = h.AddForwarder(exp)
	log.Info("Exporting logs over OTLP", "endpoint", withoutCredentials(plan.URL), "protocol", plan.Protocol)
	return exp
}

func withoutCredentials(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.User = nil
	return u.String()
}

// ── OTLP JSON payload ───────────────────────────────────────────────────

type exportRequest struct {
	ResourceLogs []resourceLogs `json:"resourceLogs"`
}

type resourceLogs struct {
	Resource  resource    `json:"resource"`
	ScopeLogs []scopeLogs `json:"scopeLogs"`
}

type resource struct {
	Attributes []kv `json:"attributes"`
}

type scopeLogs struct {
	Scope      scope       `json:"scope"`
	LogRecords []logRecord `json:"logRecords"`
}

type scope struct {
	Name string `json:"name"`
}

type logRecord struct {
	TimeUnixNano         string   `json:"timeUnixNano"`
	ObservedTimeUnixNano string   `json:"observedTimeUnixNano"`
	SeverityNumber       int      `json:"severityNumber"`
	SeverityText         string   `json:"severityText"`
	Body                 anyValue `json:"body"`
	Attributes           []kv     `json:"attributes"`
}

type kv struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}

type anyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
}

// Severity numbers per the OTel log data model.
func severity(l slog.Level) int {
	switch LevelName(l) {
	case "trace":
		return 1
	case "debug":
		return 5
	case "info":
		return 9
	case "warn":
		return 13
	case "error":
		return 17
	}
	return 21
}

// toOTLP turns a record into an OTLP log record: an err or error field
// becomes exception.type / exception.message, and the request id rides
// along as requestId.
func toOTLP(r slog.Record, attrs []slog.Attr, requestID string, now time.Time) logRecord {
	t := r.Time
	if t.IsZero() {
		t = now
	}
	rec := logRecord{
		TimeUnixNano:         strconv.FormatInt(t.UnixNano(), 10),
		ObservedTimeUnixNano: strconv.FormatInt(now.UnixNano(), 10),
		SeverityNumber:       severity(r.Level),
		SeverityText:         strings.ToUpper(LevelName(r.Level)),
		Body:                 anyValue{StringValue: ptr(r.Message)},
		Attributes:           []kv{},
	}
	exception := false
	seen := map[string]bool{}
	for _, a := range attrs {
		v := toData(a.Value)
		if v == nil {
			continue
		}
		if !exception && (a.Key == "err" || a.Key == "error") {
			if m, ok := v.(map[string]any); ok {
				if msg, ok := m["message"].(string); ok {
					exception = true
					if name, ok := m["name"].(string); ok {
						rec.Attributes = append(rec.Attributes, kv{"exception.type", anyValue{StringValue: ptr(name)}})
					}
					rec.Attributes = append(rec.Attributes, kv{"exception.message", anyValue{StringValue: ptr(msg)}})
					if st, ok := m["stack"].(string); ok {
						rec.Attributes = append(rec.Attributes, kv{"exception.stacktrace", anyValue{StringValue: ptr(st)}})
					}
					continue
				}
			}
		}
		seen[a.Key] = true
		rec.Attributes = append(rec.Attributes, kv{a.Key, attributeValue(v)})
	}
	if requestID != "" && !seen["requestId"] {
		rec.Attributes = append(rec.Attributes, kv{"requestId", anyValue{StringValue: ptr(requestID)}})
	}
	return rec
}

func attributeValue(v any) anyValue {
	switch t := v.(type) {
	case string:
		return anyValue{StringValue: ptr(t)}
	case bool:
		return anyValue{BoolValue: ptr(t)}
	case int64:
		return anyValue{IntValue: ptr(strconv.FormatInt(t, 10))}
	case uint64:
		return anyValue{IntValue: ptr(strconv.FormatUint(t, 10))}
	case int:
		return anyValue{IntValue: ptr(strconv.Itoa(t))}
	case float64:
		return anyValue{DoubleValue: ptr(t)}
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return anyValue{IntValue: ptr(strconv.FormatInt(i, 10))}
		}
		if f, err := t.Float64(); err == nil {
			return anyValue{DoubleValue: ptr(f)}
		}
		return anyValue{StringValue: ptr(t.String())}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return anyValue{StringValue: ptr(fmt.Sprint(v))}
	}
	return anyValue{StringValue: ptr(string(raw))}
}
