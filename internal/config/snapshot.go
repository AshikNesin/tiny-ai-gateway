package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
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
	// Off holds the built-in providers (Catalog) that are not on: turned
	// off on the admin page, or their key variable is not set. Each has no
	// keys and a Problem that says why, so a model, route or request that
	// names one gets that reason instead of "unknown provider".
	Off        map[string]*Provider
	Defaults   Defaults
	Tailnet    Tailnet
	byUpstream map[string]*Model // provider/upstream_model -> model, for passthrough pricing
	BuiltAt    time.Time
}

// Tailnet is compiled keyless access from the tailnet (TailnetFile).
type Tailnet struct {
	KeyID string // as configured; empty = off
	// Key is the virtual key keyless requests use. Nil while KeyID names
	// no key, and then keyless access is off: Problem says why.
	Key         *Key
	Problem     string
	Allow, Deny []netip.Prefix
}

// On reports whether keyless access is on.
func (t *Tailnet) On() bool { return t.Key != nil }

// Permits applies the address lists: a denied address is refused, and with
// an allow list only a listed address gets in.
func (t *Tailnet) Permits(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range t.Deny {
		if p.Contains(ip) {
			return false
		}
	}
	if len(t.Allow) == 0 {
		return true
	}
	for _, p := range t.Allow {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ParsePrefix reads an address ("100.101.102.103", "fd7a:115c:a1e0::1")
// or a CIDR range ("100.64.0.0/10") as a range.
func ParsePrefix(v string) (netip.Prefix, error) {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "/") {
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return p, fmt.Errorf("%q is not an address or a CIDR range like 100.64.0.0/10", v)
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(v)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not an address or a CIDR range like 100.64.0.0/10", v)
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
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
	// Problem says why some or all of the provider's keys could not be
	// read ("ANTHROPIC_API_KEY is not set"). With no usable key left the
	// provider is disabled: it stays in the snapshot so requests to it get
	// this message, but it has no keys and no deployments.
	Problem string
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
type Price struct {
	Input, Output, CachedInput, CacheWrite float64
	// guessedCached and guessedWrite mark cache prices the configuration
	// left out, so they were set to the input price. Fill replaces them
	// with the catalog's figure when it has one.
	guessedCached, guessedWrite bool
}

// priceOf compiles a configured price. A missing cache price is the input
// price for now; Fill can do better.
func priceOf(f PriceFile) Price {
	p := Price{Input: f.InputPerMTok, Output: f.OutputPerMTok, CachedInput: f.InputPerMTok, CacheWrite: f.InputPerMTok,
		guessedCached: true, guessedWrite: true}
	if f.CachedInputPerMTok != nil {
		p.CachedInput, p.guessedCached = *f.CachedInputPerMTok, false
	}
	if f.CacheWritePerMTok != nil {
		p.CacheWrite, p.guessedWrite = *f.CacheWritePerMTok, false
	}
	return p
}

// Fill takes the cache prices the configuration left out from cat, the
// catalog's price for the same model, when ok. Without it a cache read on
// Anthropic would be charged at the full input price, ten times too much.
func (p Price) Fill(cat Price, ok bool) Price {
	if !ok {
		return p
	}
	if p.guessedCached {
		p.CachedInput, p.guessedCached = cat.CachedInput, false
	}
	if p.guessedWrite {
		p.CacheWrite, p.guessedWrite = cat.CacheWrite, false
	}
	return p
}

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

// Deployment is one concrete target: model + provider key. The breaker
// for 5xx and timeouts is tracked per Deployment ID; a 401 or 429 is about
// the provider key, so its cooldown is tracked per KeyID ("anthropic#0"),
// shared by every model and by passthrough. Both are stable across reloads
// as long as names and key order do not change.
type Deployment struct {
	ID     string
	KeyID  string
	Model  *Model
	Key    ProviderKey
	Weight int
}

// keyID names a provider key for cooldowns: "provider#index".
func keyID(p *Provider, k ProviderKey) string { return fmt.Sprintf("%s#%d", p.Name, k.Index) }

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
	// Problem is set when the route has no targets because its providers
	// are disabled (Provider.Problem); requests get it as their error.
	Problem string
	// ProblemProviders names the disabled providers behind Problem.
	ProblemProviders []string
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
		if p, _, ok := strings.Cut(m, "/"); ok && s.Provider(p) == nil {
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
		Keys: map[string]*Key{}, Passthrough: map[string]*Provider{}, Off: map[string]*Provider{}, byUpstream: map[string]*Model{},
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
		var problems []string
		for j, kr := range pf.Keys {
			sec, err := secret.Resolve(kr.Ref)
			if errors.Is(err, secret.ErrBadRef) {
				bad("provider %q key %d: %v", pf.Name, j+1, err)
				continue
			}
			if err != nil {
				// A key that is not available here (a variable not set, a
				// key sealed with another TINY_AIGW_SECRET_KEY) disables the
				// key, not the gateway.
				problems = append(problems, keyProblem(kr.Ref, err))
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
		if len(problems) > 0 {
			p.Problem = strings.Join(problems, "; ")
			if len(p.Keys) == 0 {
				p.Problem = pf.Name + " is disabled: " + p.Problem
			}
		}
		if clientFor != nil {
			p.Client = clientFor(p)
		}
		p.Pass = passRoute(p)
		s.Providers[p.Name] = p
	}
	for name, k := range Catalog {
		if s.Providers[name] == nil {
			s.Off[name] = offProvider(f, name, k, baseTimeouts)
		}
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
		p := s.Provider(mf.Provider)
		if p == nil {
			bad("model %q: unknown provider %q: %s", mf.Name, mf.Provider, s.providerList())
			continue
		}
		m := &Model{Name: mf.Name, Provider: p, Upstream: mf.UpstreamModel,
			Caps:     Caps{Tools: yes(mf.Caps.Tools), Vision: yes(mf.Caps.Vision), Reasoning: yes(mf.Caps.Reasoning), Embedding: mf.Caps.Embedding},
			Timeouts: mergeTimeouts(p.Timeouts, mf.Timeouts), ReasoningBudgets: mf.ReasoningBudgets,
			DefaultMaxTokens: mf.DefaultMaxTokens}
		if m.Upstream == "" {
			m.Upstream = mf.Name
		}
		m.Price = priceOf(mf.Price)
		for _, k := range p.Keys {
			m.Deployments = append(m.Deployments, &Deployment{ID: fmt.Sprintf("%s#%d", m.Name, k.Index), KeyID: keyID(p, k), Model: m, Key: k, Weight: k.Weight})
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
		var models []*Model
		for _, t := range rf.Deployments {
			// A target is a name from models:, or provider/model as the
			// unified API accepts it.
			m := s.Models[t.Model]
			if m == nil {
				m = s.dynamicModel(t.Model)
			}
			if m == nil {
				bad("route %q: unknown model %q: a route target is a name from models: or provider/model (%s)", name, t.Model, s.providerList())
				continue
			}
			models = append(models, m)
			w := t.Weight
			if w <= 0 {
				w = 1
			}
			for _, d := range m.Deployments {
				r.Targets = append(r.Targets, &Deployment{ID: d.ID, KeyID: d.KeyID, Model: m, Key: d.Key, Weight: w * d.Weight})
			}
		}
		if len(r.Targets) == 0 {
			r.Problem, r.ProblemProviders = routeProblem(models)
		}
		s.Routes[name] = r
		s.RouteNames = append(s.RouteNames, name)
	}
	for _, m := range s.Models {
		s.Routes[m.Name] = &Route{Name: m.Name, Targets: m.Deployments, Implicit: true,
			FallbackOn: map[string]bool{"rate_limited": true, "unavailable": true}, Problem: noKeys(m.Provider), ProblemProviders: noKeysName(m.Provider)}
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

	// Passthrough aliases: /openai/... reaches the provider named openai,
	// unless passthrough: says another one. There is no guessing: a
	// request never goes to a provider nobody named for it.
	for alias, pn := range f.Passthrough {
		if p := s.Provider(pn); p != nil {
			s.Passthrough[alias] = p
		} else {
			bad("passthrough %s: unknown provider %q: %s", alias, pn, s.providerList())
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

	s.Tailnet.KeyID = f.Tailnet.Key
	for _, l := range []struct {
		name string
		in   []string
		out  *[]netip.Prefix
	}{{"allow", f.Tailnet.Allow, &s.Tailnet.Allow}, {"deny", f.Tailnet.Deny, &s.Tailnet.Deny}} {
		for _, v := range l.in {
			p, err := ParsePrefix(v)
			if err != nil {
				bad("tailnet %s: %v", l.name, err)
				continue
			}
			*l.out = append(*l.out, p)
		}
	}
	// A key id that names no key turns keyless access off rather than
	// failing the build: a configuration exported from one gateway still
	// imports on another that has different keys.
	if id := f.Tailnet.Key; id != "" {
		if s.Tailnet.Key = s.Keys[id]; s.Tailnet.Key == nil {
			s.Tailnet.Problem = fmt.Sprintf("tailnet key %q does not exist, so keyless access is off", id)
		}
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return s, nil
}

// Provider returns the provider with a name: one that is on, or a
// built-in one that is off (Off), or nil when no provider has that name.
func (s *Snapshot) Provider(name string) *Provider {
	if p := s.Providers[name]; p != nil {
		return p
	}
	return s.Off[name]
}

// providerList names the providers for an "unknown provider" error.
func (s *Snapshot) providerList() string {
	on := slices.Sorted(maps.Keys(s.Providers))
	if len(on) == 0 {
		return "no provider is on yet"
	}
	return "the providers are " + strings.Join(on, ", ")
}

// passRoute is the route passthrough requests use. It retries like the
// unified API: at least twice, so a one-key provider gets a second try
// after a 5xx or a 529. Nothing is retried once bytes reached the client.
func passRoute(p *Provider) *Route {
	r := &Route{Name: "passthrough:" + p.Name, MaxAttempts: max(2, min(len(p.Keys), 3)),
		BackoffBase: 200 * time.Millisecond, BackoffMax: 2 * time.Second, FallbackOn: map[string]bool{}, Problem: noKeys(p), ProblemProviders: noKeysName(p)}
	for _, k := range p.Keys {
		id := keyID(p, k)
		r.Targets = append(r.Targets, &Deployment{ID: id, KeyID: id, Key: k, Weight: k.Weight})
	}
	return r
}

// offProvider is a built-in provider that is not on, with the reason.
func offProvider(f *File, name string, k Known, t Timeouts) *Provider {
	var problem string
	switch {
	case slices.Contains(f.DisabledProviders, name):
		problem = name + " is turned off on the admin page"
	case f.AutoProviders != nil && !*f.AutoProviders:
		problem = name + " is built in but not listed under providers (auto_providers is false)"
	default:
		problem = name + " is built in but " + strings.Join(k.Env, " or ") + " is not set"
	}
	p := &Provider{Name: name, Kind: k.Kind, BaseURL: k.BaseURL, Timeouts: t, Problem: problem}
	p.Pass = passRoute(p)
	return p
}

// keyProblem says in plain words why a key reference could not be read.
func keyProblem(ref string, err error) string {
	kind, rest, _ := strings.Cut(ref, ":")
	switch kind {
	case "env":
		return rest + " is not set"
	case "enc":
		if !secret.CanSeal() {
			return "cannot decrypt stored key: " + secret.MasterKeyEnv + " is not set"
		}
		return "cannot decrypt stored key: was " + secret.MasterKeyEnv + " changed?"
	}
	return strings.TrimPrefix(err.Error(), "secret: ")
}

// noKeys returns the provider's problem when it has no usable key.
func noKeys(p *Provider) string {
	if len(p.Keys) == 0 {
		return p.Problem
	}
	return ""
}

// noKeysName names the provider when it has no usable key.
func noKeysName(p *Provider) []string {
	if noKeys(p) == "" {
		return nil
	}
	return []string{p.Name}
}

// routeProblem explains a route left with no targets: the problems of the
// disabled providers behind it.
func routeProblem(models []*Model) (string, []string) {
	var out, provs []string
	for _, m := range models {
		if m.Provider.Problem == "" {
			continue
		}
		if !slices.Contains(out, m.Provider.Problem) {
			out = append(out, m.Provider.Problem)
		}
		if !slices.Contains(provs, m.Provider.Name) {
			provs = append(provs, m.Provider.Name)
		}
	}
	return strings.Join(out, "; "), provs
}

// Problems lists the providers that have one, by name.
func (s *Snapshot) Problems() map[string]string {
	out := map[string]string{}
	for name, p := range s.Providers {
		if p.Problem != "" {
			out[name] = p.Problem
		}
	}
	return out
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
