package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// adminCall sends one request to the admin API as the admin page would,
// and decodes the JSON answer.
func (g *gw) adminCall(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost:8081"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (g *gw) fileVersion(t *testing.T) string {
	t.Helper()
	code, f := g.adminCall(t, "GET", "/api/config/file", "")
	if code != 200 {
		t.Fatalf("config file: %d %v", code, f)
	}
	return f["version"].(string)
}

func TestAdminEditModelsAndRoutes(t *testing.T) {
	g := newGateway(t)
	path := g.st.path
	before, _ := os.ReadFile(path)

	code, f := g.adminCall(t, "GET", "/api/config/file", "")
	if code != 200 || f["writable"] != true {
		t.Fatalf("file: %d %v", code, f)
	}
	var fast map[string]any
	for _, m := range f["models"].([]any) {
		if m.(map[string]any)["name"] == "fast" {
			fast = m.(map[string]any)
		}
	}
	if used, _ := json.Marshal(fast["used_by"]); !strings.Contains(string(used), "fallback of resilient") {
		t.Fatalf("fast used_by: %s", used)
	}
	v := f["version"].(string)

	// A dry run returns the diff and changes nothing.
	body := `{"version":"` + v + `","dry_run":true,"model":{"provider":"oai","upstream_model":"mock_tokens2","price":{"input_per_mtok":1,"output_per_mtok":3}}}`
	code, out := g.adminCall(t, "PUT", "/api/config/models/cheap", body)
	if code != 200 || out["saved"] != false {
		t.Fatalf("dry run: %d %v", code, out)
	}
	if d, _ := json.Marshal(out["diff"]); !strings.Contains(string(d), "upstream_model: mock_tokens2") {
		t.Fatalf("diff: %s", d)
	}
	if now, _ := os.ReadFile(path); string(now) != string(before) {
		t.Fatal("a dry run wrote the file")
	}

	// Saving writes the file, keeps the old one, and the model works at once.
	code, out = g.adminCall(t, "PUT", "/api/config/models/cheap", strings.Replace(body, `"dry_run":true`, `"dry_run":false`, 1))
	if code != 200 || out["saved"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	if prev, _ := os.ReadFile(path + ".prev"); string(prev) != string(before) {
		t.Fatal("gateway.yaml.prev is not the old file")
	}
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("cheap", false)); r.StatusCode != 200 {
		t.Fatalf("new model not served: %d", r.StatusCode)
	}

	// The page's copy is now stale: a change based on it is refused.
	code, out = g.adminCall(t, "PUT", "/api/config/models/cheap", body)
	if code != 409 {
		t.Fatalf("stale version: %d %v", code, out)
	}
	v = g.fileVersion(t)

	// A change that would break the config is refused and not written.
	saved, _ := os.ReadFile(path)
	code, out = g.adminCall(t, "PUT", "/api/config/models/bad", `{"version":"`+v+`","model":{"provider":"nope"}}`)
	if code != 422 || !strings.Contains(out["error"].(string), "nope") {
		t.Fatalf("invalid model: %d %v", code, out)
	}
	if now, _ := os.ReadFile(path); string(now) != string(saved) {
		t.Fatal("an invalid change was written")
	}

	// Routes: add one that uses the new model, then delete in the right order.
	code, out = g.adminCall(t, "PUT", "/api/config/routes/budget",
		`{"version":"`+v+`","route":{"deployments":[{"model":"cheap"}],"fallback":["fast"]}}`)
	if code != 200 {
		t.Fatalf("put route: %d %v", code, out)
	}
	v = out["version"].(string)
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("budget", false)); r.StatusCode != 200 {
		t.Fatalf("new route not served: %d", r.StatusCode)
	}
	code, out = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":"`+v+`"}`)
	if code != 422 || !strings.Contains(out["error"].(string), "route budget") {
		t.Fatalf("delete a model in use: %d %v", code, out)
	}
	if code, out = g.adminCall(t, "DELETE", "/api/config/routes/budget", `{"version":"`+v+`"}`); code != 200 {
		t.Fatalf("delete route: %d %v", code, out)
	}
	v = out["version"].(string)
	if code, out = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":"`+v+`"}`); code != 200 {
		t.Fatalf("delete model: %d %v", code, out)
	}
	if code, _ = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":"`+out["version"].(string)+`"}`); code != 404 {
		t.Fatalf("delete missing model: %d", code)
	}
}

func TestAdminUnpricedAndTest(t *testing.T) {
	g := newGateway(t)
	// "claude" has no price, so its cost is not tracked.
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("claude", false)); r.StatusCode != 200 {
		t.Fatalf("chat: %d", r.StatusCode)
	}
	g.lastRow(t)
	_, f := g.adminCall(t, "GET", "/api/config/file", "")
	un, _ := json.Marshal(f["unpriced"])
	if !strings.Contains(string(un), `"upstream_model":"mock_tokens4"`) || !strings.Contains(string(un), `"model":"claude"`) {
		t.Fatalf("unpriced: %s", un)
	}
	if strings.Contains(string(un), "mock_tokens5") {
		t.Fatalf("a priced model is listed as unpriced: %s", un)
	}

	code, out := g.adminCall(t, "POST", "/api/config/models/fast/test", "{}")
	if code != 200 || out["ok"] != true || out["output_tokens"].(float64) == 0 {
		t.Fatalf("test fast: %d %v", code, out)
	}
	code, out = g.adminCall(t, "POST", "/api/config/models/broken/test", "{}")
	if code != 200 || out["ok"] != false || out["status"].(float64) != 503 {
		t.Fatalf("test broken: %d %v", code, out)
	}
}

func TestAdminRefusesCrossSiteRequests(t *testing.T) {
	g := newGateway(t)
	send := func(host, ctype string) int {
		req := httptest.NewRequest("POST", "/api/reload", strings.NewReader("{}"))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", host
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w.Code
	}
	if c := send("127.0.0.1:8081", "text/plain"); c != 415 {
		t.Fatalf("form-style post: %d", c) // what a hostile page can send without asking
	}
	if c := send("evil.example:8081", "application/json"); c != 403 {
		t.Fatalf("rebound host: %d", c)
	}
	if c := send("localhost:8081", "application/json"); c != 200 {
		t.Fatalf("the page's own request: %d", c)
	}
}
