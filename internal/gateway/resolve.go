package gateway

import (
	"fmt"
	"strings"
	"time"
)

// Chain returns the routes to try for a client-facing model name: the
// route itself, then its fallbacks. It returns nil for an unknown name.
//
// Besides configured routes and models, a name of the form
// "provider/model" (like "anthropic/claude-sonnet-4-5") reaches that model
// on that provider without being configured. The text after the first
// slash goes upstream unchanged, so "openrouter/meta-llama/llama-3-70b"
// works too. Price comes from a configured model with the same upstream
// name, if there is one; otherwise cost is recorded as 0.
func (s *Snapshot) Chain(name string) []*Route {
	r := s.Routes[name]
	if r == nil {
		r = s.dynamicRoute(name)
	}
	if r == nil {
		return nil
	}
	out := []*Route{r}
	for _, fb := range r.Fallback {
		if f := s.Routes[fb]; f != nil {
			out = append(out, f)
		} else if f := s.dynamicRoute(fb); f != nil {
			out = append(out, f)
		}
	}
	return out
}

func (s *Snapshot) dynamicRoute(name string) *Route {
	m := s.dynamicModel(name)
	if m == nil {
		return nil
	}
	p := m.Provider
	return &Route{Name: name, Targets: m.Deployments, Implicit: true, MaxAttempts: max(2, min(len(m.Deployments), 3)),
		BackoffBase: 200 * time.Millisecond, BackoffMax: 2 * time.Second, Problem: noKeys(p), ProblemProviders: noKeysName(p),
		FallbackOn: map[string]bool{"rate_limited": true, "unavailable": true}}
}

// dynamicModel makes the model a "provider/model" name stands for, or
// returns nil when the provider is unknown. A built-in provider that is
// off still resolves, with no deployments, so its Problem is reported.
func (s *Snapshot) dynamicModel(name string) *Model {
	pname, upstream, ok := strings.Cut(name, "/")
	if !ok || upstream == "" {
		return nil
	}
	p := s.Provider(pname)
	if p == nil {
		return nil
	}
	m := &Model{Name: name, Provider: p, Upstream: upstream, Timeouts: p.Timeouts,
		Caps: Caps{Tools: true, Vision: true, Reasoning: true}}
	if known := s.ModelForUpstream(p.Name, upstream); known != nil {
		m.Price, m.Caps, m.Timeouts = known.Price, known.Caps, known.Timeouts
		m.ReasoningBudgets, m.DefaultMaxTokens = known.ReasoningBudgets, known.DefaultMaxTokens
	}
	for _, k := range p.Keys {
		m.Deployments = append(m.Deployments, &Deployment{ID: fmt.Sprintf("%s#%d", name, k.Index), KeyID: keyID(p, k), Model: m, Key: k, Weight: k.Weight})
	}
	return m
}
