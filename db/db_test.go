package db

import (
	"path/filepath"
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
	rows, _ := d.RecentRequests(10, "abc", time.Time{})
	if len(rows) != 1 || rows[0].CostUSD != 0.5 {
		t.Fatalf("recent = %+v", rows)
	}
	// since drops rows older than it: none here is from the future.
	if rows, _ := d.RecentRequests(10, "", time.Now().Add(time.Hour)); len(rows) != 0 {
		t.Fatalf("recent since the future = %+v", rows)
	}
	if rows, _ := d.RecentRequests(10, "", time.Now().Add(-time.Hour)); len(rows) != 1 {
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
	rows, _ := d.RecentRequests(10, "", time.Time{})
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
	if n, _ := d.PruneBodies(time.Now().Add(time.Hour)); n != 1 {
		t.Fatalf("pruned %d", n)
	}
}
