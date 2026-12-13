package config

import (
	"fmt"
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
	// "anthropic" is a provider name, reached directly; "openai" is an alias
	// for the first OpenAI-compatible provider.
	if s.Passthrough["anthropic"] != nil || s.Passthrough["openai"].Name != "local" {
		t.Fatal("passthrough")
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
	if s.Chain("openai/gpt-x") != nil || s.Chain("nothing") != nil {
		t.Fatal("unknown provider resolved")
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
