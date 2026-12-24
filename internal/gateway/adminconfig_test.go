package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// adminCall sends one request to the admin API as the admin page would,
// and decodes the JSON answer.
func (g *gw) adminCall(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/backstage"+path, strings.NewReader(body))
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost:8080"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (g *gw) configVersion(t *testing.T) string {
	t.Helper()
	code, f := g.adminCall(t, "GET", "/api/config/all", "")
	if code != 200 {
		t.Fatalf("config: %d %v", code, f)
	}
	return fmt.Sprint(f["version"])
}

func TestAdminEditModelsAndRoutes(t *testing.T) {
	g := newGateway(t)
	code, f := g.adminCall(t, "GET", "/api/config/all", "")
	if code != 200 || f["version"].(float64) != 1 {
		t.Fatalf("the test config was not imported as version 1: %d %v", code, f["version"])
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

	// Saving a model serves it at once.
	body := `{"version":1,"model":{"provider":"oai","upstream_model":"mock_tokens2","price":{"input_per_mtok":1,"output_per_mtok":3}}}`
	code, out := g.adminCall(t, "PUT", "/api/config/models/cheap", body)
	if code != 200 || out["version"].(float64) != 2 {
		t.Fatalf("save: %d %v", code, out)
	}
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("cheap", false)); r.StatusCode != 200 {
		t.Fatalf("new model not served: %d", r.StatusCode)
	}

	// The same body again is based on version 1, which is gone: refused.
	if code, out = g.adminCall(t, "PUT", "/api/config/models/cheap", body); code != 409 {
		t.Fatalf("stale version: %d %v", code, out)
	}

	// A change that would break the config is refused and not saved.
	code, out = g.adminCall(t, "PUT", "/api/config/models/bad", `{"version":2,"model":{"provider":"nope"}}`)
	if code != 422 || !strings.Contains(out["error"].(string), "nope") {
		t.Fatalf("invalid model: %d %v", code, out)
	}
	if v := g.configVersion(t); v != "2" {
		t.Fatalf("an invalid change was saved: version %s", v)
	}

	// Routes: add one that uses the new model, then delete in the right order.
	code, out = g.adminCall(t, "PUT", "/api/config/routes/budget", `{"version":2,"route":{"deployments":[{"model":"cheap"}],"fallback":["fast"]}}`)
	if code != 200 {
		t.Fatalf("put route: %d %v", code, out)
	}
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("budget", false)); r.StatusCode != 200 {
		t.Fatalf("new route not served: %d", r.StatusCode)
	}
	code, out = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":3}`)
	if code != 422 || !strings.Contains(out["error"].(string), "route budget") {
		t.Fatalf("delete a model in use: %d %v", code, out)
	}
	if code, out = g.adminCall(t, "DELETE", "/api/config/routes/budget", `{"version":3}`); code != 200 {
		t.Fatalf("delete route: %d %v", code, out)
	}
	if code, out = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":4}`); code != 200 {
		t.Fatalf("delete model: %d %v", code, out)
	}
	if code, _ = g.adminCall(t, "DELETE", "/api/config/models/cheap", `{"version":5}`); code != 404 {
		t.Fatalf("delete missing model: %d", code)
	}

	// Settings, and the YAML export.
	if code, out = g.adminCall(t, "PUT", "/api/config/settings", `{"version":5,"settings":{"auto_providers":false,"defaults":{"key_limits":{"rpm":900}}}}`); code != 200 {
		t.Fatalf("settings: %d %v", code, out)
	}
	if g.st.Load().Defaults.KeyLimits.RPM != 900 {
		t.Fatal("settings not applied")
	}
	req := httptest.NewRequest("GET", "/backstage/api/config/export", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:5000", "localhost"
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "rpm: 900") || !strings.Contains(w.Body.String(), "name: fast") {
		t.Fatalf("export:\n%s", w.Body)
	}
}

func TestAdminEditProviders(t *testing.T) {
	g := newGateway(t)
	mockURL := g.st.Load().Providers["oai"].BaseURL
	t.Setenv("TEST_LOCAL_KEY", "sk-local")
	t.Setenv("TINY_AIGW_SECRET_KEY", "")
	put := func(version int, keys string) (int, map[string]any) {
		return g.adminCall(t, "PUT", "/api/config/providers/local", fmt.Sprintf(
			`{"version":%d,"provider":{"kind":"openai_compatible","base_url":%q,"allow_private":true,"keys":[%s]}}`, version, mockURL, keys))
	}
	if code, out := put(1, `{"env":"TEST_LOCAL_KEY"}`); code != 200 {
		t.Fatalf("env key: %d %v", code, out)
	}
	// Pasting a key needs a master key to encrypt it with.
	if code, out := put(2, `{"paste":"sk-pasted-secret"}`); code != 422 || !strings.Contains(out["error"].(string), "TINY_AIGW_SECRET_KEY") {
		t.Fatalf("paste without master key: %d %v", code, out)
	}
	t.Setenv("TINY_AIGW_SECRET_KEY", "test master key")
	if code, out := put(2, `{"keep":0},{"paste":"sk-pasted-secret","weight":2}`); code != 200 {
		t.Fatalf("paste: %d %v", code, out)
	}
	_, rows, _ := g.db.LoadConfig()
	for _, r := range rows {
		if strings.Contains(string(r.Body), "sk-pasted-secret") {
			t.Fatal("a pasted key is stored in plain text")
		}
	}
	p := g.st.Load().Providers["local"]
	if len(p.Keys) != 2 || p.Keys[0].Secret.Reveal() != "sk-local" || p.Keys[1].Secret.Reveal() != "sk-pasted-secret" {
		t.Fatalf("keys: %+v", p.Keys)
	}
	_, all := g.adminCall(t, "GET", "/api/config/all", "")
	b, _ := json.Marshal(all["providers"])
	if !strings.Contains(string(b), `"stored (encrypted)"`) || strings.Contains(string(b), "enc:") || strings.Contains(string(b), "sk-") {
		t.Fatalf("providers view leaks or hides too much: %s", b)
	}

	// A model on the new provider works; then the provider cannot go.
	if code, out := g.adminCall(t, "PUT", "/api/config/models/loc", `{"version":3,"model":{"provider":"local","upstream_model":"mock_tokens3"}}`); code != 200 {
		t.Fatalf("model on local: %d %v", code, out)
	}
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("loc", false)); r.StatusCode != 200 {
		t.Fatalf("model on local not served: %d", r.StatusCode)
	}
	if code, out := g.adminCall(t, "DELETE", "/api/config/providers/local", `{"version":4}`); code != 422 || !strings.Contains(out["error"].(string), "model loc") {
		t.Fatalf("delete provider in use: %d %v", code, out)
	}
}

func TestConfigFileImportedOnce(t *testing.T) {
	g := newGateway(t)
	if code, _ := g.adminCall(t, "PUT", "/api/config/models/extra", `{"version":1,"model":{"provider":"oai","upstream_model":"mock_tokens1"}}`); code != 200 {
		t.Fatal("save")
	}
	// A restart with the old YAML file still present keeps the database's
	// configuration: the file was a one-time import.
	cfg := filepath.Join(t.TempDir(), "gateway.yaml")
	os.WriteFile(cfg, []byte("models: []\n"), 0o600)
	st, err := newState(cfg, g.db, newClientPool())
	if err != nil {
		t.Fatal(err)
	}
	if st.Load().Models["extra"] == nil {
		t.Fatal("restart lost a change made on the admin page")
	}
}

func TestAdminUnpricedAndTest(t *testing.T) {
	g := newGateway(t)
	// "claude" has no price, so its cost is not tracked.
	if r := g.post(t, "/v1/chat/completions", g.key, chatBody("claude", false)); r.StatusCode != 200 {
		t.Fatalf("chat: %d", r.StatusCode)
	}
	g.lastRow(t)
	_, f := g.adminCall(t, "GET", "/api/config/all", "")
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
	// Priced like a client's request (ADR-0027) and logged as one.
	if out["price_source"] != "config" || out["cost_usd"].(float64) <= 0 {
		t.Fatalf("test fast pricing: %v", out)
	}
	if row := g.rows(t, 2)[0]; row.Mode != "admin_test" || row.KeyID != AdminKeyID || row.PriceSource != "config" {
		t.Fatalf("test row: %+v", row)
	}
	for range 6 { // more than the breaker's threshold
		code, out = g.adminCall(t, "POST", "/api/config/models/broken/test", "{}")
		if code != 200 || out["ok"] != false || out["status"].(float64) != 503 {
			t.Fatalf("test broken: %d %v", code, out)
		}
	}
	// Tests use a throwaway health: the deployment clients use stays closed.
	if st, ok := g.s.health.all(g.s.now())["broken#0"]; ok && (st.State != "closed" || st.Errors != 0) {
		t.Fatalf("a model test touched the deployment's health: %+v", st)
	}
}

func TestAdminRefusesCrossSiteRequests(t *testing.T) {
	g := newGateway(t)
	send := func(host, ctype string) int {
		req := httptest.NewRequest("POST", "/backstage/api/reload", strings.NewReader("{}"))
		req.RemoteAddr, req.Host = "127.0.0.1:5000", host
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		w := httptest.NewRecorder()
		g.admin.ServeHTTP(w, req)
		return w.Code
	}
	if c := send("127.0.0.1:8080", "text/plain"); c != 415 {
		t.Fatalf("form-style post: %d", c) // what a hostile page can send without asking
	}
	if c := send("evil.example:8080", "application/json"); c != 403 {
		t.Fatalf("rebound host: %d", c)
	}
	if c := send("localhost:8080", "application/json"); c != 200 {
		t.Fatalf("the page's own request: %d", c)
	}
}

func TestAdminUsedModels(t *testing.T) {
	g := newGateway(t)
	// One request by a configured model's name, one by provider/model.
	for _, model := range []string{"claude", "oai/mock_tokens9"} {
		if r := g.post(t, "/v1/chat/completions", g.key, chatBody(model, false)); r.StatusCode != 200 {
			t.Fatalf("chat %s: %d", model, r.StatusCode)
		}
	}
	for i := 0; i < 200; i++ { // rows are written in the background
		if rows, _ := g.db.RecentRequests(2, store.RequestFilter{}); len(rows) == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, f := g.adminCall(t, "GET", "/api/config/all", "")
	used, _ := json.Marshal(f["used_models"])
	// The configured model keeps its short name; the other is sendable as is.
	if !strings.Contains(string(used), `"claude"`) || !strings.Contains(string(used), `"oai/mock_tokens9"`) {
		t.Fatalf("used_models: %s", used)
	}
	// Providers the pricing catalog knows get model names to suggest.
	if _, ok := f["provider_models"].(map[string]any); !ok {
		t.Fatalf("provider_models: %v", f["provider_models"])
	}
}

// A typo in a key's allowlist is refused, and a key can be edited without
// a new secret.
func TestAdminKeyAllowlistAndEdit(t *testing.T) {
	g := newGateway(t)
	if code, out := g.adminCall(t, "POST", "/api/keys", `{"name":"x","models":["oia/*"]}`); code != 400 ||
		!strings.Contains(fmt.Sprint(out["error"]), "oia/*") {
		t.Fatalf("typo accepted: %d %v", code, out)
	}
	code, out := g.adminCall(t, "POST", "/api/keys", `{"name":"x","models":["ant/*"]}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	full := out["key"].(string)
	id := out["record"].(map[string]any)["id"].(string)
	// ant/* does not cover oai.
	if r := g.post(t, "/v1/chat/completions", full, chatBody("oai/mock_tokens2", false)); r.StatusCode != 403 {
		t.Fatalf("before edit: %d", r.StatusCode)
	}
	if code, out := g.adminCall(t, "PUT", "/api/keys/"+id, `{"name":"y","models":["nope/x"]}`); code != 400 {
		t.Fatalf("edit with a typo: %d %v", code, out)
	}
	if code, out := g.adminCall(t, "PUT", "/api/keys/"+id, `{"name":"y","models":["oai/*"],"rpm":5}`); code != 200 {
		t.Fatalf("edit: %d %v", code, out)
	}
	// Same secret, new allowlist, at once.
	if r := g.post(t, "/v1/chat/completions", full, chatBody("oai/mock_tokens2", false)); r.StatusCode != 200 {
		t.Fatalf("after edit: %d", r.StatusCode)
	}
	if code, _ := g.adminCall(t, "PUT", "/api/keys/nosuch", `{"name":"y"}`); code != 404 {
		t.Fatalf("unknown key: %d", code)
	}
}

func TestAdminProviderModels(t *testing.T) {
	g := newGateway(t)
	// The provider answers with its own list.
	code, out := g.adminCall(t, "GET", "/api/config/providers/oai/models", "")
	if code != 200 || out["source"] != "provider" || out["error"] != "" {
		t.Fatalf("oai: %d %v", code, out)
	}
	if ms, _ := json.Marshal(out["models"]); string(ms) != `[{"id":"mock"}]` {
		t.Fatalf("oai models: %s", ms)
	}
	// The mock has no Gemini list: the catalog is used, and the page is told why.
	code, out = g.adminCall(t, "GET", "/api/config/providers/gem/models", "")
	if code != 200 || out["source"] != "catalog" || !strings.Contains(out["error"].(string), "gem answered") {
		t.Fatalf("gem: %d %v", code, out)
	}
	if code, _ = g.adminCall(t, "GET", "/api/config/providers/nope/models", ""); code != 404 {
		t.Fatalf("unknown provider: %d", code)
	}
}
