package gateway

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
)

// How GET /v1/models uses providers' own model lists. A list is asked for
// at most once per listTTL; a failure is remembered for failTTL so a
// provider that is down does not slow every listing. The first listing
// waits at most listTimeout; later ones answer from the cache at once and
// refresh it in the background.
const (
	listTTL     = 10 * time.Minute
	failTTL     = time.Minute
	listTimeout = 3 * time.Second
)

// modelCache holds each provider's model list.
type modelCache struct {
	mu sync.Mutex
	m  map[string]*modelList // by provider name and base URL
}

type modelList struct {
	ids        []string
	at         time.Time
	ok         bool
	refreshing bool
}

func (l *modelList) fresh(now time.Time) bool {
	ttl := failTTL
	if l.ok {
		ttl = listTTL
	}
	return now.Sub(l.at) < ttl
}

// listedModels returns the models p says it serves, or nil if it would
// not say in time.
func (s *Server) listedModels(ctx context.Context, p *Provider) []string {
	key := p.Name + " " + p.BaseURL
	c := &s.models
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*modelList{}
	}
	l := c.m[key]
	if l != nil {
		ids := l.ids
		if !l.fresh(s.now()) && !l.refreshing {
			l.refreshing = true
			go s.fetchModels(context.Background(), p, key)
		}
		c.mu.Unlock()
		return ids
	}
	c.mu.Unlock()
	return s.fetchModels(ctx, p, key)
}

func (s *Server) fetchModels(ctx context.Context, p *Provider, key string) []string {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	var sec Secret // a local server (Ollama, vLLM) may have no key
	if len(p.Keys) > 0 {
		sec = p.Keys[0].Secret
	}
	l := &modelList{at: s.now()}
	l.ids, _ = llm.ListModels(ctx, p.Client, p.Kind, p.BaseURL, sec.Reveal())
	l.ok = l.ids != nil
	s.models.mu.Lock()
	s.models.m[key] = l
	s.models.mu.Unlock()
	return l.ids
}

// handleModels is GET /v1/models: the names this key may use. Clients such
// as OpenCode and Cline offer this list to pick from, so it holds:
//
//   - the configured routes and models;
//   - the names on the key's allowlist;
//   - provider/model for every model each provider serves, from the
//     provider's own list and from the pricing catalog.
//
// Any other provider/model name works too; this is only what is known.
//
// Each entry also carries what the gateway knows about the model (facts),
// so a client such as pi can fill in its model picker without a catalog of
// its own (ADR-0041).
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Load()
	c := &call{s: s, snap: snap, start: s.now()}
	if rj := c.authenticate(r, false); rj != nil {
		rj.setHeaders(w)
		writeOpenAIError(w, rj.status, rj.typ, rj.message)
		return
	}
	k := c.key
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
		facts
	}
	data := []model{}
	seen := map[string]bool{}
	// A model whose provider is disabled (its key cannot be read) is left
	// out: a client would only get a 503 for it.
	disabled := func(id string) bool {
		rs := snap.Chain(id)
		return len(rs) > 0 && len(rs[0].Targets) == 0 && rs[0].Problem != ""
	}
	add := func(id, owner string) bool {
		if seen[id] || !c.allows(id) || disabled(id) {
			return false
		}
		seen[id] = true
		data = append(data, model{ID: id, Object: "model", Created: snap.BuiltAt.Unix(), OwnedBy: owner, facts: s.facts(snap, id)})
		return true
	}
	for _, names := range [][]string{snap.RouteNames, snap.ModelNames} {
		for _, n := range names {
			add(n, "tiny-ai-gateway")
		}
	}
	// An allowlist entry that is a model name works, so it is listed, even
	// when no list below knows it.
	var bare []string
	for _, n := range slices.Sorted(maps.Keys(k.Models)) {
		p, _, hasSlash := strings.Cut(n, "/")
		switch {
		case n == "*" || strings.HasSuffix(n, "/*"):
		case hasSlash && snap.Providers[p] != nil:
			add(n, p)
		case !hasSlash && snap.Chain(n) == nil:
			bare = append(bare, n) // an upstream name: find its provider below
		}
	}

	// Ask only the providers whose models the key may use, in parallel.
	provs := slices.Sorted(maps.Keys(snap.Providers))
	lists := make([][]string, len(provs))
	var wg sync.WaitGroup
	for i, p := range provs {
		if k.Models != nil && !k.Models["*"] && !k.Models[p+"/*"] && len(bare) == 0 {
			continue
		}
		if len(snap.Providers[p].Keys) == 0 { // disabled: no key to ask with
			continue
		}
		wg.Go(func() { lists[i] = s.listedModels(r.Context(), snap.Providers[p]) })
	}
	wg.Wait()
	for i, p := range provs {
		// A provider's own list is its OpenAI-format one, so the models it
		// serves in Anthropic's format come from the configuration: the
		// entries that are names (a prefix such as "claude-*" names none).
		var named []string
		for _, id := range snap.Providers[p].MessagesModels {
			if !strings.HasSuffix(id, "*") {
				named = append(named, id)
			}
		}
		for _, ids := range [][]string{lists[i], s.prices.Models(p), named} {
			for _, id := range ids {
				if add(p+"/"+id, p) {
					bare = slices.DeleteFunc(bare, func(b string) bool { return b == id })
				}
			}
		}
	}
	for _, n := range bare { // no provider lists it, but the key names it
		seen[n] = true
		data = append(data, model{ID: n, Object: "model", Created: snap.BuiltAt.Unix(), OwnedBy: "tiny-ai-gateway"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// facts is what the gateway knows about a model name, for clients that
// fill in a model picker from GET /v1/models (ADR-0041). A field is left
// out when nothing is known.
type facts struct {
	// Format is the wire format of the provider behind the name: "openai",
	// "anthropic" or "gemini". The endpoint in the same format forwards
	// the request unchanged; the other one translates it.
	Format string `json:"format,omitempty"`
	// Upstream is the provider/model the first target sends to.
	Upstream string `json:"upstream,omitempty"`
	// ContextLength and MaxOutputTokens are in tokens.
	ContextLength   int      `json:"context_length,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	Reasoning       *bool    `json:"reasoning,omitempty"`
	InputModalities []string `json:"input_modalities,omitempty"`
	// Pricing is what the gateway charges in its usage records when the
	// provider reports no cost: the configured price, else the list price.
	Pricing *factsPrice `json:"pricing,omitempty"`
}

// factsPrice is USD per million tokens.
type factsPrice struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

// formats maps a provider kind to the client format it speaks.
var formats = map[string]string{
	llm.KindOpenAI:    llm.FormatOpenAI,
	llm.KindAnthropic: llm.FormatAnthropic,
	llm.KindGemini:    "gemini",
}

// facts describes a name from the first target of its route. A route may
// fall back to other models, so limits are the smallest any target has,
// and reasoning or images count only when every target known to the
// catalog has them: a long conversation must still fit after a fallback.
func (s *Server) facts(snap *Snapshot, name string) facts {
	chain := snap.Chain(name)
	if len(chain) == 0 || len(chain[0].Targets) == 0 {
		return facts{}
	}
	first := chain[0].Targets[0].Model
	f := facts{Format: formats[first.kind()], Upstream: first.Provider.Name + "/" + first.Upstream}
	if p, ok := s.price(first); ok {
		f.Pricing = &factsPrice{p.Input, p.Output, p.CachedInput, p.CacheWrite}
	}
	known, reasoning, image := false, true, true
	for _, r := range chain {
		for _, t := range r.Targets {
			m := t.Model
			in, ok := s.prices.Info(m.Provider.Name, m.Upstream)
			if !ok {
				continue
			}
			known = true
			f.ContextLength = minKnown(f.ContextLength, in.Context)
			f.MaxOutputTokens = minKnown(f.MaxOutputTokens, in.Output)
			// A capability the configuration turned off is off.
			reasoning = reasoning && in.Reasoning && m.Caps.Reasoning
			image = image && in.Image && m.Caps.Vision
		}
	}
	if known {
		f.Reasoning = &reasoning
		f.InputModalities = []string{"text"}
		if image {
			f.InputModalities = append(f.InputModalities, "image")
		}
	}
	return f
}

// price is the price the gateway uses for a model when the provider
// reports no cost: the configured one, else the list price (see cost).
func (s *Server) price(m *Model) (pricing.Price, bool) {
	list, ok := s.prices.Lookup(m.Provider.Name, m.Upstream)
	if m.Price.IsSet() {
		return m.Price.Fill(list, ok), true
	}
	return list, ok
}

// minKnown is the smaller of two token counts, where 0 means unknown.
func minKnown(a, b int) int {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}
