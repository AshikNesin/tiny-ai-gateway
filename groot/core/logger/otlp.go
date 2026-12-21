package logger

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// OTLP log export over HTTP (groot's logger/otlp.ts, which uses
// @opentelemetry/exporter-logs-otlp-proto and -http).
//
// Off unless OTEL_EXPORTER_OTLP_LOGS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT
// (+ "/v1/logs") is set and OTEL_LOGS_EXPORTER, if set, names otlp and not
// none. The body is protobuf by default, or JSON with
// OTEL_EXPORTER_OTLP_(LOGS_)PROTOCOL=http/json; gzip with
// OTEL_EXPORTER_OTLP_(LOGS_)COMPRESSION=gzip.
//
// Records are queued (2048 at most; overflow is dropped) and exported in
// batches of up to 512 every 2 s. A 429, 502, 503 or 504, or a refused or
// reset connection, is retried up to 5 times within the 10 s export
// timeout, after Retry-After or a jittered 1 s ×1.5 backoff (at most 5 s),
// as the OpenTelemetry JS exporter does. After a failed export batches are
// dropped for a doubling wait (1 s to 60 s) instead of piling up against a
// collector that is down.
//
// Headers come from OTEL_EXPORTER_OTLP_HEADERS and
// OTEL_EXPORTER_OTLP_LOGS_HEADERS, TLS files from
// OTEL_EXPORTER_OTLP_(LOGS_)CERTIFICATE, _CLIENT_CERTIFICATE and
// _CLIENT_KEY, and the resource from OTEL_RESOURCE_ATTRIBUTES and
// OTEL_SERVICE_NAME over the app name.

// OTLP protocols, the default first.
const (
	ProtocolProtobuf = "http/protobuf"
	ProtocolJSON     = "http/json"
)

// Plan is where to export logs.
type Plan struct {
	// URL is the full logs URL.
	URL string
	// Protocol is ProtocolProtobuf or ProtocolJSON.
	Protocol string
}

const logsPath = "/v1/logs"

// PlanFromEnv decides from the standard OTEL_* variables whether and where
// to export logs. With no plan, reason says why export stays off; it is ""
// when no endpoint is set (the quiet default). getenv reads the variables
// Env does not carry (OTEL_EXPORTER_OTLP_(LOGS_)PROTOCOL); nil is os.Getenv.
// An empty variable counts as unset.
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
	protocol := getenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL")
	if protocol == "" {
		protocol = getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	if protocol == "" {
		protocol = ProtocolProtobuf
	}
	if protocol != ProtocolProtobuf && protocol != ProtocolJSON {
		return nil, fmt.Sprintf("OTLP protocol %s is not supported; use %s or %s.", protocol, ProtocolProtobuf, ProtocolJSON)
	}
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Sprintf("The OTLP logs endpoint %q is not an http:// or https:// URL.", u)
	}
	return &Plan{URL: u, Protocol: protocol}, ""
}

// ParseKeyValues parses OTEL_EXPORTER_OTLP_(LOGS_)HEADERS ("k=v,k2=v2") as
// the OpenTelemetry JS SDK does (parseKeyPairsIntoRecord): anything after
// ";" in an entry is ignored, keys and values are trimmed and
// percent-decoded, and an entry with an empty key or value or a bad
// escape is skipped.
func ParseKeyValues(s string) map[string]string {
	out := map[string]string{}
	for _, entry := range strings.Split(s, ",") {
		pair, _, _ := strings.Cut(entry, ";")
		i := strings.Index(pair, "=")
		if i <= 0 {
			continue
		}
		k, v := strings.TrimSpace(pair[:i]), strings.TrimSpace(pair[i+1:])
		if k == "" || v == "" {
			continue
		}
		dk, okK := decodeIfEncoded(k)
		dv, okV := decodeIfEncoded(v)
		if !okK || !okV {
			continue
		}
		out[dk] = dv
	}
	return out
}

func decodeIfEncoded(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return s, true
	}
	return decodeURIComponent(s)
}

// decodeURIComponent fails, as JavaScript's does, on a bad escape or on
// escapes that are not UTF-8.
func decodeURIComponent(s string) (string, bool) {
	d, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(d) {
		return "", false
	}
	return d, true
}

// parseResourceAttributes parses OTEL_RESOURCE_ATTRIBUTES as the
// OpenTelemetry JS SDK does (ResourceAttributesEnvDetector): entries
// "k=v", trimmed and percent-decoded, in order, a repeated key keeping
// its first place and last value. Any bad entry (not exactly one "=", an
// empty key, a bad escape, more than 255 characters) discards the whole
// variable, as the spec asks.
func parseResourceAttributes(raw string) []kv {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []kv
	at := map[string]int{}
	for _, entry := range strings.Split(raw, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		parts := strings.Split(entry, "=")
		if len(parts) != 2 {
			return nil
		}
		k, v := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if k == "" {
			return nil
		}
		dk, okK := decodeURIComponent(k)
		dv, okV := decodeURIComponent(v)
		if !okK || !okV || jsLength(dk) > 255 || jsLength(dv) > 255 {
			return nil
		}
		out = setAttr(out, at, dk, stringValue(dv))
	}
	return out
}

// jsLength is a string's JavaScript length (UTF-16 code units).
func jsLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// setAttr sets key in an ordered attribute list: a new key goes last, an
// existing one keeps its place and takes the new value (a JavaScript
// object's assignment).
func setAttr(list []kv, at map[string]int, key string, v anyValue) []kv {
	if i, ok := at[key]; ok {
		list[i].Value = v
		return list
	}
	at[key] = len(list)
	return append(list, kv{Key: key, Value: v})
}

// ExportOptions configures NewExporter. Every field but ServiceName is
// optional.
type ExportOptions struct {
	// ServiceName is service.name unless OTEL_SERVICE_NAME or
	// OTEL_RESOURCE_ATTRIBUTES sets one (groot: config.app.name).
	ServiceName string
	// Headers go on every export request (see HeadersFromEnv).
	Headers map[string]string
	// ResourceAttributes is OTEL_RESOURCE_ATTRIBUTES as set.
	ResourceAttributes string
	// EnvServiceName is OTEL_SERVICE_NAME; it wins over everything.
	EnvServiceName string
	// Compression is "gzip" or "" (none).
	Compression string
	// TLS is used for https collectors when Client is nil (see
	// TLSFromEnv); nil uses the system roots.
	TLS *tls.Config

	Client         *http.Client     // default: a client with ExportTimeout
	Now            func() time.Time // default time.Now; drives the backoff
	ExportTimeout  time.Duration    // default 10 s; bounds an export and its retries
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

// CompressionFromEnv reads OTEL_EXPORTER_OTLP_LOGS_COMPRESSION, then
// OTEL_EXPORTER_OTLP_COMPRESSION: "gzip", or "" for none. A value other
// than none or gzip is ignored, as the JS exporter ignores it.
func CompressionFromEnv(getenv config.Getenv) string {
	for _, k := range []string{"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION", "OTEL_EXPORTER_OTLP_COMPRESSION"} {
		switch strings.TrimSpace(getenv(k)) {
		case "gzip":
			return "gzip"
		case "none":
			return ""
		}
	}
	return ""
}

// TLSFromEnv builds the TLS settings from OTEL_EXPORTER_OTLP_(LOGS_)CERTIFICATE
// (trusted roots, replacing the system's), _CLIENT_CERTIFICATE and
// _CLIENT_KEY (PEM files, relative to the working directory); the
// logs-specific variable wins. nil when none is set. A file that cannot be
// read or parsed is skipped, as the JS exporter skips it.
func TLSFromEnv(getenv config.Getenv) *tls.Config {
	read := func(name string) []byte {
		p := strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_LOGS_" + name))
		if p == "" {
			p = strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_" + name))
		}
		if p == "" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		return b
	}
	ca, cert, key := read("CERTIFICATE"), read("CLIENT_CERTIFICATE"), read("CLIENT_KEY")
	if ca == nil && cert == nil && key == nil {
		return nil
	}
	c := &tls.Config{}
	if ca != nil {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM(ca) {
			c.RootCAs = pool
		}
	}
	if cert != nil && key != nil {
		if pair, err := tls.X509KeyPair(cert, key); err == nil {
			c.Certificates = []tls.Certificate{pair}
		}
	}
	return c
}

// Exporter is an slog.Handler that batches records and ships them to an
// OTLP/HTTP collector. Add it to a Handler with AddForwarder (it then sees
// what the console sees, after redaction), or use it on its own.
type Exporter struct {
	s      *exportState
	prefix string
	bound  []slog.Attr
}

type exportState struct {
	plan     Plan
	opts     ExportOptions
	resource []kv

	// Retry pacing; tests replace them.
	sleep  func(ctx context.Context, d time.Duration) error
	jitter func() float64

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
		if opts.TLS != nil {
			t := http.DefaultTransport.(*http.Transport).Clone()
			t.TLSClientConfig = opts.TLS
			opts.Client.Transport = t
		}
	}
	s := &exportState{
		plan: plan, opts: opts, kick: make(chan struct{}, 1), done: make(chan struct{}), exited: make(chan struct{}),
		sleep: sleepCtx, jitter: func() float64 { return rand.Float64()*2*retryJitter - retryJitter },
	}
	s.resource = resourceAttributes(opts)
	go s.loop()
	return &Exporter{s: s}
}

// resourceAttributes merges as groot does,
// resourceFromAttributes({"service.name": app}).merge(envDetector): the
// OTEL_RESOURCE_ATTRIBUTES entries in order, service.name from
// OTEL_SERVICE_NAME in place or appended, then the app's service.name
// if neither set one.
func resourceAttributes(opts ExportOptions) []kv {
	out := parseResourceAttributes(opts.ResourceAttributes)
	at := map[string]int{}
	for i, a := range out {
		at[a.Key] = i
	}
	if strings.TrimSpace(opts.EnvServiceName) != "" {
		out = setAttr(out, at, "service.name", stringValue(opts.EnvServiceName))
	}
	if _, ok := at["service.name"]; !ok {
		out = append(out, kv{Key: "service.name", Value: stringValue(opts.ServiceName)})
	}
	return out
}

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
		records := append([]logRecord(nil), s.queue[:n]...)
		s.queue = s.queue[n:]
		s.mu.Unlock()
		if n == 0 {
			return first
		}
		if err := s.export(ctx, records); err != nil {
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

func (s *exportState) export(ctx context.Context, records []logRecord) error {
	if s.opts.Now().Before(s.resumeAt) {
		return ErrBackingOff
	}
	err := s.post(ctx, records)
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

// The JS exporter's retry policy (otlp-exporter-base retrying-transport.ts).
const (
	retryAttempts   = 5
	retryFirst      = time.Second
	retryMax        = 5 * time.Second
	retryMultiplier = 1.5
	retryJitter     = 0.2
)

// post sends one batch, retrying a retryable failure while the export
// timeout allows.
func (s *exportState) post(ctx context.Context, records []logRecord) error {
	body, contentType, err := s.encode(records)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.ExportTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	next := float64(retryFirst)
	res := s.send(ctx, body, contentType)
	for attempts := retryAttempts; res.retryable && attempts > 0; attempts-- {
		backoff := time.Duration(max(min(next*(1+s.jitter()), float64(retryMax)), 0))
		next *= retryMultiplier
		wait := backoff
		if res.hasRetryAfter {
			wait = res.retryAfter
		}
		if wait > time.Until(deadline) {
			break
		}
		if err := s.sleep(ctx, max(wait, 0)); err != nil {
			break
		}
		res = s.send(ctx, body, contentType)
	}
	return res.err
}

func (s *exportState) encode(records []logRecord) (body []byte, contentType string, err error) {
	b := batch{Resource: s.resource, Scope: "groot", Records: records}
	if s.plan.Protocol == ProtocolJSON {
		body, contentType = b.encodeJSON(), "application/json"
	} else {
		body, contentType = b.encodeProtobuf(), "application/x-protobuf"
	}
	if s.opts.Compression == "gzip" {
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		if _, err := w.Write(body); err != nil {
			return nil, "", err
		}
		if err := w.Close(); err != nil {
			return nil, "", err
		}
		body = z.Bytes()
	}
	return body, contentType, nil
}

type sendResult struct {
	err           error
	retryable     bool
	hasRetryAfter bool
	retryAfter    time.Duration
}

func (s *exportState) send(ctx context.Context, body []byte, contentType string) sendResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.plan.URL, bytes.NewReader(body))
	if err != nil {
		return sendResult{err: err}
	}
	for k, v := range s.opts.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", contentType)
	if s.opts.Compression == "gzip" {
		req.Header.Set("Content-Encoding", "gzip")
	}
	res, err := s.opts.Client.Do(req)
	if err != nil {
		return sendResult{err: fmt.Errorf("otlp export: %w", err), retryable: retryableNetError(err)}
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 200 && res.StatusCode <= 299 {
		return sendResult{}
	}
	out := sendResult{err: fmt.Errorf("otlp export: collector answered %d", res.StatusCode)}
	switch res.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		out.retryable = true
		if v, ok := res.Header["Retry-After"]; ok && len(v) > 0 {
			out.hasRetryAfter = true
			out.retryAfter = parseRetryAfter(v[0], s.opts.Now())
		}
	}
	return out
}

// parseRetryAfter reads Retry-After as the JS exporter does
// (parseRetryAfterToMills): a leading integer is seconds, and zero or less
// means now; otherwise an HTTP date, and a past or unreadable one means now.
func parseRetryAfter(v string, now time.Time) time.Duration {
	if n, ok := leadingInt(v); ok {
		if n > 0 {
			return time.Duration(min(n, math.MaxInt64/int64(time.Second))) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(strings.TrimSpace(v)); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// leadingInt is JavaScript's parseInt(v, 10) when it gives a number.
func leadingInt(v string) (int64, bool) {
	v = strings.TrimLeft(v, " \t\n\r\v\f")
	end := 0
	if end < len(v) && (v[end] == '+' || v[end] == '-') {
		end++
	}
	digits := end
	for end < len(v) && v[end] >= '0' && v[end] <= '9' {
		end++
	}
	if end == digits {
		return 0, false
	}
	n, err := strconv.ParseInt(v[:end], 10, 64)
	if err != nil { // out of range: as large as it gets
		if v[0] == '-' {
			return math.MinInt64, true
		}
		return math.MaxInt64, true
	}
	return n, true
}

// retryableNetError matches the JS exporter's retryable network errors
// (ECONNRESET, ECONNREFUSED, EPIPE, ETIMEDOUT, EAI_AGAIN, ENOTFOUND,
// ENETUNREACH, EHOSTUNREACH) and a timed-out request.
func retryableNetError(err error) bool {
	for _, errno := range []syscall.Errno{syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.EPIPE,
		syscall.ETIMEDOUT, syscall.ENETUNREACH, syscall.EHOSTUNREACH} {
		if errors.Is(err, errno) {
			return true
		}
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsNotFound || dns.IsTemporary || dns.IsTimeout
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
// (protocol, compression, certificates, OTEL_RESOURCE_ATTRIBUTES); nil is
// os.Getenv.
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
		ResourceAttributes: getenv("OTEL_RESOURCE_ATTRIBUTES"),
		Headers:            HeadersFromEnv(env),
		Compression:        CompressionFromEnv(getenv),
		TLS:                TLSFromEnv(getenv),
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

// ── records ─────────────────────────────────────────────────────────────

// Severity numbers per the OTel log data model.
func severity(l slog.Level) int32 {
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

// attributeCountLimit is the JS SDK's default log record attribute limit;
// attributes past it are dropped and counted.
const attributeCountLimit = 128

// toOTLP turns a record into an OTLP log record as groot's toOtelRecord
// does: fields are those of the console line (a repeated key keeps its
// first place and last value; level, time and msg are not fields), an err
// or error field becomes exception.type / exception.message, and the
// request id rides along as requestId. Times are whole milliseconds, as
// groot's are.
func toOTLP(r slog.Record, attrs []slog.Attr, requestID string, now time.Time) logRecord {
	t := r.Time
	if t.IsZero() {
		t = now
	}
	rec := logRecord{
		TimeUnixNano:         uint64(t.UnixMilli()) * uint64(time.Millisecond),
		ObservedTimeUnixNano: uint64(now.UnixMilli()) * uint64(time.Millisecond),
		SeverityNumber:       severity(r.Level),
		SeverityText:         strings.ToUpper(LevelName(r.Level)),
		Body:                 stringValue(r.Message),
	}

	// The record's fields, as a JavaScript object would hold them.
	type field struct {
		key string
		val any
	}
	var fields []field
	fieldAt := map[string]int{}
	for _, a := range attrs {
		if a.Key == "level" || a.Key == "time" || a.Key == "msg" {
			continue
		}
		v := toData(a.Value)
		if i, ok := fieldAt[a.Key]; ok {
			fields[i].val = v
			continue
		}
		fieldAt[a.Key] = len(fields)
		fields = append(fields, field{a.Key, v})
	}

	var out []kv
	at := map[string]int{}
	exception := false
	for _, f := range fields {
		if f.val == nil {
			continue
		}
		if !exception && (f.key == "err" || f.key == "error") {
			if m, ok := f.val.(map[string]any); ok {
				if msg, ok := m["message"].(string); ok {
					exception = true
					if name, ok := m["name"].(string); ok {
						out = setAttr(out, at, "exception.type", stringValue(name))
					}
					out = setAttr(out, at, "exception.message", stringValue(msg))
					if st, ok := m["stack"].(string); ok {
						out = setAttr(out, at, "exception.stacktrace", stringValue(st))
					}
					continue
				}
			}
		}
		out = setAttr(out, at, f.key, attributeValue(f.val))
	}
	if _, ok := at["requestId"]; requestID != "" && !ok {
		out = append(out, kv{"requestId", stringValue(requestID)})
	}
	if len(out) > attributeCountLimit {
		rec.DroppedAttributesCount = uint32(len(out) - attributeCountLimit)
		out = out[:attributeCountLimit]
	}
	rec.Attributes = out
	return rec
}

// attributeValue is groot's: strings, numbers and booleans as they are,
// anything else as its JSON text.
func attributeValue(v any) anyValue {
	switch t := v.(type) {
	case string:
		return stringValue(t)
	case bool:
		return boolValue(t)
	case int64:
		return intValue(t)
	case int:
		return intValue(int64(t))
	case uint64:
		if t <= math.MaxInt64 {
			return intValue(int64(t))
		}
		return stringValue(strconv.FormatUint(t, 10)) // a bigint in groot
	case float64:
		return doubleValue(t)
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return intValue(i)
		}
		if f, err := t.Float64(); err == nil {
			return doubleValue(f)
		}
		return stringValue(t.String())
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return stringValue(fmt.Sprint(v))
	}
	return stringValue(string(raw))
}
