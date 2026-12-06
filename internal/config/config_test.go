package config

import (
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
	if s.Passthrough["anthropic"].Name != "anthropic" || s.Passthrough["openai"].Name != "local" {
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
