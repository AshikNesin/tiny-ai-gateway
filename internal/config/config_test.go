package config

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
)

const sample = `
providers:
  - name: anthropic
    kind: anthropic
    keys: ["value:k1", {ref: "value:k2", weight: 3}]
  - name: local
    kind: openai_compatible
    base_url: http://127.0.0.1:11434/v1
    allow_private: true
    timeouts: {headers: 5s}
models:
  - name: claude
    provider: anthropic
    upstream_model: claude-sonnet-5-5
    price: {input_per_mtok: 3, output_per_mtok: 15}
  - name: llama
    provider: local
    caps: {vision: false}
routes:
  smart:
    deployments: [{model: claude, weight: 2}]
    fallback: [llama]
defaults:
  key_limits: {rpm: 60, max_body_bytes: 1MB}
`

func TestBuild(t *testing.T) {
	clearCatalogEnv(t)
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	rpm := int64(5)
	s, err := Build(f, []db.KeyRecord{{ID: "k1", Name: "a", Models: []string{"smart"}, RPM: &rpm}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := s.Routes["smart"]
	if len(r.Targets) != 2 || r.Targets[1].Weight != 6 || r.Targets[0].ID != "claude#0" {
		t.Fatalf("smart targets = %+v", r.Targets)
	}
	if s.Routes["llama"] == nil || !s.Routes["llama"].Implicit {
		t.Fatal("implicit route missing")
	}
	if s.Models["llama"].Caps.Vision || !s.Models["llama"].Caps.Tools {
		t.Fatal("caps")
	}
	if s.Models["llama"].Timeouts.Headers != 5*time.Second || s.Models["claude"].Timeouts.Idle != 90*time.Second {
		t.Fatal("timeouts")
	}
	if s.Models["claude"].Price.CachedInput != 3 {
		t.Fatal("cached price default")
	}
	// "anthropic" is a provider name, reached directly. "openai" is not
	// guessed: no provider of that kind stands in unless passthrough: says so.
	if len(s.Passthrough) != 0 || s.Provider("openai") == nil || s.Provider("openai").Problem == "" {
		t.Fatalf("passthrough = %v", s.Passthrough)
	}
	k := s.Keys["k1"]
	if k.Limits.RPM != 5 || k.Limits.MaxBodyBytes != 1<<20 || !k.Allows("smart") || k.Allows("claude") {
		t.Fatalf("key = %+v", k)
	}
	if s.ModelForUpstream("anthropic", "claude-sonnet-5-5").Name != "claude" {
		t.Fatal("ModelForUpstream")
	}
	if s.Providers["anthropic"].Keys[0].Secret.String() != "***" {
		t.Fatal("secret printed")
	}
}

func TestValidationErrors(t *testing.T) {
	f, _ := Parse([]byte(`
providers:
  - {name: p, kind: nope, base_url: "http://x", keys: ["plaintextkey"]}
models:
  - {name: m, provider: missing}
routes:
  r: {deployments: [{model: ghost}], fallback: [nowhere]}
`))
	_, err := Build(f, nil, nil)
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"kind must be", "plain http", "reference must start", "unknown provider", "unknown model", "unknown fallback"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	if _, err := Parse([]byte("providers: []\ntypo: 1\n")); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestCatalogAndDynamicModels(t *testing.T) {
	clearCatalogEnv(t)
	t.Setenv("ANTHROPIC_API_KEY", "a")
	t.Setenv("GOOGLE_API_KEY", "g")
	t.Setenv("OPENROUTER_API_KEY", "o")

	// An empty file: providers come from the environment alone.
	s, err := Build(&File{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Providers) != 3 || s.Providers["gemini"].Kind != KindGemini || s.Providers["openrouter"].BaseURL != "https://openrouter.ai/api/v1" {
		t.Fatalf("providers = %v", s.Providers)
	}
	ch := s.Chain("openrouter/meta-llama/llama-3-70b")
	if len(ch) != 1 || ch[0].Targets[0].Model.Upstream != "meta-llama/llama-3-70b" || ch[0].Targets[0].Model.Provider.Name != "openrouter" {
		t.Fatalf("dynamic chain = %+v", ch)
	}
	if s.Chain("nope/gpt-x") != nil || s.Chain("nothing") != nil {
		t.Fatal("unknown provider resolved")
	}
	// A built-in provider without its key resolves, with the reason.
	if ch := s.Chain("openai/gpt-x"); len(ch) != 1 || len(ch[0].Targets) != 0 ||
		ch[0].Problem != "openai is built in but OPENAI_API_KEY is not set" {
		t.Fatalf("openai chain = %+v", ch)
	}

	// "- name: anthropic" is complete; a configured model lends its price.
	f, _ := Parse([]byte(`
auto_providers: false
providers: [{name: anthropic}]
models: [{name: sonnet, provider: anthropic, upstream_model: claude-x, price: {input_per_mtok: 3, output_per_mtok: 15}}]
`))
	s, err = Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Providers) != 1 || s.Providers["anthropic"].Keys[0].Secret.Reveal() != "a" {
		t.Fatal("catalog defaults not applied")
	}
	if m := s.Chain("anthropic/claude-x")[0].Targets[0].Model; m.Price.Output != 15 {
		t.Fatalf("price not borrowed: %+v", m.Price)
	}
	k := &Key{Models: map[string]bool{"anthropic/*": true}}
	if !k.Allows("anthropic/claude-x") || k.Allows("openai/gpt") || k.Allows("sonnet") {
		t.Fatal("wildcard allowlist")
	}
	if _, err := Build(&File{Providers: []ProviderFile{{Name: "v1", Kind: KindOpenAI}}}, nil, nil); err == nil {
		t.Fatal("reserved name accepted")
	}
	if _, err := Build(&File{Providers: []ProviderFile{{Name: "admin", Kind: KindOpenAI}}}, nil, nil); err == nil {
		t.Fatal("admin accepted as a provider name")
	}
}

// clearCatalogEnv hides any real provider keys in the test environment.
func clearCatalogEnv(t *testing.T) {
	for _, k := range Catalog {
		for _, e := range k.Env {
			t.Setenv(e, "")
		}
	}
}

// A typo in fallback_on would otherwise turn fallback off without a word.
func TestFallbackOnMustNameAClass(t *testing.T) {
	doc := `
providers:
  - {name: p, kind: openai_compatible, base_url: "http://127.0.0.1:9/v1", allow_private: true, keys: ["value:x"]}
models:
  - {name: a, provider: p, upstream_model: a}
routes:
  r: {deployments: [{model: a}], fallback_on: [%s]}
`
	f, err := Parse([]byte(fmt.Sprintf(doc, "rate_limit")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Build(f, nil, nil); err == nil || !strings.Contains(err.Error(), `fallback_on "rate_limit"`) {
		t.Fatalf("typo accepted: %v", err)
	}
	f, _ = Parse([]byte(fmt.Sprintf(doc, "rate_limited, timeout")))
	if _, err := Build(f, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// A key that cannot be read disables its provider, not the gateway: the
// snapshot builds, the provider says why, and requests get that reason.
func TestUnreadableKeyDisablesProvider(t *testing.T) {
	clearCatalogEnv(t)
	t.Setenv("TINY_AIGW_SECRET_KEY", "")
	f, err := Parse([]byte(`
providers:
  - {name: anthropic}
  - {name: sealed, kind: openai_compatible, base_url: "https://example.com/v1", keys: ["enc:AAAA"]}
  - {name: half, kind: openai_compatible, base_url: "https://example.com/v1", keys: ["env:NOPE_UNSET", "value:ok"]}
models:
  - {name: claude, provider: anthropic, upstream_model: claude-x}
routes:
  smart: {deployments: [{model: claude}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatalf("one unreadable key failed the whole config: %v", err)
	}
	if p := s.Providers["anthropic"]; p.Problem != "anthropic is disabled: ANTHROPIC_API_KEY is not set" || len(p.Keys) != 0 {
		t.Fatalf("anthropic = %q %v", p.Problem, p.Keys)
	}
	if p := s.Providers["sealed"].Problem; !strings.Contains(p, "cannot decrypt stored key") {
		t.Fatalf("sealed = %q", p)
	}
	if p := s.Providers["half"]; len(p.Keys) != 1 || p.Problem != "NOPE_UNSET is not set" {
		t.Fatalf("half = %q %d keys", p.Problem, len(p.Keys))
	}
	for _, name := range []string{"smart", "claude", "anthropic/claude-y"} {
		if r := s.Chain(name)[0]; len(r.Targets) != 0 || !strings.Contains(r.Problem, "ANTHROPIC_API_KEY is not set") {
			t.Errorf("%s: problem %q, %d targets", name, r.Problem, len(r.Targets))
		}
	}
	if r := s.Providers["anthropic"].Pass; !strings.Contains(r.Problem, "ANTHROPIC_API_KEY") {
		t.Errorf("passthrough problem %q", r.Problem)
	}
	if got := s.Problems(); len(got) != 3 {
		t.Errorf("problems = %v", got)
	}
}

// A one-key provider still gets a second try on passthrough, like on the
// unified API. Key-level cooldowns share an id across both doors.
func TestPassthroughRetriesAndKeyIDs(t *testing.T) {
	clearCatalogEnv(t)
	f, _ := Parse([]byte(sample))
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Providers["local"].Pass.MaxAttempts; n != 2 {
		t.Fatalf("passthrough attempts = %d, want 2", n)
	}
	pass := s.Providers["anthropic"].Pass.Targets[1]
	model := s.Models["claude"].Deployments[1]
	dyn := s.Chain("anthropic/claude-other")[0].Targets[1]
	route := s.Routes["smart"].Targets[1]
	for _, d := range []*Deployment{pass, model, dyn, route} {
		if d.KeyID != "anthropic#1" {
			t.Errorf("%s: key id %q", d.ID, d.KeyID)
		}
	}
	if model.ID == dyn.ID {
		t.Error("the breaker id should stay per model")
	}
}

// A configured price without cache prices takes them from the catalog
// rather than charging cache reads at the full input price.
func TestPriceFill(t *testing.T) {
	cat := Price{Input: 3, Output: 15, CachedInput: 0.3, CacheWrite: 3.75}
	p := priceOf(PriceFile{InputPerMTok: 3, OutputPerMTok: 15})
	if got := p.Fill(cat, true); got.CachedInput != 0.3 || got.CacheWrite != 3.75 {
		t.Fatalf("filled = %+v", got)
	}
	if got := p.Fill(Price{}, false); got.CachedInput != 3 || got.CacheWrite != 3 {
		t.Fatalf("no catalog = %+v", got)
	}
	half := 1.0
	p = priceOf(PriceFile{InputPerMTok: 3, OutputPerMTok: 15, CachedInputPerMTok: &half})
	if got := p.Fill(cat, true); got.CachedInput != 1 || got.CacheWrite != 3.75 {
		t.Fatalf("configured cache price overridden: %+v", got)
	}
}

// Deleting a built-in provider found in the environment keeps it off.
func TestDisabledProviders(t *testing.T) {
	clearCatalogEnv(t)
	t.Setenv("OPENAI_API_KEY", "x")
	s, err := Build(&File{DisabledProviders: []string{"openai"}}, nil, nil)
	if err != nil || s.Providers["openai"] != nil {
		t.Fatalf("disabled provider on: %v", err)
	}
	if err := CheckRouteName("openai/x"); err == nil {
		t.Fatal("route name with / accepted")
	}
}

// The example file must work with any one provider key: models on a
// built-in provider without its key are kept, with the reason, instead of
// stopping the gateway with "unknown provider".
func TestExampleBuildsWithOneKey(t *testing.T) {
	clearCatalogEnv(t)
	t.Setenv("ANTHROPIC_API_KEY", "a")
	b, err := os.ReadFile("../../gateway.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Routes["gpt"].Problem; got != "openai is built in but OPENAI_API_KEY is not set" {
		t.Fatalf("gpt problem = %q", got)
	}
	if got := s.Routes["flash"].Problem; got != "gemini is built in but GEMINI_API_KEY or GOOGLE_API_KEY is not set" {
		t.Fatalf("flash problem = %q", got)
	}
	if len(s.Routes["sonnet"].Targets) != 1 || len(s.Chain("smart")) != 2 {
		t.Fatal("sonnet and smart should work")
	}
	// Off providers are not "on": they are not listed as problems.
	if len(s.Problems()) != 0 || s.Providers["openai"] != nil {
		t.Fatalf("problems = %v", s.Problems())
	}
	// A name that is not built in is still an error, and says what exists.
	f.Models = append(f.Models, ModelFile{Name: "x", Provider: "opnai"})
	if _, err := Build(f, nil, nil); err == nil || !strings.Contains(err.Error(), `unknown provider "opnai": the providers are anthropic, ollama`) {
		t.Fatalf("typo: %v", err)
	}
}

// A provider turned off on the admin page is off everywhere: passthrough
// does not find a stand-in, and every name on it says why.
func TestDisabledProviderIsOffEverywhere(t *testing.T) {
	clearCatalogEnv(t)
	t.Setenv("OPENAI_API_KEY", "o")
	f, err := Parse([]byte(`
disabled_providers: [openai]
providers:
  - {name: mock, kind: openai_compatible, base_url: "http://127.0.0.1:9/v1", allow_private: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Passthrough["openai"] != nil || s.Providers["openai"] != nil {
		t.Fatal("openai should be off")
	}
	if p := s.Provider("openai"); p == nil || p.Problem != "openai is turned off on the admin page" || p.Pass.Problem != p.Problem {
		t.Fatalf("openai = %+v", p)
	}
	if ch := s.Chain("openai/gpt-5"); len(ch) != 1 || ch[0].Problem != "openai is turned off on the admin page" {
		t.Fatalf("chain = %+v", ch)
	}
}

// A route can name provider/model directly, as a client can.
func TestRouteTargetProviderModel(t *testing.T) {
	clearCatalogEnv(t)
	f, err := Parse([]byte(`
providers:
  - {name: local, kind: openai_compatible, base_url: "http://127.0.0.1:9/v1", allow_private: true}
routes:
  r: {deployments: [{model: local/llama3}, {model: openai/gpt-5}]}
  bad: {deployments: [{model: nowhere/x}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Build(f, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `route "bad": unknown model "nowhere/x": a route target is a name from models: or provider/model`) {
		t.Fatalf("bad target: %v", err)
	}
	delete(f.Routes, "bad")
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := s.Routes["r"]
	if len(r.Targets) != 1 || r.Targets[0].Model.Upstream != "llama3" || r.Targets[0].Model.Provider.Name != "local" {
		t.Fatalf("targets = %+v", r.Targets)
	}
}

// YAML shape errors speak of the file, not of Go types.
func TestParseErrorsInPlainWords(t *testing.T) {
	_, err := Parse([]byte("routes:\n  - smart\n"))
	if err == nil || !strings.Contains(err.Error(), "line 2: routes must be a map of name") || strings.Contains(err.Error(), "config.") {
		t.Fatalf("err = %v", err)
	}
}

func TestTailnetLists(t *testing.T) {
	f := &File{Tailnet: TailnetFile{Key: "nosuchid", Allow: []string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"}, Deny: []string{"100.64.0.7"}}}
	s, err := Build(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Tailnet.On() || !strings.Contains(s.Tailnet.Problem, "nosuchid") {
		t.Fatalf("a missing key must turn keyless access off: %+v", s.Tailnet)
	}
	for ip, want := range map[string]bool{
		"100.64.0.1": true, "::ffff:100.64.0.1": true, "fd7a:115c:a1e0::1": true,
		"100.64.0.7": false, "192.168.1.5": false, "203.0.113.5": false,
	} {
		if got := s.Tailnet.Permits(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
	if _, err := Build(&File{Tailnet: TailnetFile{Deny: []string{"100.64.0.300"}}}, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "tailnet deny") {
		t.Fatalf("bad address: %v", err)
	}
}
