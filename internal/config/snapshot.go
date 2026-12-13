package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/secret"
)

// Provider kinds.
const (
	KindOpenAI    = "openai_compatible"
	KindAnthropic = "anthropic"
	KindGemini    = "gemini"
)

// Default timeouts (learn/03-streaming-and-sse.md): headers, idle gap, total.
var defaultTimeouts = Timeouts{Connect: 10 * time.Second, Headers: 60 * time.Second, Idle: 90 * time.Second, Total: 10 * time.Minute}

// Snapshot is the complete compiled configuration. Never modify it after
// Build returns: requests read it without locks.
type Snapshot struct {
	Providers   map[string]*Provider
	Models      map[string]*Model // by client-facing name
	Routes      map[string]*Route // explicit routes plus one implicit route per model
	RouteNames  []string          // explicit routes, sorted, for /v1/models
	ModelNames  []string
	Keys        map[string]*Key // by public key id
	Passthrough map[string]*Provider
	Defaults    Defaults
	byUpstream  map[string]*Model // provider/upstream_model -> model, for passthrough pricing
	BuiltAt     time.Time
}

// Provider is a compiled upstream API.
type Provider struct {
	Name            string
	Kind            string
	BaseURL         string // no trailing slash
	Keys            []ProviderKey
	AllowPrivate    bool
	Timeouts        Timeouts
	NoStreamOptions bool
	Client          *http.Client // shared, owned by the upstream pool
	// Pass is the route passthrough requests use: one target per provider
	// key, so a failed key can be retried with the next one.
	Pass *Route
}

// ProviderKey is one credential for a provider.
type ProviderKey struct {
	Index  int
	Secret secret.Secret
	Weight int
}

// Timeouts are the per-request limits for one deployment.
type Timeouts struct{ Connect, Headers, Idle, Total time.Duration }

// Price is USD per million tokens.
type Price struct{ Input, Output, CachedInput, CacheWrite float64 }

// IsSet reports whether a price was given. An all-zero price means "not
// configured", so the gateway looks for one elsewhere (ADR-0027).
func (p Price) IsSet() bool { return p.Input > 0 || p.Output > 0 }

// Caps lists what a model supports.
type Caps struct{ Tools, Vision, Reasoning, Embedding bool }

// Model is a compiled client-facing model.
type Model struct {
	Name             string
	Provider         *Provider
	Upstream         string
	Caps             Caps
	Price            Price
	Timeouts         Timeouts
	ReasoningBudgets map[string]int
	DefaultMaxTokens int
	Deployments      []*Deployment // one per provider key
}

// Deployment is one concrete target: model + provider key. Breakers,
// cooldowns and latency are tracked per Deployment ID (stable across
// reloads as long as names and key order do not change).
type Deployment struct {
	ID     string
	Model  *Model
	Key    ProviderKey
	Weight int
}

// Route is what a client asks for.
type Route struct {
	Name        string
	Targets     []*Deployment
	MaxAttempts int
	BackoffBase time.Duration
	BackoffMax  time.Duration
	Fallback    []string
	FallbackOn  map[string]bool
	Implicit    bool // generated for a model with no explicit route
}

// Limits are per-key limits; zero means unlimited.
type Limits struct {
	RPM, TPM, Concurrency, MaxBodyBytes int64
}

// Key is a compiled virtual key.
type Key struct {
	ID        string
	Hash      [sha256.Size]byte
	Name      string
	Models    map[string]bool // nil = every model
	Limits    Limits
	BudgetUSD float64 // 0 = no budget
	ExpiresAt time.Time
	Revoked   bool
	LogBodies bool // store request and response bodies (ADR-0028)
}

// Allows reports whether the key may use a model or route name. An
// allowlist entry "anthropic/*" allows every "anthropic/..." name, and "*"
// allows everything.
func (k *Key) Allows(name string) bool {
	if k.Models == nil || k.Models[name] || k.Models["*"] {
		return true
	}
	p, _, ok := strings.Cut(name, "/")
	return ok && k.Models[p+"/*"]
}

// CheckAllowlist reports key allowlist entries that can never match: a
// "provider/..." entry whose provider is not configured, such as the typo
// "mok/*". Bare names are not checked, since on a passthrough route a key
// may name the provider's own model ids, which no config lists.
func (s *Snapshot) CheckAllowlist(models []string) error {
	var bad []string
	for _, m := range models {
		if p, _, ok := strings.Cut(m, "/"); ok && s.Providers[p] == nil {
			bad = append(bad, m)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	provs := slices.Sorted(maps.Keys(s.Providers))
	return fmt.Errorf("unknown provider in %s: the providers are %s (write provider/model or provider/*)",
		strings.Join(bad, ", "), strings.Join(provs, ", "))
}

// Defaults are compiled gateway-wide settings.
type Defaults struct {
	KeyLimits            Limits
	RetentionDays        int
	BodyRetentionDays    int // how long stored bodies are kept (ADR-0028)
	RetryBudgetRatio     float64
	MaxInflightBodyBytes int64
}

// ClientFunc returns the shared HTTP client for a provider.
type ClientFunc func(p *Provider) *http.Client

// Build validates f and compiles it with keys into a Snapshot. Every error
// found is reported, not just the first.
func Build(f *File, keys []db.KeyRecord, clientFor ClientFunc) (*Snapshot, error) {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	s := &Snapshot{
		Providers: map[string]*Provider{}, Models: map[string]*Model{}, Routes: map[string]*Route{},
		Keys: map[string]*Key{}, Passthrough: map[string]*Provider{}, byUpstream: map[string]*Model{},
		BuiltAt: time.Now(),
	}
	s.Defaults = Defaults{
		KeyLimits: Limits{f.Defaults.KeyLimits.RPM, f.Defaults.KeyLimits.TPM, f.Defaults.KeyLimits.Concurrency,
			int64(f.Defaults.KeyLimits.MaxBodyBytes)},
		RetentionDays: f.Defaults.RequestRetentionDays, BodyRetentionDays: f.Defaults.BodyRetentionDays, RetryBudgetRatio: f.Defaults.RetryBudgetRatio,
		MaxInflightBodyBytes: int64(f.Defaults.MaxInflightBodyBytes),
	}
	if s.Defaults.KeyLimits.MaxBodyBytes == 0 {
		s.Defaults.KeyLimits.MaxBodyBytes = 25 << 20
	}
	if s.Defaults.RetentionDays == 0 {
		s.Defaults.RetentionDays = 30
	}
	if s.Defaults.BodyRetentionDays <= 0 {
		s.Defaults.BodyRetentionDays = 7
	}
	if s.Defaults.RetryBudgetRatio == 0 {
		s.Defaults.RetryBudgetRatio = 0.2
	}
	if s.Defaults.MaxInflightBodyBytes == 0 {
		s.Defaults.MaxInflightBodyBytes = 512 << 20
	}
	baseTimeouts := mergeTimeouts(defaultTimeouts, f.Defaults.Timeouts)

	// Providers: the file's, completed from the catalog, plus catalog
	// providers enabled by their environment variable.
	for i, pf := range expandProviders(f) {
		if pf.Name == "" {
			bad("providers[%d]: name is required", i)
			continue
		}
		if reservedNames[pf.Name] || strings.ContainsAny(pf.Name, "/?#") {
			bad("provider %q: name is reserved or contains / ? #", pf.Name)
			continue
		}
		if s.Providers[pf.Name] != nil {
			bad("provider %q: defined twice", pf.Name)
			continue
		}
		p := &Provider{Name: pf.Name, Kind: pf.Kind, AllowPrivate: pf.AllowPrivate,
			Timeouts: mergeTimeouts(baseTimeouts, pf.Timeouts), NoStreamOptions: pf.Quirks.NoStreamOptions}
		switch pf.Kind {
		case KindOpenAI, KindAnthropic, KindGemini:
		default:
			bad("provider %q: kind must be %s, %s or %s", pf.Name, KindOpenAI, KindAnthropic, KindGemini)
		}
		p.BaseURL = strings.TrimRight(pf.BaseURL, "/")
		if p.BaseURL == "" {
			p.BaseURL = map[string]string{KindOpenAI: "https://api.openai.com/v1", KindAnthropic: "https://api.anthropic.com",
				KindGemini: "https://generativelanguage.googleapis.com"}[pf.Kind]
		}
		if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			bad("provider %q: base_url must be an http(s) URL without credentials", pf.Name)
		} else if u.Scheme == "http" && !pf.AllowPrivate {
			bad("provider %q: plain http is only allowed for a private address: set allow_private (\"Private network\" on the admin page) or use https", pf.Name)
		}
		for j, kr := range pf.Keys {
			sec, err := secret.Resolve(kr.Ref)
			if err != nil {
				bad("provider %q key %d: %v", pf.Name, j+1, err)
				continue
			}
			w := kr.Weight
			if w <= 0 {
				w = 1
			}
			p.Keys = append(p.Keys, ProviderKey{Index: j, Secret: sec, Weight: w})
		}
		if len(pf.Keys) == 0 {
			// Local servers such as Ollama need no key.
			p.Keys = []ProviderKey{{Index: 0, Weight: 1}}
		}
		if clientFor != nil {
			p.Client = clientFor(p)
		}
		p.Pass = &Route{Name: "passthrough:" + p.Name, MaxAttempts: min(len(p.Keys), 3),
			BackoffBase: 200 * time.Millisecond, BackoffMax: 2 * time.Second, FallbackOn: map[string]bool{}}
		for _, k := range p.Keys {
			p.Pass.Targets = append(p.Pass.Targets, &Deployment{ID: fmt.Sprintf("%s#%d", p.Name, k.Index), Key: k, Weight: k.Weight})
		}
		s.Providers[p.Name] = p
	}

	// Models.
	for i, mf := range f.Models {
		if mf.Name == "" {
			bad("models[%d]: name is required", i)
			continue
		}
		if s.Models[mf.Name] != nil {
			bad("model %q: defined twice", mf.Name)
			continue
		}
		p := s.Providers[mf.Provider]
		if p == nil {
			bad("model %q: unknown provider %q", mf.Name, mf.Provider)
			continue
		}
		m := &Model{Name: mf.Name, Provider: p, Upstream: mf.UpstreamModel,
			Caps:     Caps{Tools: yes(mf.Caps.Tools), Vision: yes(mf.Caps.Vision), Reasoning: yes(mf.Caps.Reasoning), Embedding: mf.Caps.Embedding},
			Timeouts: mergeTimeouts(p.Timeouts, mf.Timeouts), ReasoningBudgets: mf.ReasoningBudgets,
			DefaultMaxTokens: mf.DefaultMaxTokens}
		if m.Upstream == "" {
			m.Upstream = mf.Name
		}
		m.Price = Price{Input: mf.Price.InputPerMTok, Output: mf.Price.OutputPerMTok, CachedInput: mf.Price.InputPerMTok, CacheWrite: mf.Price.InputPerMTok}
		if mf.Price.CachedInputPerMTok != nil {
			m.Price.CachedInput = *mf.Price.CachedInputPerMTok
		}
		if mf.Price.CacheWritePerMTok != nil {
			m.Price.CacheWrite = *mf.Price.CacheWritePerMTok
		}
		for _, k := range p.Keys {
			m.Deployments = append(m.Deployments, &Deployment{ID: fmt.Sprintf("%s#%d", m.Name, k.Index), Model: m, Key: k, Weight: k.Weight})
		}
		s.Models[m.Name] = m
		s.ModelNames = append(s.ModelNames, m.Name)
		s.byUpstream[p.Name+"/"+m.Upstream] = m
	}

	// Routes: explicit ones, then one implicit route per model name.
	for name, rf := range f.Routes {
		if s.Models[name] != nil {
			bad("route %q: a model has the same name", name)
			continue
		}
		r := &Route{Name: name, MaxAttempts: rf.Retry.MaxAttempts, BackoffBase: time.Duration(rf.Retry.BackoffBase),
			BackoffMax: time.Duration(rf.Retry.BackoffMax), Fallback: rf.Fallback, FallbackOn: map[string]bool{}}
		for _, on := range rf.FallbackOn {
			if !slices.Contains(schema.FallbackClasses, on) {
				bad("route %q: fallback_on %q is not one of %s", name, on, strings.Join(schema.FallbackClasses, ", "))
			}
			r.FallbackOn[on] = true
		}
		if len(rf.FallbackOn) == 0 {
			r.FallbackOn["rate_limited"], r.FallbackOn["unavailable"] = true, true
		}
		if len(rf.Deployments) == 0 {
			bad("route %q: needs at least one deployment", name)
		}
		for _, t := range rf.Deployments {
			m := s.Models[t.Model]
			if m == nil {
				bad("route %q: unknown model %q", name, t.Model)
				continue
			}
			w := t.Weight
			if w <= 0 {
				w = 1
			}
			for _, d := range m.Deployments {
				r.Targets = append(r.Targets, &Deployment{ID: d.ID, Model: m, Key: d.Key, Weight: w * d.Weight})
			}
		}
		s.Routes[name] = r
		s.RouteNames = append(s.RouteNames, name)
	}
	for _, m := range s.Models {
		s.Routes[m.Name] = &Route{Name: m.Name, Targets: m.Deployments, Implicit: true,
			FallbackOn: map[string]bool{"rate_limited": true, "unavailable": true}}
	}
	for _, r := range s.Routes {
		if r.MaxAttempts <= 0 {
			r.MaxAttempts = max(2, min(len(r.Targets), 3))
		}
		if r.BackoffBase <= 0 {
			r.BackoffBase = 200 * time.Millisecond
		}
		if r.BackoffMax <= 0 {
			r.BackoffMax = 2 * time.Second
		}
		for _, fb := range r.Fallback {
			if s.Routes[fb] == nil && s.dynamicRoute(fb) == nil {
				bad("route %q: unknown fallback %q", r.Name, fb)
			}
		}
	}
	slices.Sort(s.RouteNames)
	slices.Sort(s.ModelNames)

	// Passthrough: explicit mapping, else the first provider of that kind.
	for _, alias := range []struct{ name, kind string }{{"openai", KindOpenAI}, {"anthropic", KindAnthropic}, {"gemini", KindGemini}} {
		if pn, ok := f.Passthrough[alias.name]; ok {
			if p := s.Providers[pn]; p != nil {
				s.Passthrough[alias.name] = p
			} else {
				bad("passthrough %s: unknown provider %q", alias.name, pn)
			}
			continue
		}
		if s.Providers[alias.name] != nil {
			continue // a provider with that name is reached directly
		}
		for _, pf := range expandProviders(f) {
			if p := s.Providers[pf.Name]; p != nil && p.Kind == alias.kind {
				s.Passthrough[alias.name] = p
				break
			}
		}
	}

	// Keys from SQLite.
	for _, kr := range keys {
		k := &Key{ID: kr.ID, Name: kr.Name, Revoked: kr.RevokedAt != nil, LogBodies: kr.LogBodies, Limits: s.Defaults.KeyLimits}
		copy(k.Hash[:], kr.SecretHash)
		if len(kr.Models) > 0 {
			k.Models = map[string]bool{}
			for _, m := range kr.Models {
				k.Models[m] = true
			}
		}
		setIf(&k.Limits.RPM, kr.RPM)
		setIf(&k.Limits.TPM, kr.TPM)
		setIf(&k.Limits.Concurrency, kr.MaxConcurrency)
		setIf(&k.Limits.MaxBodyBytes, kr.MaxBodyBytes)
		if kr.BudgetUSDMonth != nil {
			k.BudgetUSD = *kr.BudgetUSDMonth
		}
		if kr.ExpiresAt != nil {
			k.ExpiresAt = *kr.ExpiresAt
		}
		s.Keys[k.ID] = k
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return s, nil
}

// ModelForUpstream finds the configured model for a provider and upstream
// model name (used to price passthrough requests). It may return nil.
func (s *Snapshot) ModelForUpstream(provider, upstream string) *Model {
	if m := s.byUpstream[provider+"/"+upstream]; m != nil {
		return m
	}
	if m := s.Models[upstream]; m != nil && m.Provider.Name == provider {
		return m
	}
	return nil
}

func yes(b *bool) bool { return b == nil || *b }

func setIf(dst *int64, v *int64) {
	if v != nil {
		*dst = *v
	}
}

func mergeTimeouts(base Timeouts, f TimeoutsFile) Timeouts {
	if f.Connect > 0 {
		base.Connect = time.Duration(f.Connect)
	}
	if f.Headers > 0 {
		base.Headers = time.Duration(f.Headers)
	}
	if f.Idle > 0 {
		base.Idle = time.Duration(f.Idle)
	}
	if f.Total > 0 {
		base.Total = time.Duration(f.Total)
	}
	return base
}
