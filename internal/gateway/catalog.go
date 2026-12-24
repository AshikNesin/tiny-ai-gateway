package gateway

import (
	"os"
	"slices"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// Known is a provider the gateway knows without configuration: its wire
// format, base URL and the environment variable that holds its key. This
// is what makes the gateway work like a hosted gateway: set
// ANTHROPIC_API_KEY and /anthropic/... and "anthropic/<model>" just work.
// See ADR-0018 and learn/05-config-and-snapshots.md.
type Known struct {
	Kind    string
	BaseURL string
	Env     []string // the first one that is set is used
}

// Catalog lists the built-in providers by URL name.
var Catalog = map[string]Known{
	"openai":     {llm.KindOpenAI, "https://api.openai.com/v1", []string{"OPENAI_API_KEY"}},
	"anthropic":  {llm.KindAnthropic, "https://api.anthropic.com", []string{"ANTHROPIC_API_KEY"}},
	"gemini":     {llm.KindGemini, "https://generativelanguage.googleapis.com", []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}},
	"openrouter": {llm.KindOpenAI, "https://openrouter.ai/api/v1", []string{"OPENROUTER_API_KEY"}},
}

// reservedNames cannot be provider names: they are paths the gateway
// itself serves (the unified API, /health, the admin side).
var reservedNames = map[string]bool{"v1": true, "health": true, "backstage": true}

// envKey returns "env:NAME" for the first variable of k that is set.
func (k Known) envKey() (string, bool) {
	for _, e := range k.Env {
		if os.Getenv(e) != "" {
			return "env:" + e, true
		}
	}
	return "", false
}

// expandProviders fills catalog defaults into the file's providers (so
// "- name: anthropic" is a complete entry) and, unless auto_providers is
// false, adds every catalog provider whose key variable is set.
func expandProviders(f *File) []ProviderFile {
	out := make([]ProviderFile, 0, len(f.Providers))
	defined := map[string]bool{}
	for _, pf := range f.Providers {
		if k, ok := Catalog[pf.Name]; ok {
			if pf.Kind == "" {
				pf.Kind = k.Kind
			}
			if pf.BaseURL == "" && pf.Kind == k.Kind {
				pf.BaseURL = k.BaseURL
			}
			if len(pf.Keys) == 0 && pf.BaseURL == k.BaseURL {
				// Its key variable, or the first one named so that an
				// unset variable shows up as the provider's problem
				// instead of requests going out with no key.
				ref, ok := k.envKey()
				if !ok {
					ref = "env:" + k.Env[0]
				}
				pf.Keys = []KeyRefFile{{Ref: ref, Weight: 1}}
			}
		}
		defined[pf.Name] = true
		out = append(out, pf)
	}
	if f.AutoProviders != nil && !*f.AutoProviders {
		return out
	}
	names := make([]string, 0, len(Catalog))
	for n := range Catalog {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		k := Catalog[n]
		if defined[n] || slices.Contains(f.DisabledProviders, n) {
			continue
		}
		if ref, ok := k.envKey(); ok {
			out = append(out, ProviderFile{Name: n, Kind: k.Kind, BaseURL: k.BaseURL, Keys: []KeyRefFile{{Ref: ref, Weight: 1}}})
		}
	}
	return out
}
