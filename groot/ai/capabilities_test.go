package ai

import (
	"regexp"
	"testing"
)

func TestCapabilities(t *testing.T) {
	cases := map[string]ModelCapabilities{
		"google/gemini-3-flash-preview": {true, true},
		"claude-opus-5-5":               {true, true},
		"openai/gpt-oss-120b":           {false, false},
		"gpt-5-mini":                    {true, true},
		"qwen3-vl-plus":                 {false, true},
		"glm-4.5v":                      {false, true},
		"cline-pass/deepseek-v4-pro":    {false, false},
		"cline-pass/kimi-k2.6":          {false, true},
		"something-new":                 {false, true},
	}
	for id, want := range cases {
		if got := GetModelCapabilities(id); got != want {
			t.Errorf("%s: %+v, want %+v", id, got, want)
		}
	}
	extra := CapabilityRule{Test: regexp.MustCompile(`(?i)something`), Capabilities: ModelCapabilities{NativeDocuments: true}}
	if got := GetModelCapabilities("something-new", extra); got != (ModelCapabilities{NativeDocuments: true}) {
		t.Errorf("extra rule: %+v", got)
	}
}

func TestReasoningEffort(t *testing.T) {
	cases := []struct{ model, requested, want string }{
		{"glm-5.2", "max", "xhigh"},
		{"kimi-k3", "max", "max"},
		{"unknown", "max", "high"},
		{"unknown", "low", "low"},
		{"kimi-k2.6", "high", ""},
		{"minimax-m3", "low", ""},
	}
	for _, c := range cases {
		if got := ClampReasoningEffort(c.model, c.requested); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.model, c.requested, got, c.want)
		}
	}
}
