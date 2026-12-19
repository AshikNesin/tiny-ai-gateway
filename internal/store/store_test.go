package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeysAndBatch(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	v1, _ := d.KeysVersion()
	rpm := int64(60)
	if err := d.CreateKey(KeyRecord{ID: "abc", SecretHash: []byte{1, 2}, Name: "app", Models: []string{"smart"}, RPM: &rpm}); err != nil {
		t.Fatal(err)
	}
	v2, _ := d.KeysVersion()
	if v1 == v2 {
		t.Fatal("version did not change after create")
	}
	keys, err := d.ListKeys()
	if err != nil || len(keys) != 1 || keys[0].Models[0] != "smart" || *keys[0].RPM != 60 {
		t.Fatalf("ListKeys = %+v, %v", keys, err)
	}
	if err := d.RevokeKey("abc"); err != nil {
		t.Fatal(err)
	}
	if err := d.RevokeKey("abc"); err != ErrAlreadyRevoked {
		t.Fatalf("revoke twice = %v", err)
	}
	if err := d.RevokeKey("nope"); err != ErrNotFound {
		t.Fatalf("revoke missing = %v", err)
	}
	keys, _ = d.ListKeys()
	if keys[0].RevokedAt == nil {
		t.Fatal("not revoked")
	}

	err = d.WriteBatch([]RequestRow{{ID: "r1", TS: Now(), KeyID: "abc", Mode: "unified", Status: 200, TotalMs: 5, CostUSD: 0.5}},
		nil, []SpendRow{{KeyID: "abc", Month: "2026-12", CostUSD: 0.5, Requests: 1}})
	if err != nil {
		t.Fatal(err)
	}
	// Spend rows hold absolute totals: writing again replaces, not adds.
	if err := d.WriteBatch(nil, nil, []SpendRow{{KeyID: "abc", Month: "2026-12", CostUSD: 0.75, Requests: 2}}); err != nil {
		t.Fatal(err)
	}
	sp, _ := d.LoadSpend("2026-12")
	if len(sp) != 1 || sp[0].CostUSD != 0.75 {
		t.Fatalf("spend = %+v", sp)
	}
	rows, _ := d.RecentRequests(10, RequestFilter{Key: "abc"})
	if len(rows) != 1 || rows[0].CostUSD != 0.5 {
		t.Fatalf("recent = %+v", rows)
	}
	// since drops rows older than it: none here is from the future.
	if rows, _ := d.RecentRequests(10, RequestFilter{Since: time.Now().Add(time.Hour)}); len(rows) != 0 {
		t.Fatalf("recent since the future = %+v", rows)
	}
	if rows, _ := d.RecentRequests(10, RequestFilter{Since: time.Now().Add(-time.Hour)}); len(rows) != 1 {
		t.Fatalf("recent since an hour ago = %+v", rows)
	}
	sum, _ := d.UsageSummary(time.Now().Add(-time.Hour), "key")
	if len(sum) != 1 || sum[0].Requests != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	n, _ := d.PruneRequests(time.Now().Add(time.Hour))
	if n != 1 {
		t.Fatalf("pruned %d", n)
	}
}

func TestBodies(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.CreateKey(KeyRecord{ID: "abc", SecretHash: []byte{1}, Name: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetLogBodies("abc", true); err != nil {
		t.Fatal(err)
	}
	if err := d.SetLogBodies("nope", true); err != ErrNotFound {
		t.Fatalf("missing key = %v", err)
	}
	keys, _ := d.ListKeys()
	if !keys[0].LogBodies {
		t.Fatal("log_bodies not stored")
	}
	ts := Now()
	err = d.WriteBatch([]RequestRow{{ID: "r1", TS: ts, KeyID: "abc", Mode: "unified", Status: 200},
		{ID: "r2", TS: ts, KeyID: "abc", Mode: "unified", Status: 200}},
		[]BodyRow{{RequestID: "r1", TS: ts, KeyID: "abc", Request: `{"q":1}`, Response: `{"a":2}`, ResponseTruncated: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := d.RecentRequests(10, RequestFilter{})
	has := map[string]bool{}
	for _, r := range rows {
		has[r.ID] = r.HasBody
	}
	if !has["r1"] || has["r2"] {
		t.Fatalf("has_body = %v", has)
	}
	b, err := d.RequestBody("r1")
	if err != nil || b.Request != `{"q":1}` || b.Response != `{"a":2}` || !b.ResponseTruncated || b.RequestTruncated {
		t.Fatalf("body = %+v, %v", b, err)
	}
	if _, err := d.RequestBody("r2"); err != ErrNotFound {
		t.Fatalf("no body = %v", err)
	}

	// Bodies are stored compressed (ADR-0034): a large, repetitive prompt
	// takes a fraction of its size on disk and reads back the same.
	big := strings.Repeat(`{"role":"tool","content":"package main\nfunc main() {}\n"},`, 20000)
	if err := d.WriteBatch(nil, []BodyRow{{RequestID: "r3", TS: ts, KeyID: "abc", Request: big, Response: "data: {}\n\n"}}, nil); err != nil {
		t.Fatal(err)
	}
	var stored int
	var enc string
	d.QueryRow(`SELECT length(request), encoding FROM request_bodies WHERE request_id = 'r3'`).Scan(&stored, &enc)
	if enc != "gzip" || stored*10 > len(big) {
		t.Fatalf("stored %d bytes of %d, encoding %q", stored, len(big), enc)
	}
	if b, err := d.RequestBody("r3"); err != nil || b.Request != big || b.Response != "data: {}\n\n" {
		t.Fatalf("compressed body read back wrong: %v", err)
	}
	// Rows written before compression are plain text, and still read.
	if _, err := d.Exec(`INSERT INTO request_bodies (request_id, ts, key_id, request, response) VALUES ('r4', ?, 'abc', 'old q', 'old a')`, ts); err != nil {
		t.Fatal(err)
	}
	if b, err := d.RequestBody("r4"); err != nil || b.Request != "old q" || b.Response != "old a" {
		t.Fatalf("plain body = %+v, %v", b, err)
	}

	if n, _ := d.PruneBodies(time.Now().Add(time.Hour)); n != 3 {
		t.Fatalf("pruned %d", n)
	}
}

// A stream that broke after its first byte is logged with status 200, but
// the summary counts it as an error, as the Requests page does.
func TestSummaryCountsTruncatedStreamsAsErrors(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows := []RequestRow{
		{ID: "ok", TS: Now(), KeyID: "k", Mode: "unified", Status: 200},
		{ID: "cut", TS: Now(), KeyID: "k", Mode: "unified", Status: 200, StreamTruncated: true},
		{ID: "bad", TS: Now(), KeyID: "k", Mode: "unified", Status: 503},
		{ID: "client", TS: Now(), KeyID: "k", Mode: "unified", Status: 429}, // the client's: not an error here
	}
	if err := d.WriteBatch(rows, nil, nil); err != nil {
		t.Fatal(err)
	}
	sum, _ := d.UsageSummary(time.Now().Add(-time.Hour), "key")
	if len(sum) != 1 || sum[0].Requests != 4 || sum[0].Errors != 2 {
		t.Fatalf("summary = %+v, want 4 requests and 2 errors", sum)
	}
}

func TestPruneKeepsBodiesNoLongerThanRows(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	old := time.Now().AddDate(0, 0, -10).UTC().Format(TimeFormat)
	if err := d.WriteBatch([]RequestRow{{ID: "r", TS: old, KeyID: "k", Mode: "unified", Status: 200}},
		[]BodyRow{{RequestID: "r", TS: old, KeyID: "k", Request: "{}"}}, nil); err != nil {
		t.Fatal(err)
	}
	// Bodies are kept 30 days but rows only 5: both go.
	req, bodies, err := d.Prune(time.Now(), 5, 30)
	if err != nil || req != 1 || bodies != 1 {
		t.Fatalf("pruned %d rows, %d bodies, err %v", req, bodies, err)
	}
}

func TestAppAndClient(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	err = d.WriteBatch([]RequestRow{
		{ID: "a", TS: Now(), KeyID: "k1", Mode: "unified", Status: 200, App: "notes"},
		{ID: "b", TS: Now(), KeyID: "tailnet", Mode: "unified", Status: 200, App: "notes", Client: "laptop"},
		{ID: "c", TS: Now(), KeyID: "tailnet", Mode: "unified", Status: 200, Client: "phone"},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := d.RecentRequests(10, RequestFilter{App: "notes"})
	if len(rows) != 2 {
		t.Fatalf("app filter = %+v", rows)
	}
	rows, _ = d.RecentRequests(10, RequestFilter{Client: "laptop"})
	if len(rows) != 1 || rows[0].App != "notes" || rows[0].KeyID != "tailnet" {
		t.Fatalf("client filter = %+v", rows)
	}
	got := map[string]int64{}
	sum, _ := d.UsageSummary(time.Now().Add(-time.Hour), "machine")
	for _, g := range sum {
		got[g.Group] = g.Requests
	}
	if got[""] != 1 || got["laptop"] != 1 || got["phone"] != 1 {
		t.Fatalf("by machine = %+v", sum)
	}
	sum, _ = d.UsageSummary(time.Now().Add(-time.Hour), "app")
	if len(sum) != 2 {
		t.Fatalf("by app = %+v", sum)
	}
}
