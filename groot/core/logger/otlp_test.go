package logger

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

func TestPlanFromEnv(t *testing.T) {
	cases := []struct {
		name     string
		env      config.Env
		vars     map[string]string
		url      string
		protocol string
		reason   string
	}{
		{"off by default", config.Env{}, nil, "", "", ""},
		{"base endpoint gets /v1/logs, protobuf by default", config.Env{OTLPEndpoint: "http://collector:4318/"}, nil, "http://collector:4318/v1/logs", "http/protobuf", ""},
		{"logs endpoint wins", config.Env{OTLPEndpoint: "http://a:4318", OTLPLogsEndpt: "https://b/custom"}, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"}, "https://b/custom", "http/json", ""},
		{"none", config.Env{OTLPEndpoint: "http://a:4318", OTELLogsExport: "otlp, none"}, nil, "", "", "OTEL_LOGS_EXPORTER is none, so no logs are exported."},
		{"console only", config.Env{OTLPEndpoint: "http://a:4318", OTELLogsExport: "console"}, nil, "", "", "OTEL_LOGS_EXPORTER is console; only otlp is supported."},
		{"grpc", config.Env{OTLPEndpoint: "http://a:4318"}, map[string]string{"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "grpc"}, "", "", "OTLP protocol grpc is not supported; use http/protobuf or http/json."},
		{"logs protocol wins", config.Env{OTLPEndpoint: "http://a:4318"}, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "http/json"}, "http://a:4318/v1/logs", "http/json", ""},
		{"empty logs protocol is unset", config.Env{OTLPEndpoint: "http://a:4318"}, map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": ""}, "http://a:4318/v1/logs", "http/json", ""},
		{"bad url", config.Env{OTLPLogsEndpt: "collector:4318"}, nil, "", "", `The OTLP logs endpoint "collector:4318" is not an http:// or https:// URL.`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, reason := PlanFromEnv(c.env, config.MapEnv(c.vars))
			var gotURL, gotProtocol string
			if plan != nil {
				gotURL, gotProtocol = plan.URL, plan.Protocol
			}
			if gotURL != c.url || gotProtocol != c.protocol || reason != c.reason {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", gotURL, gotProtocol, reason, c.url, c.protocol, c.reason)
			}
		})
	}
}

func TestParseKeyValues(t *testing.T) {
	got := ParseKeyValues(" a = 1 ,b=x%20y;meta=1,=nokey,empty=,c=%zz,d=e=f,authorization=Bearer%20t")
	want := map[string]string{"a": "1", "b": "x y", "d": "e=f", "authorization": "Bearer t"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func resourceText(attrs []kv) string {
	parts := make([]string, len(attrs))
	for i, a := range attrs {
		parts[i] = a.Key + "=" + a.Value.str
	}
	return strings.Join(parts, ",")
}

func TestResourceAttributes(t *testing.T) {
	cases := []struct {
		name string
		opts ExportOptions
		want string
	}{
		{"app name", ExportOptions{ServiceName: "App"}, "service.name=App"},
		{"env attributes first, in order", ExportOptions{ServiceName: "App", ResourceAttributes: "z=1, a = x%2Cy ,,z=2"}, "z=2,a=x,y,service.name=App"},
		{"OTEL_RESOURCE_ATTRIBUTES service.name keeps its place", ExportOptions{ServiceName: "App", ResourceAttributes: "a=1,service.name=res,b=2"}, "a=1,service.name=res,b=2"},
		{"OTEL_SERVICE_NAME wins", ExportOptions{ServiceName: "App", EnvServiceName: "svc", ResourceAttributes: "a=1,service.name=res"}, "a=1,service.name=svc"},
		{"OTEL_SERVICE_NAME appended", ExportOptions{ServiceName: "App", EnvServiceName: "svc", ResourceAttributes: "a=1"}, "a=1,service.name=svc"},
		{"a bad entry discards them all", ExportOptions{ServiceName: "App", ResourceAttributes: "a=1,b"}, "service.name=App"},
		{"two = discards them all", ExportOptions{ServiceName: "App", ResourceAttributes: "a=1,b=c=d"}, "service.name=App"},
		{"a bad escape discards them all", ExportOptions{ServiceName: "App", ResourceAttributes: "a=1,b=%zz"}, "service.name=App"},
		{"over 255 characters discards them all", ExportOptions{ServiceName: "App", ResourceAttributes: "a=1,b=" + strings.Repeat("x", 256)}, "service.name=App"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resourceText(resourceAttributes(c.opts)); got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

// goldenBatch has every AnyValue kind, a multi-byte length, a negative
// int and a dropped count.
func goldenBatch() batch {
	return batch{
		Resource: []kv{{"deployment.environment", stringValue("prod")}, {"service.name", stringValue("MyApp")}},
		Scope:    "groot",
		Records: []logRecord{
			{
				TimeUnixNano: 1767225600123000000, ObservedTimeUnixNano: 1767225600124000000,
				SeverityNumber: 17, SeverityText: "ERROR", Body: stringValue("save failed"),
				Attributes: []kv{
					{"exception.type", stringValue("*errors.errorString")},
					{"exception.message", stringValue("disk full")},
					{"attempt", intValue(2)},
					{"delta", intValue(-3)},
					{"ratio", doubleValue(0.5)},
					{"whole", doubleValue(3)},
					{"final", boolValue(true)},
					{"retried", boolValue(false)},
					{"empty", stringValue("")},
					{"note", stringValue("héllo ✓ <b>")},
					{"long", stringValue(strings.Repeat("x", 200))},
					{"tags", arrayValue(stringValue("a"), intValue(1), arrayValue())},
					{"user", kvlistValue(kv{"id", intValue(7)}, kv{"roles", arrayValue(stringValue("admin"))})},
					{"raw", bytesValue([]byte{0, 1, 0xff})},
				},
				DroppedAttributesCount: 2,
			},
			{
				TimeUnixNano: 1767225600125000000, ObservedTimeUnixNano: 1767225600125000000,
				SeverityNumber: 9, SeverityText: "INFO", Body: stringValue("ok"),
			},
		},
	}
}

// goldenProtobuf is goldenBatch as protobuf. It was checked against the
// opentelemetry-proto definitions with Python's google.protobuf: decoding
// it as ExportLogsServiceRequest and serializing it again gives the same
// bytes, and so does parsing goldenJSON with json_format.
const goldenProtobuf = "0a98050a3b0a200a166465706c6f796d656e742e656e7669726f6e6d656e7412060a0470726f640a170a0c7365727669" +
	"63652e6e616d6512070a054d7941707012d8040a070a0567726f6f7412aa0409c0d44ef55172861810111a054552524f" +
	"522a0d0a0b73617665206661696c656432270a0e657863657074696f6e2e7479706512150a132a6572726f72732e6572" +
	"726f72537472696e6732200a11657863657074696f6e2e6d657373616765120b0a096469736b2066756c6c320d0a0761" +
	"7474656d70741202180232140a0564656c7461120b18fdffffffffffffffff0132120a05726174696f12092100000000" +
	"0000e03f320b0a0577686f6c6512021803320b0a0566696e616c12021001320d0a077265747269656412021000320b0a" +
	"05656d70747912020a0032180a046e6f746512100a0e68c3a96c6c6f20e29c93203c623e32d4010a046c6f6e6712cb01" +
	"0ac801787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878" +
	"787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878" +
	"787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878" +
	"787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878787878" +
	"787878787878787878787832170a0474616773120f2a0d0a030a01610a0218010a022a00322a0a047573657212223220" +
	"0a080a026964120218070a140a05726f6c6573120b2a090a070a0561646d696e320c0a0372617712053a030001ff3802" +
	"5900175ef55172861812200940596df55172861810091a04494e464f2a040a026f6b5940596df551728618"

const goldenJSON = `{"resourceLogs":[{"resource":{"attributes":[{"key":"deployment.environment","value":{"stringValue":"prod"}},{"key":"service.name","value":{"stringValue":"MyApp"}}]},"scopeLogs":[{"scope":{"name":"groot"},"logRecords":[{"timeUnixNano":"1767225600123000000","observedTimeUnixNano":"1767225600124000000","severityNumber":17,"severityText":"ERROR","body":{"stringValue":"save failed"},"attributes":[{"key":"exception.type","value":{"stringValue":"*errors.errorString"}},{"key":"exception.message","value":{"stringValue":"disk full"}},{"key":"attempt","value":{"intValue":2}},{"key":"delta","value":{"intValue":-3}},{"key":"ratio","value":{"doubleValue":0.5}},{"key":"whole","value":{"intValue":3}},{"key":"final","value":{"boolValue":true}},{"key":"retried","value":{"boolValue":false}},{"key":"empty","value":{"stringValue":""}},{"key":"note","value":{"stringValue":"héllo ✓ <b>"}},{"key":"long","value":{"stringValue":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}},{"key":"tags","value":{"arrayValue":{"values":[{"stringValue":"a"},{"intValue":1},{"arrayValue":{"values":[]}}]}}},{"key":"user","value":{"kvlistValue":{"values":[{"key":"id","value":{"intValue":7}},{"key":"roles","value":{"arrayValue":{"values":[{"stringValue":"admin"}]}}}]}}},{"key":"raw","value":{"bytesValue":"AAH/"}}],"droppedAttributesCount":2},{"timeUnixNano":"1767225600125000000","observedTimeUnixNano":"1767225600125000000","severityNumber":9,"severityText":"INFO","body":{"stringValue":"ok"},"attributes":[]}]}]}]}`

func TestProtobufEncoding(t *testing.T) {
	if got := hex.EncodeToString(goldenBatch().encodeProtobuf()); got != goldenProtobuf {
		t.Fatalf("protobuf\n got %s\nwant %s", got, goldenProtobuf)
	}
}

func TestJSONEncoding(t *testing.T) {
	if got := string(goldenBatch().encodeJSON()); got != goldenJSON {
		t.Fatalf("json\n got %s\nwant %s", got, goldenJSON)
	}
}

func TestDoubleEdgeCases(t *testing.T) {
	cases := []struct {
		v        float64
		json, pb string
	}{
		{math.NaN(), `{"doubleValue":"NaN"}`, "21000000000000f87f"},
		{math.Inf(1), `{"doubleValue":"Infinity"}`, "21000000000000f07f"},
		{math.Inf(-1), `{"doubleValue":"-Infinity"}`, "21000000000000f0ff"},
		{-2, `{"intValue":-2}`, "18feffffffffffffffff01"},
		// Past 2^53 groot's JSON sends a double, its protobuf an int.
		{1 << 60, `{"doubleValue":1152921504606847000}`, "18808080808080808010"},
	}
	for _, c := range cases {
		var b bytes.Buffer
		doubleValue(c.v).writeJSON(&b)
		if b.String() != c.json {
			t.Errorf("%v json: got %s, want %s", c.v, b.String(), c.json)
		}
		if got := hex.EncodeToString(doubleValue(c.v).protobuf()); got != c.pb {
			t.Errorf("%v protobuf: got %s, want %s", c.v, got, c.pb)
		}
	}
}

func TestToOTLP(t *testing.T) {
	r := slog.NewRecord(time.Date(2026, 1, 2, 3, 4, 5, 678_901_234, time.UTC), slog.LevelWarn, "careful", 0)
	attrs := []slog.Attr{
		slog.String("a", "first"), slog.String("msg", "not a field"), slog.Int("b", 1),
		slog.String("a", "second"), slog.Any("nothing", nil), slog.Float64("f", 2),
		slog.Group("g", slog.Int("x", 1)), slog.Uint64("big", math.MaxUint64),
	}
	rec := toOTLP(r, attrs, "req-9", time.Date(2026, 1, 2, 3, 4, 6, 999_999_999, time.UTC))
	if rec.TimeUnixNano != 1767323045678000000 || rec.ObservedTimeUnixNano != 1767323046999000000 ||
		rec.SeverityNumber != 13 || rec.SeverityText != "WARN" || rec.Body.str != "careful" {
		t.Fatalf("record %+v", rec)
	}
	var b bytes.Buffer
	writeKVs(&b, rec.Attributes)
	want := `[{"key":"a","value":{"stringValue":"second"}},{"key":"b","value":{"intValue":1}},` +
		`{"key":"f","value":{"intValue":2}},{"key":"g","value":{"stringValue":"{\"x\":1}"}},` +
		`{"key":"big","value":{"stringValue":"18446744073709551615"}},{"key":"requestId","value":{"stringValue":"req-9"}}]`
	if b.String() != want {
		t.Fatalf("attributes\n got %s\nwant %s", b.String(), want)
	}

	// Past 128 attributes the rest are dropped and counted.
	many := make([]slog.Attr, 130)
	for i := range many {
		many[i] = slog.Int(fmt.Sprintf("k%d", i), i)
	}
	rec = toOTLP(r, many, "req-9", t0)
	if len(rec.Attributes) != 128 || rec.Attributes[127].Key != "k127" || rec.DroppedAttributesCount != 3 {
		t.Fatalf("%d attributes, last %s, dropped %d", len(rec.Attributes), rec.Attributes[len(rec.Attributes)-1].Key, rec.DroppedAttributesCount)
	}
}

type collector struct {
	mu       sync.Mutex
	status   []int // answered in turn; the last repeats
	header   http.Header
	bodies   [][]byte
	headers  []http.Header
	paths    []string
	received chan struct{}
}

func newCollector(t *testing.T) (*collector, *httptest.Server) {
	c := &collector{status: []int{200}, header: http.Header{}, received: make(chan struct{}, 100)}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	return c, srv
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.bodies = append(c.bodies, b)
	c.headers = append(c.headers, r.Header.Clone())
	c.paths = append(c.paths, r.URL.Path)
	status := c.status[0]
	if len(c.status) > 1 {
		c.status = c.status[1:]
	}
	for k, v := range c.header {
		w.Header()[k] = v
	}
	c.mu.Unlock()
	w.WriteHeader(status)
	c.received <- struct{}{}
}

func (c *collector) answer(status ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = status
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

// ── a protobuf reader for the tests ─────────────────────────────────────

type pbField struct {
	num, wire int
	n         uint64 // varint, fixed64
	b         []byte // length-delimited
}

func pbDecode(t *testing.T, b []byte) []pbField {
	t.Helper()
	var out []pbField
	for len(b) > 0 {
		tag, k := binary.Uvarint(b)
		if k <= 0 {
			t.Fatalf("bad tag in %x", b)
		}
		b = b[k:]
		f := pbField{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			f.n, k = binary.Uvarint(b)
			if k <= 0 {
				t.Fatalf("bad varint")
			}
			b = b[k:]
		case 1:
			f.n, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, k := binary.Uvarint(b)
			if k <= 0 || uint64(len(b)-k) < l {
				t.Fatalf("bad length")
			}
			f.b, b = b[k:k+int(l)], b[k+int(l):]
		default:
			t.Fatalf("unexpected wire type %d", f.wire)
		}
		out = append(out, f)
	}
	return out
}

func pbAll(fields []pbField, num int) []pbField {
	var out []pbField
	for _, f := range fields {
		if f.num == num {
			out = append(out, f)
		}
	}
	return out
}

func pbOne(t *testing.T, fields []pbField, num int) pbField {
	t.Helper()
	all := pbAll(fields, num)
	if len(all) != 1 {
		t.Fatalf("field %d appears %d times", num, len(all))
	}
	return all[0]
}

// pbKVs reads repeated KeyValue fields as "key=value" with scalar values
// printed as Go values.
func pbKVs(t *testing.T, fields []pbField, num int) string {
	t.Helper()
	var parts []string
	for _, f := range pbAll(fields, num) {
		kvf := pbDecode(t, f.b)
		v := pbDecode(t, pbOne(t, kvf, 2).b)[0]
		var val any
		switch v.num {
		case 1:
			val = string(v.b)
		case 2:
			val = v.n == 1
		case 3:
			val = int64(v.n)
		case 4:
			val = math.Float64frombits(v.n)
		}
		parts = append(parts, fmt.Sprintf("%s=%v", pbOne(t, kvf, 1).b, val))
	}
	return strings.Join(parts, ",")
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
	if !strings.Contains(console.String(), `"endpoint":"`+srv.URL+`/v1/logs","protocol":"http/protobuf","msg":"Exporting logs over OTLP"`) {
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
	if c.paths[0] != "/v1/logs" || c.headers[0].Get("Content-Type") != "application/x-protobuf" ||
		c.headers[0].Get("Authorization") != "Bearer logs" || c.headers[0].Get("X-Team") != "core" ||
		c.headers[0].Get("Content-Encoding") != "" {
		t.Fatalf("path %s headers %v", c.paths[0], c.headers[0])
	}

	request := pbDecode(t, c.bodies[0])
	resourceLogs := pbDecode(t, pbOne(t, request, 1).b)
	resource := pbDecode(t, pbOne(t, resourceLogs, 1).b)
	if got := pbKVs(t, resource, 1); got != "deployment.environment=prod,service.name=MyApp" {
		t.Fatalf("resource %s", got)
	}
	scopeLogs := pbDecode(t, pbOne(t, resourceLogs, 2).b)
	scope := pbDecode(t, pbOne(t, scopeLogs, 1).b)
	records := pbAll(scopeLogs, 2)
	if string(pbOne(t, scope, 1).b) != "groot" || len(scope) != 1 || len(records) != 2 {
		t.Fatalf("scope %v, %d records", scope, len(records))
	}
	// The start line is exported too (the forwarder is added before it is
	// logged, as in groot), then the error record.
	first := pbDecode(t, records[0].b)
	if body := pbDecode(t, pbOne(t, first, 5).b); string(body[0].b) != "Exporting logs over OTLP" {
		t.Fatalf("first record %v", first)
	}
	rec := pbDecode(t, records[1].b)
	body := pbDecode(t, pbOne(t, rec, 5).b)
	if pbOne(t, rec, 2).n != 17 || string(pbOne(t, rec, 3).b) != "ERROR" || string(body[0].b) != "save failed" ||
		pbOne(t, rec, 1).n == 0 || pbOne(t, rec, 1).n%1e6 != 0 || pbOne(t, rec, 11).n == 0 {
		t.Fatalf("record %v", rec)
	}
	wantAttrs := "service=myapp,exception.type=*errors.errorString,exception.message=disk full," +
		"attempt=2,ratio=0.5,final=true,password=[REDACTED],requestId=req-1"
	if got := pbKVs(t, rec, 6); got != wantAttrs {
		t.Fatalf("attributes\n got %s\nwant %s", got, wantAttrs)
	}

	// After shutdown the forwarder is detached: nothing more is queued.
	log.Error("after shutdown")
	if err := exp.Flush(context.Background()); err != nil || c.count() != 1 {
		t.Fatalf("exported after shutdown: %v %d", err, c.count())
	}
}

func TestExportJSONWithGzip(t *testing.T) {
	c, srv := newCollector(t)
	h := New(Options{Level: "info", Out: io.Discard})
	cfg := config.Default(config.Env{Mode: "test"})
	cfg.App.Name = "MyApp"
	vars := config.MapEnv(map[string]string{
		"OTEL_EXPORTER_OTLP_PROTOCOL":         "http/json",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION": "lz4", // invalid: falls through
		"OTEL_EXPORTER_OTLP_COMPRESSION":      "gzip",
	})
	exp := StartExportFromEnv(config.Env{OTLPEndpoint: srv.URL}, &cfg, vars, h)
	if exp == nil {
		t.Fatal("export did not start")
	}
	if err := exp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.count() != 1 || c.headers[0].Get("Content-Type") != "application/json" || c.headers[0].Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d requests, headers %v", c.count(), c.headers)
	}
	z, err := gzip.NewReader(bytes.NewReader(c.bodies[0]))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(z)
	prefix := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"MyApp"}}]},` +
		`"scopeLogs":[{"scope":{"name":"groot"},"logRecords":[{"timeUnixNano":"`
	if !strings.HasPrefix(string(body), prefix) ||
		!strings.Contains(string(body), `"severityNumber":9,"severityText":"INFO","body":{"stringValue":"Exporting logs over OTLP"},"attributes":[{"key":"endpoint","value":{"stringValue":"`+srv.URL+`/v1/logs"}},{"key":"protocol","value":{"stringValue":"http/json"}}]}]}]}]}`) {
		t.Fatalf("body %s", body)
	}
}

func TestExportOverTLSFromEnv(t *testing.T) {
	c := &collector{status: []int{200}, header: http.Header{}, received: make(chan struct{}, 10)}
	srv := httptest.NewTLSServer(c)
	t.Cleanup(srv.Close)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	// Without the certificate the collector is not trusted.
	plain := NewExporter(Plan{URL: srv.URL + "/v1/logs", Protocol: ProtocolProtobuf}, ExportOptions{ServiceName: "app"})
	defer plain.Shutdown(context.Background())
	slog.New(plain).Info("untrusted")
	if err := plain.Flush(context.Background()); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err %v", err)
	}

	tlsConfig := TLSFromEnv(config.MapEnv(map[string]string{"OTEL_EXPORTER_OTLP_CERTIFICATE": caFile}))
	exp := NewExporter(Plan{URL: srv.URL + "/v1/logs", Protocol: ProtocolProtobuf}, ExportOptions{ServiceName: "app", TLS: tlsConfig})
	defer exp.Shutdown(context.Background())
	slog.New(exp).Info("trusted")
	if err := exp.Flush(context.Background()); err != nil || c.count() != 1 {
		t.Fatalf("err %v, %d requests", err, c.count())
	}
	if TLSFromEnv(config.MapEnv(nil)) != nil {
		t.Fatal("TLS settings with no variables")
	}
}

func TestServiceNameFromEnvWins(t *testing.T) {
	exp := NewExporter(Plan{URL: "http://unused", Protocol: ProtocolJSON}, ExportOptions{
		ServiceName: "App", EnvServiceName: "svc", ResourceAttributes: "service.name=res",
	})
	defer exp.Shutdown(context.Background())
	if got := resourceText(exp.s.resource); got != "service.name=svc" {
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
	if exp := StartExportFromEnv(config.Env{OTLPEndpoint: "http://a"}, &config.Config{}, config.MapEnv(map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}), h); exp != nil {
		t.Fatal("started")
	}
	if !strings.Contains(out.String(), "OTLP protocol grpc is not supported; use http/protobuf or http/json.") {
		t.Fatalf("%s", out.String())
	}
	out.Reset()
	if exp := StartExportFromEnv(config.Env{}, &config.Config{}, config.MapEnv(nil), h); exp != nil || out.Len() != 0 {
		t.Fatalf("quiet default logged %q", out.String())
	}
}

func TestBatchingAndScheduledExport(t *testing.T) {
	c, srv := newCollector(t)
	exp := NewExporter(Plan{URL: srv.URL + "/v1/logs", Protocol: ProtocolJSON}, ExportOptions{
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
	if n := strings.Count(string(c.bodies[0]), `"severityText"`); n != 2 {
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
		total += strings.Count(string(b), `"severityText"`)
	}
	c.mu.Unlock()
	if total != 3 {
		t.Fatalf("exported %d of the queued records, want 3", total)
	}
}

// fakeSleep records the retry waits instead of sleeping.
func fakeSleep(exp *Exporter) *[]time.Duration {
	var waits []time.Duration
	exp.s.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	exp.s.jitter = func() float64 { return 0 }
	return &waits
}

func TestRetries(t *testing.T) {
	cases := []struct {
		name       string
		status     []int
		retryAfter string
		requests   int
		waits      string
		err        string
	}{
		{"retryable statuses back off 1 s ×1.5 up to 5 s, 5 retries", []int{503, 429, 502, 504, 503, 503}, "", 6, "[1s 1.5s 2.25s 3.375s 5s]", "otlp export: collector answered 503"},
		{"a retry that succeeds", []int{503, 200}, "", 2, "[1s]", ""},
		{"Retry-After seconds", []int{429, 200}, "3", 2, "[3s]", ""},
		{"Retry-After 0 retries now", []int{429, 200}, "0", 2, "[0s]", ""},
		{"Retry-After past the export timeout stops", []int{503, 200}, "30", 1, "[]", "otlp export: collector answered 503"},
		{"other statuses are not retried", []int{500, 200}, "", 1, "[]", "otlp export: collector answered 500"},
		{"client errors are not retried", []int{400, 200}, "", 1, "[]", "otlp export: collector answered 400"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			col, srv := newCollector(t)
			col.answer(c.status...)
			if c.retryAfter != "" {
				col.header.Set("Retry-After", c.retryAfter)
			}
			exp := NewExporter(Plan{URL: srv.URL, Protocol: ProtocolProtobuf}, ExportOptions{ServiceName: "app", ScheduledDelay: time.Hour})
			defer exp.Shutdown(context.Background())
			waits := fakeSleep(exp)
			slog.New(exp).Info("hello")
			err := exp.Flush(context.Background())
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if col.count() != c.requests || fmt.Sprint(*waits) != c.waits || gotErr != c.err {
				t.Fatalf("%d requests, waits %v, err %q", col.count(), *waits, gotErr)
			}
		})
	}
}

func TestRetryOnRefusedConnection(t *testing.T) {
	_, srv := newCollector(t)
	url := srv.URL
	srv.Close()
	exp := NewExporter(Plan{URL: url, Protocol: ProtocolProtobuf}, ExportOptions{ServiceName: "app", ScheduledDelay: time.Hour})
	defer exp.Shutdown(context.Background())
	waits := fakeSleep(exp)
	slog.New(exp).Info("hello")
	if err := exp.Flush(context.Background()); err == nil || len(*waits) != 5 {
		t.Fatalf("err %v, waits %v", err, *waits)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := map[string]time.Duration{
		"5":                             5 * time.Second,
		" 7abc":                         7 * time.Second,
		"-3":                            0,
		"Fri, 02 Jan 2026 03:04:15 GMT": 10 * time.Second,
		"Fri, 02 Jan 2026 03:04:00 GMT": 0,
		"soon":                          0,
		"":                              0,
	}
	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}

func TestBackoffAfterFailure(t *testing.T) {
	c, srv := newCollector(t)
	c.answer(500)
	now := t0
	exp := NewExporter(Plan{URL: srv.URL, Protocol: ProtocolProtobuf}, ExportOptions{
		ServiceName: "app", ScheduledDelay: time.Hour, Now: func() time.Time { return now },
	})
	defer exp.Shutdown(context.Background())
	log := slog.New(exp)

	log.Info("first")
	if err := exp.Flush(context.Background()); err == nil || err.Error() != "otlp export: collector answered 500" {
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
	c.answer(200)
	now = now.Add(time.Millisecond)
	log.Info("recovered")
	if err := exp.Flush(context.Background()); err != nil || c.count() != 3 {
		t.Fatalf("err %v, %d requests", err, c.count())
	}
}
