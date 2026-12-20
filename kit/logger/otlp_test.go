package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/kit/config"
)

func TestPlanFromEnv(t *testing.T) {
	noVars := config.MapEnv(nil)
	cases := []struct {
		name   string
		env    config.Env
		vars   map[string]string
		url    string
		reason string
	}{
		{"off by default", config.Env{}, nil, "", ""},
		{"base endpoint gets /v1/logs", config.Env{OTLPEndpoint: "http://collector:4318/"}, nil, "http://collector:4318/v1/logs", ""},
		{"logs endpoint wins", config.Env{OTLPEndpoint: "http://a:4318", OTLPLogsEndpt: "https://b/custom"}, nil, "https://b/custom", ""},
		{"none", config.Env{OTLPEndpoint: "http://a:4318", OTELLogsExport: "otlp, none"}, nil, "", "OTEL_LOGS_EXPORTER is none, so no logs are exported."},
		{"console only", config.Env{OTLPEndpoint: "http://a:4318", OTELLogsExport: "console"}, nil, "", "OTEL_LOGS_EXPORTER is console; only otlp is supported."},
		{"protobuf", config.Env{OTLPEndpoint: "http://a:4318"}, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}, "", "OTLP protocol http/protobuf is not supported; use http/json."},
		{"logs protocol wins", config.Env{OTLPEndpoint: "http://a:4318"}, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "http/json"}, "http://a:4318/v1/logs", ""},
		{"bad url", config.Env{OTLPLogsEndpt: "collector:4318"}, nil, "", `The OTLP logs endpoint "collector:4318" is not an http:// or https:// URL.`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			get := noVars
			if c.vars != nil {
				get = config.MapEnv(c.vars)
			}
			plan, reason := PlanFromEnv(c.env, get)
			gotURL := ""
			if plan != nil {
				gotURL = plan.URL
				if plan.Protocol != "http/json" {
					t.Fatalf("protocol %s", plan.Protocol)
				}
			}
			if gotURL != c.url || reason != c.reason {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotURL, reason, c.url, c.reason)
			}
		})
	}
}

type collector struct {
	mu       sync.Mutex
	status   int
	bodies   []string
	headers  []http.Header
	paths    []string
	received chan struct{}
}

func newCollector(t *testing.T) (*collector, *httptest.Server) {
	c := &collector{status: 200, received: make(chan struct{}, 100)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, string(b))
		c.headers = append(c.headers, r.Header.Clone())
		c.paths = append(c.paths, r.URL.Path)
		status := c.status
		c.mu.Unlock()
		w.WriteHeader(status)
		c.received <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

func TestExportFromEnvPayload(t *testing.T) {
	c, srv := newCollector(t)
	var console bytes.Buffer
	h := New(Options{Level: "info", Out: &console, Base: []slog.Attr{slog.String("service", "myapp")}})
	env := config.Env{
		OTLPEndpoint:    srv.URL,
		OTLPHeaders:     "x-team=core,authorization=Bearer%20generic",
		OTLPLogsHeaders: "authorization=Bearer%20logs",
	}
	cfg := config.Default(config.Env{Mode: "test"})
	cfg.App.Name = "MyApp"
	vars := config.MapEnv(map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "deployment.environment=prod"})
	exp := StartExportFromEnv(env, &cfg, vars, h)
	if exp == nil {
		t.Fatal("export did not start")
	}
	if !strings.Contains(console.String(), `"endpoint":"`+srv.URL+`/v1/logs","protocol":"http/json","msg":"Exporting logs over OTLP"`) {
		t.Fatalf("start line: %s", console.String())
	}
	if c.count() != 0 {
		t.Fatal("exported before flush")
	}

	log := slog.New(h)
	ctx, _ := WithRequest(context.Background(), "req-1", t0)
	log.LogAttrs(ctx, slog.LevelError, "save failed", slog.Any("err", errors.New("disk full")), slog.Int("attempt", 2), slog.Float64("ratio", 0.5), slog.Bool("final", true), slog.String("password", "pw"))
	log.Debug("below the level, not exported")
	if err := exp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.count() != 1 {
		t.Fatalf("%d exports", c.count())
	}
	if c.paths[0] != "/v1/logs" || c.headers[0].Get("Content-Type") != "application/json" ||
		c.headers[0].Get("Authorization") != "Bearer logs" || c.headers[0].Get("X-Team") != "core" {
		t.Fatalf("path %s headers %v", c.paths[0], c.headers[0])
	}

	var body struct {
		ResourceLogs []struct {
			Resource struct {
				Attributes []json.RawMessage `json:"attributes"`
			} `json:"resource"`
			ScopeLogs []struct {
				Scope      struct{ Name string } `json:"scope"`
				LogRecords []struct {
					TimeUnixNano   string            `json:"timeUnixNano"`
					SeverityNumber int               `json:"severityNumber"`
					SeverityText   string            `json:"severityText"`
					Body           json.RawMessage   `json:"body"`
					Attributes     []json.RawMessage `json:"attributes"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal([]byte(c.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	rl := body.ResourceLogs[0]
	if got := join(rl.Resource.Attributes); got != `{"key":"service.name","value":{"stringValue":"MyApp"}},{"key":"deployment.environment","value":{"stringValue":"prod"}}` {
		t.Fatalf("resource %s", got)
	}
	// The start line is exported too (the forwarder is added before it is
	// logged, as in groot), then the error record.
	if rl.ScopeLogs[0].Scope.Name != "groot" || len(rl.ScopeLogs[0].LogRecords) != 2 ||
		string(rl.ScopeLogs[0].LogRecords[0].Body) != `{"stringValue":"Exporting logs over OTLP"}` {
		t.Fatalf("scope logs %s", c.bodies[0])
	}
	rec := rl.ScopeLogs[0].LogRecords[1]
	if rec.SeverityNumber != 17 || rec.SeverityText != "ERROR" || string(rec.Body) != `{"stringValue":"save failed"}` ||
		rec.TimeUnixNano == "" {
		t.Fatalf("record %+v", rec)
	}
	wantAttrs := `{"key":"service","value":{"stringValue":"myapp"}},` +
		`{"key":"exception.type","value":{"stringValue":"*errors.errorString"}},` +
		`{"key":"exception.message","value":{"stringValue":"disk full"}},` +
		`{"key":"attempt","value":{"intValue":"2"}},` +
		`{"key":"ratio","value":{"doubleValue":0.5}},` +
		`{"key":"final","value":{"boolValue":true}},` +
		`{"key":"password","value":{"stringValue":"[REDACTED]"}},` +
		`{"key":"requestId","value":{"stringValue":"req-1"}}`
	if got := join(rec.Attributes); got != wantAttrs {
		t.Fatalf("attributes\n got %s\nwant %s", got, wantAttrs)
	}

	// After shutdown the forwarder is detached: nothing more is queued.
	log.Error("after shutdown")
	if err := exp.Flush(context.Background()); err != nil || c.count() != 1 {
		t.Fatalf("exported after shutdown: %v %d", err, c.count())
	}
}

func join(raw []json.RawMessage) string {
	parts := make([]string, len(raw))
	for i, r := range raw {
		parts[i] = string(r)
	}
	return strings.Join(parts, ",")
}

func TestServiceNameFromEnvWins(t *testing.T) {
	exp := NewExporter(Plan{URL: "http://unused", Protocol: "http/json"}, ExportOptions{
		ServiceName: "App", EnvServiceName: "svc", ResourceAttributes: map[string]string{"service.name": "res"},
	})
	defer exp.Shutdown(context.Background())
	got, _ := json.Marshal(exp.s.resource)
	if string(got) != `[{"key":"service.name","value":{"stringValue":"svc"}}]` {
		t.Fatalf("%s", got)
	}
}

func TestStartExportOffWarns(t *testing.T) {
	var out bytes.Buffer
	h := New(Options{Out: &out})
	if exp := StartExportFromEnv(config.Env{OTLPEndpoint: "http://a", OTELLogsExport: "none"}, &config.Config{}, config.MapEnv(nil), h); exp != nil {
		t.Fatal("started")
	}
	if !strings.Contains(out.String(), `"level":"warn"`) || !strings.Contains(out.String(), "OTEL_LOGS_EXPORTER is none, so no logs are exported.") {
		t.Fatalf("%s", out.String())
	}
	out.Reset()
	if exp := StartExportFromEnv(config.Env{}, &config.Config{}, config.MapEnv(nil), h); exp != nil || out.Len() != 0 {
		t.Fatalf("quiet default logged %q", out.String())
	}
}

func TestBatchingAndScheduledExport(t *testing.T) {
	c, srv := newCollector(t)
	exp := NewExporter(Plan{URL: srv.URL + "/v1/logs", Protocol: "http/json"}, ExportOptions{
		ServiceName: "app", MaxBatchSize: 2, MaxQueueSize: 3, ScheduledDelay: time.Hour,
	})
	defer exp.Shutdown(context.Background())
	log := slog.New(exp)
	log.Info("one")
	log.Info("two") // a full batch is sent without waiting for the schedule
	select {
	case <-c.received:
	case <-time.After(5 * time.Second):
		t.Fatal("full batch not exported")
	}
	if n := strings.Count(c.bodies[0], `"severityText"`); n != 2 {
		t.Fatalf("batch of %d", n)
	}

	// The queue holds 3; the 4th record is dropped.
	exp.s.exportMu.Lock() // hold exports so the queue fills
	for _, m := range []string{"a", "b", "c", "d"} {
		log.Info(m)
	}
	exp.s.exportMu.Unlock()
	if err := exp.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	total := 0
	c.mu.Lock()
	for _, b := range c.bodies[1:] {
		total += strings.Count(b, `"severityText"`)
	}
	c.mu.Unlock()
	if total != 3 {
		t.Fatalf("exported %d of the queued records, want 3", total)
	}
}

func TestBackoffAfterFailure(t *testing.T) {
	c, srv := newCollector(t)
	c.status = 503
	now := t0
	exp := NewExporter(Plan{URL: srv.URL, Protocol: "http/json"}, ExportOptions{
		ServiceName: "app", ScheduledDelay: time.Hour, Now: func() time.Time { return now },
	})
	defer exp.Shutdown(context.Background())
	log := slog.New(exp)

	log.Info("first")
	if err := exp.Flush(context.Background()); err == nil || err.Error() != "otlp export: collector answered 503" {
		t.Fatalf("err %v", err)
	}
	// Within 1 s of the failure the batch is dropped without a request.
	now = now.Add(999 * time.Millisecond)
	log.Info("dropped")
	if err := exp.Flush(context.Background()); !errors.Is(err, ErrBackingOff) || c.count() != 1 {
		t.Fatalf("err %v, %d requests", err, c.count())
	}
	// At 1 s it retries; a second failure doubles the wait to 2 s.
	now = t0.Add(time.Second)
	log.Info("retry")
	_ = exp.Flush(context.Background())
	if c.count() != 2 {
		t.Fatalf("%d requests", c.count())
	}
	now = now.Add(1999 * time.Millisecond)
	log.Info("still backing off")
	if err := exp.Flush(context.Background()); !errors.Is(err, ErrBackingOff) {
		t.Fatalf("err %v", err)
	}
	c.mu.Lock()
	c.status = 200
	c.mu.Unlock()
	now = now.Add(time.Millisecond)
	log.Info("recovered")
	if err := exp.Flush(context.Background()); err != nil || c.count() != 3 {
		t.Fatalf("err %v, %d requests", err, c.count())
	}
}
