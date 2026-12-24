package gateway

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/mockllm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// TestUpgradeFromV1 opens a database written by the gateway before the
// rewrite (testdata/make-v1-db.sh) and checks that everything carries over
// with no manual step: keys, sealed provider keys, config, spend, history
// and stored bodies.
func TestUpgradeFromV1(t *testing.T) {
	t.Setenv(MasterKeyEnv, "v1-fixture-secret-key-not-a-real-one")
	src, err := os.ReadFile("testdata/v1.db")
	if err != nil {
		t.Fatal(err)
	}
	keyText, _ := os.ReadFile("testdata/v1-key.txt")
	key := strings.TrimSpace(string(keyText))
	path := filepath.Join(t.TempDir(), "gateway.db")
	os.WriteFile(path, src, 0o600)

	d, err := store.Open(path) // runs the new migrations
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	// The spend in the fixture is for 2026-12.
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s, err := New(Options{DB: d, Now: func() time.Time { return now }, flushEvery: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx); close(ran) }()
	t.Cleanup(func() { cancel(); <-ran })

	snap := s.Snapshot()
	// Config: models, routes and settings came through.
	if snap.Models["fast"] == nil || snap.Routes["smart"] == nil || snap.Defaults.RetentionDays != 400 || snap.Defaults.KeyLimits.RPM != 600 {
		t.Fatalf("config lost: models %v routes %v defaults %+v", snap.Models, snap.Routes, snap.Defaults)
	}
	// The key pasted on the old admin page decrypts with the same secret key.
	p := snap.Provider("pasted")
	if p == nil || len(p.Keys) != 1 || p.Keys[0].Secret.Reveal() != "sk-pasted-fixture" {
		t.Fatalf("sealed provider key: %+v", p)
	}
	// Keys: the live one with its limits, the revoked one still revoked.
	id, _, _ := ParseKey(key)
	k := snap.Keys[id]
	if k == nil || k.BudgetUSD != 5 || !k.Allows("smart") || k.Allows("other") || !k.LogBodies {
		t.Fatalf("key: %+v", k)
	}
	revoked := 0
	for _, c := range snap.Keys {
		if c.Revoked {
			revoked++
		}
	}
	if revoked != 1 {
		t.Fatalf("revoked keys: %d", revoked)
	}
	// Spend: this month's total was loaded.
	if got := nanoToUSD(s.meters.Get(id).Spend.Load()); math.Abs(got-0.054) > 1e-9 {
		t.Fatalf("spend = %v, want 0.054", got)
	}
	// History and bodies.
	rows, err := d.RecentRequests(10, store.RequestFilter{})
	if err != nil || len(rows) != 3 || rows[0].App != "" || rows[0].Client != "" {
		t.Fatalf("history: %d rows, %v", len(rows), err)
	}
	if b, err := d.RequestBody(rows[0].ID); err != nil || len(b.Request) == 0 {
		t.Fatalf("stored body: %v", err)
	}

	// Point the providers at a live mock (the fixture's mock is gone),
	// keeping the sealed key as the admin page would.
	mock := mockllm.New()
	ms := httptest.NewServer(mock)
	t.Cleanup(ms.Close)
	h := s.Handler()
	admin := func(method, path, body string) int {
		req := httptest.NewRequest(method, "/backstage"+path, strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost:8080"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Code
	}
	version := func() int64 { v, _ := d.ConfigVersion(); return v }
	for _, name := range []string{"mock", "pasted"} {
		keys := `[]`
		if name == "pasted" {
			keys = `[{"keep":0}]`
		}
		admin("PUT", "/api/config/providers/"+name, fmt.Sprintf(
			`{"version":%d,"provider":{"kind":"openai_compatible","base_url":%q,"allow_private":true,"keys":%s}}`,
			version(), ms.URL+"/v1", keys))
	}

	chat := func(model string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody(model, false)))
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, m := range []string{"fast", "smart", "pasted/mock_tokens3"} {
		if w := chat(m); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", m, w.Code, w.Body)
		}
	}
	if got := mock.LastAuth(); got != "Bearer sk-pasted-fixture" {
		t.Fatalf("the pasted key reached the provider as %q", got)
	}
	// The old revoked key is refused.
	var revokedID string
	for _, c := range snap.Keys {
		if c.Revoked {
			revokedID = c.ID
		}
	}
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(chatBody("fast", false)))
	req.Header.Set("Authorization", "Bearer tgw_"+revokedID+"_"+strings.Repeat("x", 43))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("revoked key: %d", w.Code)
	}
	// New rows go next to the old ones, with the new columns.
	for range 200 {
		if rows, _ := d.RecentRequests(10, store.RequestFilter{}); len(rows) >= 6 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("new requests were not logged next to the old ones")
}
