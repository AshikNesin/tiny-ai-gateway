// Package logger is groot's structured logger (packages/core/src/logger)
// on top of log/slog. It serves no routes. It provides:
//
//   - Handler, an slog.Handler that writes groot's record shape — JSON
//     lines {"level":"info","time":"…",<base>,<fields>,"msg":"…"} in
//     production, a coloured single line in development — filtered by a
//     level from LOG_LEVEL (trace, debug, info, warn, error, fatal or
//     silent);
//   - redaction: string fields named password, secret, cvc, cvv,
//     cardnumber, totp, otp or authorization become "[REDACTED]", and every
//     string and message passes through an optional scrubber (SetScrubber);
//   - request-scoped fields (WithRequest, RequestID, AddBreadcrumb) and
//     Middleware, groot's request-logger middleware: a request id
//     (X-Request-Id), per-request fields on every record logged with the
//     request's context, and one line per request;
//   - forwarders (AddForwarder): slog.Handlers that receive every record
//     the console gets, after redaction. Exporter (otlp.go) ships them to
//     an OTLP collector.
//
// Wire it once at start-up:
//
//	h := logger.FromConfig(env, &cfg)
//	slog.SetDefault(slog.New(h))
//	exp := logger.StartExportFromEnv(env, &cfg, nil, h) // nil when off
//	defer exp.Shutdown(context.Background())
package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// groot's extra levels. LevelSilent is above every record, so nothing is
// written.
const (
	LevelTrace  = slog.Level(-8)
	LevelFatal  = slog.Level(12)
	LevelSilent = slog.Level(1 << 30)
)

// ParseLevel maps a LOG_LEVEL name to a level; ok is false for an unknown
// name.
func ParseLevel(name string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "trace":
		return LevelTrace, true
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	case "fatal":
		return LevelFatal, true
	case "silent":
		return LevelSilent, true
	}
	return slog.LevelInfo, false
}

// LevelName is the groot name of the band l falls in ("info", "warn", …).
func LevelName(l slog.Level) string {
	switch {
	case l < slog.LevelDebug:
		return "trace"
	case l < slog.LevelInfo:
		return "debug"
	case l < slog.LevelWarn:
		return "info"
	case l < slog.LevelError:
		return "warn"
	case l < LevelFatal:
		return "error"
	}
	return "fatal"
}

// Options configures New. Every field is optional.
type Options struct {
	// Level is a LOG_LEVEL name; default (and for an unknown name) "info".
	Level string
	// Pretty writes a readable coloured line instead of JSON.
	Pretty bool
	// Base fields go on every record (groot: service and env).
	Base []slog.Attr
	// Out receives trace..info lines, ErrOut warn and above (groot's
	// console.log / console.warn / console.error). Defaults: os.Stdout and
	// os.Stderr; when only Out is set, ErrOut is Out.
	Out, ErrOut io.Writer
}

// FromConfig returns the Handler groot's bootstrap configures: level from
// cfg.Logging.Level, pretty outside production, and base fields
// {service: lower-case app name, env: the mode}.
func FromConfig(env config.Env, cfg *config.Config) *Handler {
	return New(Options{
		Level:  cfg.Logging.Level,
		Pretty: !env.IsProduction(),
		Base:   []slog.Attr{slog.String("service", strings.ToLower(cfg.App.Name)), slog.String("env", env.Mode)},
	})
}

type core struct {
	level  slog.LevelVar
	pretty bool
	base   []slog.Attr
	baseKs map[string]bool

	wmu         sync.Mutex
	out, errOut io.Writer

	scrub atomic.Pointer[func(string) string]

	fmu        sync.RWMutex
	forwarders map[int]slog.Handler
	nextID     int
}

// Handler is groot's slog.Handler. Attributes added under WithGroup
// are written with dotted keys ("group.key"); slog.Group values nest.
type Handler struct {
	c      *core
	prefix string
	bound  []slog.Attr // keys already carry the prefix
}

// New returns a Handler.
func New(opts Options) *Handler {
	c := &core{pretty: opts.Pretty, base: opts.Base, baseKs: map[string]bool{}, forwarders: map[int]slog.Handler{}}
	for _, a := range opts.Base {
		c.baseKs[a.Key] = true
	}
	c.out, c.errOut = opts.Out, opts.ErrOut
	if c.out == nil {
		c.out = os.Stdout
		if c.errOut == nil {
			c.errOut = os.Stderr
		}
	}
	if c.errOut == nil {
		c.errOut = c.out
	}
	lvl, _ := ParseLevel(opts.Level)
	c.level.Set(lvl)
	return &Handler{c: c}
}

// SetLevel changes the level of h and every handler derived from it.
// An unknown name is ignored and reported as false.
func (h *Handler) SetLevel(name string) bool {
	l, ok := ParseLevel(name)
	if ok {
		h.c.level.Set(l)
	}
	return ok
}

// Level returns the current level.
func (h *Handler) Level() slog.Level { return h.c.level.Level() }

// SetScrubber registers the process-wide scrub hook (a vault redactor):
// every message and string field passes through fn before anything is
// written or forwarded. nil removes it.
func (h *Handler) SetScrubber(fn func(string) string) {
	if fn == nil {
		h.c.scrub.Store(nil)
		return
	}
	h.c.scrub.Store(&fn)
}

// AddForwarder adds a handler that receives every record the console
// gets (at or above the level), after redaction, with the same fields as
// attributes. A forwarder that fails or panics is skipped. The returned
// function removes it.
func (h *Handler) AddForwarder(f slog.Handler) (remove func()) {
	h.c.fmu.Lock()
	id := h.c.nextID
	h.c.nextID++
	h.c.forwarders[id] = f
	h.c.fmu.Unlock()
	return func() {
		h.c.fmu.Lock()
		delete(h.c.forwarders, id)
		h.c.fmu.Unlock()
	}
}

// Enabled implements slog.Handler.
func (h *Handler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= h.c.level.Level()
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	n := &Handler{c: h.c, prefix: h.prefix, bound: append([]slog.Attr{}, h.bound...)}
	for _, a := range attrs {
		n.bound = appendAttr(n.bound, h.prefix, a)
	}
	return n
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &Handler{c: h.c, prefix: h.prefix + name + ".", bound: h.bound}
}

// appendAttr adds a with the prefix; a group with an empty key is inlined.
func appendAttr(out []slog.Attr, prefix string, a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return out
	}
	if a.Value.Kind() == slog.KindGroup && a.Key == "" {
		for _, g := range a.Value.Group() {
			out = appendAttr(out, prefix, g)
		}
		return out
	}
	a.Key = prefix + a.Key
	return append(out, a)
}

// field is one key of a written record, its value already plain JSON data.
type field struct {
	key   string
	value any
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	attrs := make([]slog.Attr, 0, len(h.c.base)+len(h.bound)+r.NumAttrs()+5)
	attrs = append(attrs, h.c.base...)
	if req := RequestFrom(ctx); req != nil {
		attrs = append(attrs, req.attrs...)
	}
	attrs = append(attrs, h.bound...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = appendAttr(attrs, h.prefix, a)
		return true
	})

	scrub := h.scrubber()
	fields := make([]field, 0, len(attrs))
	index := map[string]int{}
	for _, a := range attrs {
		v := redact(a.Key, toData(a.Value), scrub, 0)
		if i, dup := index[a.Key]; dup {
			fields[i].value = v // a later field wins, in the first one's place
			continue
		}
		index[a.Key] = len(fields)
		fields = append(fields, field{a.Key, v})
	}
	msg := scrub(r.Message)

	h.write(r.Time, r.Level, msg, fields)
	h.forward(ctx, r, msg, fields)
	return nil
}

func (h *Handler) scrubber() func(string) string {
	if p := h.c.scrub.Load(); p != nil {
		return *p
	}
	return func(s string) string { return s }
}

func (h *Handler) forward(ctx context.Context, r slog.Record, msg string, fields []field) {
	h.c.fmu.RLock()
	if len(h.c.forwarders) == 0 {
		h.c.fmu.RUnlock()
		return
	}
	fs := make([]slog.Handler, 0, len(h.c.forwarders))
	for _, f := range h.c.forwarders {
		fs = append(fs, f)
	}
	h.c.fmu.RUnlock()
	out := slog.NewRecord(r.Time, r.Level, msg, r.PC)
	for _, f := range fields {
		out.AddAttrs(slog.Any(f.key, f.value))
	}
	for _, f := range fs {
		func() {
			defer func() { _ = recover() }() // a broken forwarder must not take the log line down
			if f.Enabled(ctx, r.Level) {
				_ = f.Handle(ctx, out.Clone())
			}
		}()
	}
}

// isoTime formats t as JavaScript's toISOString does.
func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func (h *Handler) write(t time.Time, l slog.Level, msg string, fields []field) {
	if t.IsZero() {
		t = time.Now()
	}
	var b bytes.Buffer
	if h.c.pretty {
		h.formatPretty(&b, t, l, msg, fields)
	} else {
		b.WriteString(`{"level":`)
		writeJSON(&b, LevelName(l))
		b.WriteString(`,"time":`)
		writeJSON(&b, isoTime(t))
		for _, f := range fields {
			if f.key == "level" || f.key == "time" || f.key == "msg" {
				continue
			}
			b.WriteByte(',')
			writeJSON(&b, f.key)
			b.WriteByte(':')
			writeJSON(&b, f.value)
		}
		b.WriteString(`,"msg":`)
		writeJSON(&b, msg)
		b.WriteByte('}')
	}
	b.WriteByte('\n')
	w := h.c.out
	if l >= slog.LevelWarn {
		w = h.c.errOut
	}
	h.c.wmu.Lock()
	_, _ = w.Write(b.Bytes())
	h.c.wmu.Unlock()
}

var colors = map[string]string{
	"trace": "\x1b[90m", "debug": "\x1b[36m", "info": "\x1b[32m",
	"warn": "\x1b[33m", "error": "\x1b[31m", "fatal": "\x1b[35m",
}

const (
	reset = "\x1b[0m"
	dim   = "\x1b[2m"
)

// formatPretty is groot's dev line: "15:04:05 INFO  message{extras}",
// leaving out the base fields.
func (h *Handler) formatPretty(b *bytes.Buffer, t time.Time, l slog.Level, msg string, fields []field) {
	name := LevelName(l)
	fmt.Fprintf(b, "%s%s%s %s%-5s%s %s", dim, t.UTC().Format("15:04:05"), reset, colors[name], strings.ToUpper(name), reset, msg)
	var extra bytes.Buffer
	n := 0
	for _, f := range fields {
		if h.c.baseKs[f.key] {
			continue
		}
		if n > 0 {
			extra.WriteByte(',')
		}
		writeJSON(&extra, f.key)
		extra.WriteByte(':')
		writeJSON(&extra, f.value)
		n++
	}
	if n > 0 {
		fmt.Fprintf(b, "%s{%s}%s", dim, extra.String(), reset)
	}
}

func writeJSON(b *bytes.Buffer, v any) {
	var one bytes.Buffer
	enc := json.NewEncoder(&one)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		writeJSON(b, fmt.Sprint(v))
		return
	}
	b.Write(bytes.TrimSuffix(one.Bytes(), []byte("\n")))
}

// toData turns an slog value into plain JSON data: strings, numbers,
// booleans, nil, map[string]any and []any. An error becomes groot's
// serialized error {name, message, cause?}; any other value is round-
// tripped through encoding/json so its fields can be redacted.
func toData(v slog.Value) any {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindInt64:
		return v.Int64()
	case slog.KindUint64:
		return v.Uint64()
	case slog.KindFloat64:
		return v.Float64()
	case slog.KindBool:
		return v.Bool()
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindTime:
		return isoTime(v.Time())
	case slog.KindGroup:
		m := map[string]any{}
		for _, a := range v.Group() {
			m[a.Key] = toData(a.Value)
		}
		return m
	}
	x := v.Any()
	switch t := x.(type) {
	case nil:
		return nil
	case error:
		return SerializeError(t)
	case string, bool, int, int64, float64, json.Number:
		return t
	}
	raw, err := json.Marshal(x)
	if err != nil {
		return fmt.Sprint(x)
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&out) != nil {
		return string(raw)
	}
	return out
}

// SerializeError is groot's serializeError: {name, message} plus cause
// when err wraps another error. name is the error's Go type.
func SerializeError(err error) map[string]any {
	m := map[string]any{"name": fmt.Sprintf("%T", err), "message": err.Error()}
	if cause := errors.Unwrap(err); cause != nil {
		m["cause"] = cause.Error()
	}
	return m
}

// LogPerformance logs a timing record (type "performance"): debug up to
// 1s, info up to 5s, warn beyond.
func LogPerformance(ctx context.Context, log *slog.Logger, operation string, d time.Duration, attrs ...slog.Attr) {
	ms := d.Milliseconds()
	level := slog.LevelDebug
	switch {
	case ms > 5000:
		level = slog.LevelWarn
	case ms > 1000:
		level = slog.LevelInfo
	}
	all := append([]slog.Attr{
		slog.String("type", "performance"),
		slog.String("operation", operation),
		slog.String("duration", fmt.Sprintf("%dms", ms)),
	}, attrs...)
	log.LogAttrs(ctx, level, fmt.Sprintf("Performance: %s completed in %dms", operation, ms), all...)
}
