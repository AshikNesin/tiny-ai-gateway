package settings

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/schema"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/sqlitedb"
)

type harness struct {
	srv *httptest.Server
	db  *sql.DB
	now time.Time
}

func newServer(t *testing.T) *harness {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := schema.Migrate(db); err != nil {
		t.Fatal(err)
	}
	h := &harness{db: db, now: time.Date(2026, 3, 4, 5, 6, 7, 890_000_000, time.UTC)}
	svc := New(db, Options{Now: func() time.Time { return h.now }})
	rt := api.NewRouter(http.NewServeMux()).Group("/api/v1")
	svc.Register(rt)
	h.srv = httptest.NewServer(rt.Mux())
	t.Cleanup(h.srv.Close)
	return h
}

type reply struct {
	status int
	raw    string
	body   struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code    string              `json:"code"`
			Message string              `json:"message"`
			Details map[string][]string `json:"details"`
		} `json:"error"`
	}
}

func (h *harness) do(t *testing.T, method, path, body string) reply {
	t.Helper()
	req, _ := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var r reply
	r.status = res.StatusCode
	if res.StatusCode == http.StatusNoContent {
		return r
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	r.raw = string(raw)
	if err := json.Unmarshal([]byte(r.raw), &r.body); err != nil {
		t.Fatalf("%s %s: decode %q: %v", method, path, r.raw, err)
	}
	return r
}

func TestUpsertListGetDelete(t *testing.T) {
	h := newServer(t)

	put := h.do(t, "PUT", "/api/v1/settings/theme", `{"value":{"mode":"dark"},"metadata":{"description":"UI theme"}}`)
	if put.status != 200 {
		t.Fatalf("PUT status %d: %s", put.status, put.raw)
	}
	want := `{"key":"theme","value":{"mode":"dark"},"metadata":{"description":"UI theme","updatedAt":"2026-03-04T05:06:07.890Z"}}`
	if string(put.body.Data) != want {
		t.Fatalf("PUT data\n got %s\nwant %s", put.body.Data, want)
	}

	h.do(t, "PUT", "/api/v1/settings/limit", `{"value":10}`)

	all := h.do(t, "GET", "/api/v1/settings", "")
	wantAll := `[{"key":"limit","value":10,"metadata":{"updatedAt":"2026-03-04T05:06:07.890Z"}},` + want + `]`
	if all.status != 200 || string(all.body.Data) != wantAll {
		t.Fatalf("GET all %d\n got %s\nwant %s", all.status, all.body.Data, wantAll)
	}

	one := h.do(t, "GET", "/api/v1/settings/theme", "")
	if one.status != 200 || string(one.body.Data) != want {
		t.Fatalf("GET one %d %s", one.status, one.body.Data)
	}

	if r := h.do(t, "DELETE", "/api/v1/settings/theme", ""); r.status != 204 {
		t.Fatalf("DELETE status %d", r.status)
	}
	missing := h.do(t, "GET", "/api/v1/settings/theme", "")
	if missing.status != 404 || missing.body.Error.Code != "NOT_FOUND" || missing.body.Error.Message != "App Setting 'theme' not found" {
		t.Fatalf("GET deleted: %d %s", missing.status, missing.raw)
	}
	again := h.do(t, "DELETE", "/api/v1/settings/theme", "")
	if again.status != 404 || again.body.Error.Message != "App Setting 'theme' not found" {
		t.Fatalf("DELETE again: %d %s", again.status, again.raw)
	}
}

func TestStoredInKvNamespace(t *testing.T) {
	h := newServer(t)
	h.do(t, "PUT", "/api/v1/settings/flags", `{"value":true}`)
	var raw string
	if err := h.db.QueryRow(`SELECT value FROM kv WHERE key = 'APP_SETTING:flags'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if want := `{"key":"flags","value":true,"metadata":{"updatedAt":"2026-03-04T05:06:07.890Z"}}`; raw != want {
		t.Fatalf("kv row %s, want %s", raw, want)
	}
}

func TestCreateRefusesExistingKey(t *testing.T) {
	h := newServer(t)
	created := h.do(t, "POST", "/api/v1/settings", `{"key":"  flags ","value":{"beta":true},"metadata":{"description":"Feature flags"},"extra":1}`)
	if created.status != 201 {
		t.Fatalf("POST status %d: %s", created.status, created.raw)
	}
	if want := `{"key":"flags","value":{"beta":true},"metadata":{"description":"Feature flags","updatedAt":"2026-03-04T05:06:07.890Z"}}`; string(created.body.Data) != want {
		t.Fatalf("POST data %s", created.body.Data)
	}

	h.now = h.now.Add(time.Hour)
	again := h.do(t, "POST", "/api/v1/settings", `{"key":"flags","value":{}}`)
	if again.status != 409 || again.body.Error.Code != "CONFLICT" || again.body.Error.Message != "App Setting 'flags' already exists" {
		t.Fatalf("POST again: %d %s", again.status, again.raw)
	}
	kept := h.do(t, "GET", "/api/v1/settings/flags", "")
	if !strings.Contains(string(kept.body.Data), `"value":{"beta":true}`) {
		t.Fatalf("kept %s", kept.body.Data)
	}

	saved := h.do(t, "PUT", "/api/v1/settings/flags", `{"value":{"beta":false}}`)
	if want := `{"key":"flags","value":{"beta":false},"metadata":{"updatedAt":"2026-03-04T06:06:07.890Z"}}`; saved.status != 200 || string(saved.body.Data) != want {
		t.Fatalf("PUT %d %s", saved.status, saved.body.Data)
	}
}

func TestValidation(t *testing.T) {
	h := newServer(t)
	cases := []struct {
		name, method, path, body string
		message                  string
		details                  map[string][]string
	}{
		{"blank key", "POST", "/api/v1/settings", `{"key":"   ","value":1}`, "Validation failed", map[string][]string{"key": {"Key is required"}}},
		{"missing key", "POST", "/api/v1/settings", `{"value":1}`, "Validation failed", map[string][]string{"key": {"Invalid input: expected string, received undefined"}}},
		{"numeric key", "POST", "/api/v1/settings", `{"key":5}`, "Validation failed", map[string][]string{"key": {"Invalid input: expected string, received number"}}},
		{"bad description", "PUT", "/api/v1/settings/x", `{"metadata":{"description":3}}`, "Validation failed", map[string][]string{"metadata.description": {"Invalid input: expected string, received number"}}},
		{"array body", "PUT", "/api/v1/settings/x", `[1]`, "Validation failed", map[string][]string{"global": {"Invalid input: expected object, received array"}}},
		{"bad json", "PUT", "/api/v1/settings/x", `{"value":`, "Invalid JSON body", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := h.do(t, c.method, c.path, c.body)
			if r.status != 400 || r.body.Error.Code != "VALIDATION_ERROR" || r.body.Error.Message != c.message {
				t.Fatalf("%d %s", r.status, r.raw)
			}
			gotDetails, _ := json.Marshal(r.body.Error.Details)
			wantDetails, _ := json.Marshal(c.details)
			if string(gotDetails) != string(wantDetails) {
				t.Fatalf("details %s, want %s", gotDetails, wantDetails)
			}
		})
	}
}

func TestEncodedKey(t *testing.T) {
	h := newServer(t)
	r := h.do(t, "PUT", "/api/v1/settings/a%2Fb", `{"value":"x"}`)
	if r.status != 200 || !strings.HasPrefix(string(r.body.Data), `{"key":"a/b"`) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}
