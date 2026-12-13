package server

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
)

// A provider whose key variable is not set must not stop the gateway or
// the admin page: it is disabled, the page shows why, and requests to it
// get that reason.
func TestProviderWithUnsetKeyIsDisabledNotFatal(t *testing.T) {
	t.Setenv("TINY_AIGW_TEST_UNSET_KEY", "")
	g := newGateway(t, `
  - {name: nokey, kind: openai_compatible, base_url: "https://example.com/v1", keys: ["env:TINY_AIGW_TEST_UNSET_KEY"]}`)

	_, f := g.adminCall(t, "GET", "/api/config/all", "")
	var problem string
	for _, p := range f["providers"].([]any) {
		if p := p.(map[string]any); p["name"] == "nokey" {
			problem, _ = p["problem"].(string)
		}
	}
	if problem != "nokey is disabled: TINY_AIGW_TEST_UNSET_KEY is not set" {
		t.Fatalf("problem = %q", problem)
	}

	// Edits elsewhere still save.
	if code, out := g.adminCall(t, "PUT", "/api/config/models/cheap",
		`{"version":1,"model":{"provider":"oai","upstream_model":"mock_tokens2"}}`); code != 200 {
		t.Fatalf("edit refused: %d %v", code, out)
	}

	// A saved route whose only model is on the disabled provider.
	if code, out := g.adminCall(t, "PUT", "/api/config/models/nk",
		`{"version":2,"model":{"provider":"nokey","upstream_model":"some-model"}}`); code != 200 {
		t.Fatalf("model on disabled provider: %d %v", code, out)
	}
	if code, out := g.adminCall(t, "PUT", "/api/config/routes/nkroute",
		`{"version":3,"route":{"deployments":[{"model":"nk"}]}}`); code != 200 {
		t.Fatalf("route on disabled provider: %d %v", code, out)
	}

	// It cannot work until the config changes: the client is told which
	// provider and not to retry.
	for _, tc := range []struct{ path, model string }{
		{"/v1/chat/completions", "nokey/some-model"},
		{"/v1/chat/completions", "nk"},
		{"/v1/chat/completions", "nkroute"},
		{"/nokey/chat/completions", "some-model"},
	} {
		resp := g.post(t, tc.path, g.key, chatBody(tc.model, false))
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 503 || !strings.Contains(string(b), "TINY_AIGW_TEST_UNSET_KEY is not set") {
			t.Errorf("%s %s: %d %s", tc.path, tc.model, resp.StatusCode, b)
		}
		if got := resp.Header.Get("X-Should-Retry"); got != "false" {
			t.Errorf("%s %s: X-Should-Retry = %q", tc.path, tc.model, got)
		}
		if got := resp.Header.Get("X-Gateway-Provider"); got != "nokey" {
			t.Errorf("%s %s: X-Gateway-Provider = %q", tc.path, tc.model, got)
		}
		if got := resp.Header.Get("Retry-After"); got != "" {
			t.Errorf("%s %s: Retry-After = %q", tc.path, tc.model, got)
		}
	}
}

// An export imports into a fresh database in a shell that has neither the
// provider's key variable nor the same secret key.
func TestImportDoesNotNeedSecrets(t *testing.T) {
	t.Setenv("TINY_AIGW_TEST_UNSET_KEY", "")
	t.Setenv("TINY_AIGW_SECRET_KEY", "")
	doc := []byte(`
auto_providers: false
providers:
  - {name: a, kind: anthropic, keys: ["env:TINY_AIGW_TEST_UNSET_KEY"]}
  - {name: b, kind: openai_compatible, base_url: "https://example.com/v1", keys: ["enc:c29tZXRoaW5nIGVuY3J5cHRlZA"]}
models:
  - {name: m, provider: a, upstream_model: x}
`)
	d, err := db.Open(filepath.Join(t.TempDir(), "gw.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Import(d, doc, false, "test"); err != nil {
		t.Fatalf("import needed secrets: %v", err)
	}
	// A route name with "/" is still refused.
	if _, err := config.Import(d, append(doc, "routes:\n  a/x: {deployments: [{model: m}]}\n"...), true, "test"); err == nil {
		t.Fatal("route a/x imported")
	}
}

// Deleting a provider that only the environment turned on keeps it off,
// and adding it again turns it back on.
func TestDeleteEnvironmentProvider(t *testing.T) {
	g := newGateway(t)
	// newGateway's config sets auto_providers: false; turn it on.
	t.Setenv("OPENROUTER_API_KEY", "or-key")
	if code, out := g.adminCall(t, "PUT", "/api/config/settings",
		`{"version":1,"settings":{"auto_providers":true,"defaults":{"key_limits":{"rpm":1000}}}}`); code != 200 {
		t.Fatalf("settings: %d %v", code, out)
	}
	if g.st.Load().Providers["openrouter"] == nil {
		t.Fatal("openrouter not on from the environment")
	}
	code, out := g.adminCall(t, "DELETE", "/api/config/providers/openrouter", `{"version":2}`)
	if code != 200 || g.st.Load().Providers["openrouter"] != nil {
		t.Fatalf("delete: %d %v", code, out)
	}
	_, f := g.adminCall(t, "GET", "/api/config/all", "")
	if b, _ := json.Marshal(f["settings"]); !strings.Contains(string(b), `"disabled_providers":["openrouter"]`) {
		t.Fatalf("settings = %s", b)
	}
	// Saving settings from a page that does not send the field keeps it.
	if code, _ := g.adminCall(t, "PUT", "/api/config/settings",
		`{"version":3,"settings":{"auto_providers":true,"defaults":{"key_limits":{"rpm":1000}}}}`); code != 200 || g.st.Load().Providers["openrouter"] != nil {
		t.Fatal("settings save turned openrouter back on")
	}
	if code, out := g.adminCall(t, "PUT", "/api/config/providers/openrouter",
		`{"version":4,"provider":{"kind":"openai_compatible","base_url":"https://openrouter.ai/api/v1","keys":[{"env":"OPENROUTER_API_KEY"}]}}`); code != 200 {
		t.Fatalf("add again: %d %v", code, out)
	}
	if g.st.Load().Providers["openrouter"] == nil {
		t.Fatal("adding it again did not turn it on")
	}
	if code, _ := g.adminCall(t, "DELETE", "/api/config/providers/nothing", `{"version":5}`); code != 404 {
		t.Fatalf("unknown provider: %d", code)
	}
}

func TestRouteNameWithSlashRefused(t *testing.T) {
	g := newGateway(t)
	code, out := g.adminCall(t, "PUT", "/api/config/routes/oai%2Fx", `{"version":1,"route":{"deployments":[{"model":"fast"}]}}`)
	if code != 422 || !strings.Contains(out["error"].(string), "provider/model") {
		t.Fatalf("%d %v", code, out)
	}
}

// GET /v1/models leaves out the models of a disabled provider: a client
// would only get a 503 for them.
func TestModelsListSkipsDisabledProvider(t *testing.T) {
	t.Setenv("TINY_AIGW_TEST_UNSET_KEY", "")
	g := newGateway(t, `
  - {name: nokey, kind: openai_compatible, base_url: "https://example.com/v1", keys: ["env:TINY_AIGW_TEST_UNSET_KEY"]}`)
	if code, out := g.adminCall(t, "PUT", "/api/config/models/ghosty",
		`{"version":1,"model":{"provider":"nokey","upstream_model":"x"}}`); code != 200 {
		t.Fatalf("add model: %d %v", code, out)
	}
	_, b := g.do(t, "GET", "/v1/models", g.key, "")
	if strings.Contains(b, "ghosty") || strings.Contains(b, "nokey/") {
		t.Fatalf("disabled provider listed: %s", b)
	}
}
