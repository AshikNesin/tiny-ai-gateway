package logger

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC)

// logLine logs one record at t0 and returns what was written.
func logLine(h slog.Handler, ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	r := slog.NewRecord(t0, level, msg, 0)
	r.AddAttrs(attrs...)
	if h.Enabled(ctx, level) {
		_ = h.Handle(ctx, r)
	}
}

func TestJSONLineShape(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Level: "info", Out: &out, Base: []slog.Attr{slog.String("service", "groot"), slog.String("env", "production")}})
	child := h.WithAttrs([]slog.Attr{slog.String("jobId", "j1")})
	logLine(child, context.Background(), slog.LevelInfo, "Job done", slog.Int("count", 3), slog.Bool("ok", true))
	want := `{"level":"info","time":"2026-01-02T03:04:05.678Z","service":"groot","env":"production","jobId":"j1","count":3,"ok":true,"msg":"Job done"}` + "\n"
	if out.String() != want {
		t.Fatalf("got  %s\nwant %s", out.String(), want)
	}
}

func TestLevelsAndSilent(t *testing.T) {
	var out, errOut bytes.Buffer
	h := New(Options{Level: "warn", Out: &out, ErrOut: &errOut})
	logLine(h, context.Background(), slog.LevelInfo, "hidden")
	logLine(h, context.Background(), slog.LevelWarn, "shown")
	logLine(h, context.Background(), LevelFatal, "fatal")
	if out.Len() != 0 {
		t.Fatalf("info written at warn: %s", out.String())
	}
	if got := errOut.String(); !strings.Contains(got, `"level":"warn"`) || !strings.Contains(got, `"level":"fatal"`) {
		t.Fatalf("errOut: %s", got)
	}

	errOut.Reset()
	if !h.SetLevel("silent") {
		t.Fatal("silent refused")
	}
	logLine(h, context.Background(), LevelFatal, "nothing")
	if errOut.Len() != 0 {
		t.Fatalf("silent wrote %s", errOut.String())
	}
	if h.SetLevel("loud") {
		t.Fatal("unknown level accepted")
	}

	h.SetLevel("trace")
	logLine(h, context.Background(), LevelTrace, "deep")
	if !strings.HasPrefix(out.String(), `{"level":"trace"`) {
		t.Fatalf("trace: %s", out.String())
	}
}

func TestRedaction(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Out: &out})
	h.SetScrubber(func(s string) string { return strings.ReplaceAll(s, "sk-live-123", "[vault:stripe]") })
	type creds struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	logLine(h, context.Background(), slog.LevelInfo, "key sk-live-123 used",
		slog.String("Password", "hunter2"),
		slog.String("note", "token sk-live-123"),
		slog.Any("login", creds{User: "ann", Password: "pw"}),
		slog.Group("headers", slog.String("authorization", "Bearer x"), slog.String("accept", "*/*")),
		slog.Int("otp", 123456),
	)
	want := `{"level":"info","time":"2026-01-02T03:04:05.678Z","Password":"[REDACTED]","note":"token [vault:stripe]",` +
		`"login":{"password":"[REDACTED]","user":"ann"},"headers":{"accept":"*/*","authorization":"[REDACTED]"},"otp":123456,"msg":"key [vault:stripe] used"}` + "\n"
	if out.String() != want {
		t.Fatalf("got  %s\nwant %s", out.String(), want)
	}
}

func TestErrorsAreSerialized(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Out: &out})
	wrapped := &wrapErr{msg: "save failed", cause: errors.New("disk full")}
	logLine(h, context.Background(), slog.LevelError, "boom", slog.Any("err", wrapped))
	want := `{"level":"error","time":"2026-01-02T03:04:05.678Z","err":{"cause":"disk full","message":"save failed","name":"*logger.wrapErr"},"msg":"boom"}` + "\n"
	if out.String() != want {
		t.Fatalf("got  %s\nwant %s", out.String(), want)
	}
}

type wrapErr struct {
	msg   string
	cause error
}

func (e *wrapErr) Error() string { return e.msg }
func (e *wrapErr) Unwrap() error { return e.cause }

func TestPrettyLine(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Pretty: true, Out: &out, Base: []slog.Attr{slog.String("service", "groot")}})
	logLine(h, context.Background(), slog.LevelInfo, "hello", slog.String("k", "v"))
	want := "\x1b[2m03:04:05\x1b[0m \x1b[32mINFO \x1b[0m hello\x1b[2m{\"k\":\"v\"}\x1b[0m\n"
	if out.String() != want {
		t.Fatalf("got  %q\nwant %q", out.String(), want)
	}
}

func TestGroupsAreDotted(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Out: &out}).WithGroup("db").WithAttrs([]slog.Attr{slog.String("table", "kv")})
	logLine(h, context.Background(), slog.LevelInfo, "q", slog.Int("rows", 2))
	if want := `"db.table":"kv","db.rows":2,`; !strings.Contains(out.String(), want) {
		t.Fatalf("%s", out.String())
	}
}

func TestForwarderSeesScrubbedRecordsAtLevel(t *testing.T) {
	var out, fwd bytes.Buffer
	h := New(Options{Level: "info", Out: &out})
	remove := h.AddForwarder(slog.NewJSONHandler(&fwd, &slog.HandlerOptions{Level: LevelTrace,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}}))
	h.AddForwarder(panicky{})
	logLine(h, context.Background(), slog.LevelDebug, "below level")
	logLine(h, context.Background(), slog.LevelInfo, "sent", slog.String("secret", "s3"))
	if want := `{"level":"INFO","msg":"sent","secret":"[REDACTED]"}` + "\n"; fwd.String() != want {
		t.Fatalf("forwarded %q, want %q", fwd.String(), want)
	}
	if !strings.Contains(out.String(), `"msg":"sent"`) {
		t.Fatalf("console lost the line after a panicking forwarder: %s", out.String())
	}
	remove()
	logLine(h, context.Background(), slog.LevelInfo, "after removal")
	if strings.Contains(fwd.String(), "after removal") {
		t.Fatal("removed forwarder still called")
	}
}

type panicky struct{}

func (panicky) Enabled(context.Context, slog.Level) bool  { return true }
func (panicky) Handle(context.Context, slog.Record) error { panic("broken") }
func (p panicky) WithAttrs([]slog.Attr) slog.Handler      { return p }
func (p panicky) WithGroup(string) slog.Handler           { return p }

func TestLogPerformance(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Level: "debug", Out: &out})
	LogPerformance(context.Background(), slog.New(h), "import", 1500*time.Millisecond, slog.Int("rows", 9))
	for _, want := range []string{`"level":"info"`, `"type":"performance","operation":"import","duration":"1500ms","rows":9`, `"msg":"Performance: import completed in 1500ms"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %s in %s", want, out.String())
		}
	}
}

func TestMiddleware(t *testing.T) {
	var out, errOut bytes.Buffer
	h := New(Options{Level: "info", Out: &out, ErrOut: &errOut})
	clock := t0
	mw := Middleware(MiddlewareOptions{
		Logger: slog.New(h),
		Now: func() time.Time {
			now := clock
			clock = clock.Add(7 * time.Millisecond)
			return now
		},
		NewID: func() string { return "generated-id" },
	})
	var seenID string
	app := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenID = RequestID(r.Context())
		slog.New(h).InfoContext(r.Context(), "inside")
		AddBreadcrumb(r.Context(), "db", "query", "", nil)
		if len(Breadcrumbs(r.Context())) != 1 {
			t.Error("breadcrumb not kept")
		}
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	srv := httptest.NewServer(app)
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/todos?x=1", nil)
	req.Header.Set("X-Request-Id", "abc_123")
	req.Header.Set("User-Agent", "test-agent")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("X-Request-Id"); got != "abc_123" || seenID != "abc_123" {
		t.Fatalf("header %q, ctx %q", got, seenID)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines: %q", lines)
	}
	ctxFields := `"reqId":"abc_123","method":"GET","url":"/api/v1/todos","userAgent":"test-agent","ip":"127.0.0.1"`
	if !strings.Contains(lines[0], ctxFields+`,"msg":"inside"`) {
		t.Fatalf("inner line lacks request fields: %s", lines[0])
	}
	if !strings.Contains(lines[1], ctxFields+`,"statusCode":200,"duration":"7ms","msg":"GET /api/v1/todos → 200 in 7ms"`) {
		t.Fatalf("request line: %s", lines[1])
	}

	req, _ = http.NewRequest("GET", srv.URL+"/missing", nil)
	req.Header.Set("X-Request-Id", "bad id; xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("X-Request-Id"); got != "generated-id" {
		t.Fatalf("unsafe id echoed: %q", got)
	}
	if !strings.Contains(errOut.String(), `"level":"warn"`) || !strings.Contains(errOut.String(), `"msg":"GET /missing → 404 in 7ms"`) {
		t.Fatalf("404 line: %s", errOut.String())
	}
}

func TestNewUUID(t *testing.T) {
	id := newUUID()
	if len(id) != 36 || id[14] != '4' || !strings.Contains("89ab", string(id[19])) {
		t.Fatalf("not a v4 UUID: %s", id)
	}
}
