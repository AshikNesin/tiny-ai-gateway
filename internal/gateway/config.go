// The configuration as stored and exported: providers, models, routes and
// settings. It lives in SQLite (config_store.go) and is compiled with the
// keys into an immutable Snapshot (snapshot.go).
//
// Loading has three phases: parse (YAML to File), validate (do the pieces
// fit?), compile (lookup-ready maps and pointers). The Snapshot is never
// modified after Build returns; a reload builds a new one and swaps a
// pointer. See learn/05-config-and-snapshots.md and ADR-0006.

package gateway

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// File is the whole configuration. It is stored as rows in SQLite (see
// store.go, ADR-0021) and read from or written to YAML only by import and
// export.
type File struct {
	Providers   []ProviderFile       `yaml:"providers,omitempty"`
	Models      []ModelFile          `yaml:"models,omitempty"`
	Routes      map[string]RouteFile `yaml:"routes,omitempty"`
	Passthrough map[string]string    `yaml:"passthrough,omitempty"` // "openai" -> provider name
	Defaults    DefaultsFile         `yaml:"defaults,omitempty"`
	// AutoProviders adds every built-in provider whose API key variable is
	// set (see catalog.go). Default true.
	AutoProviders *bool `yaml:"auto_providers,omitempty"`
	// DisabledProviders lists built-in providers that stay off even though
	// their key variable is set: what deleting one on the admin page saves.
	DisabledProviders []string `yaml:"disabled_providers,omitempty"`
	// Tailnet is Settings > Tailnet: the embedded tailnet node and keyless
	// access from it (ADR-0044, ADR-0045).
	Tailnet TailnetSettings `yaml:"tailnet,omitempty"`
}

// TailnetSettings configure the embedded tailnet node and the built-in
// Tailnet caller: requests with no key that arrive over the tailnet from a
// machine of the gateway's own tailnet.
type TailnetSettings struct {
	// Enabled runs the tailnet node. TINY_AIGW_TAILSCALE=1 (or -tailscale)
	// runs it whatever this says.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled"`
	// Keyless lets the tailnet's own machines call without a key.
	Keyless bool `yaml:"keyless,omitempty" json:"keyless"`
	// ExitNode routes outbound upstream LLM traffic through a Tailscale
	// exit node when available, falling back to direct outbound whenever the
	// tailnet or exit node is unavailable (ADR-0053). Supported values: ""
	// (disabled), "auto" (or "auto:any" / "true"), or a peer hostname,
	// MagicDNS name, Tailscale IP, or StableNodeID.
	// TINY_AIGW_TAILSCALE_EXIT_NODE (or -tailscale-exit-node) overrides this.
	ExitNode string `yaml:"exit_node,omitempty" json:"exit_node"`
	// Allow and Deny are IP addresses or CIDR prefixes of the calling
	// machine. Deny wins; an empty Allow allows every tailnet address.
	Allow []string `yaml:"allow,omitempty" json:"allow"`
	Deny  []string `yaml:"deny,omitempty" json:"deny"`
	// The Tailnet caller's own limits, like a key's. Empty or 0 means the
	// gateway default; a budget of 0 means none.
	Models         []string `yaml:"models,omitempty" json:"models"`
	RPM            int64    `yaml:"rpm,omitempty" json:"rpm,omitempty"`
	TPM            int64    `yaml:"tpm,omitempty" json:"tpm,omitempty"`
	Concurrency    int64    `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	BudgetUSDMonth float64  `yaml:"budget_usd_month,omitempty" json:"budget_usd_month,omitempty"`
	// LogBodies stores the request and response bodies of keyless calls,
	// as a key's log_bodies does (ADR-0028).
	LogBodies bool `yaml:"log_bodies,omitempty" json:"log_bodies"`
}

// ProviderFile is one upstream API.
type ProviderFile struct {
	Name         string       `yaml:"name" json:"name"`
	Kind         string       `yaml:"kind,omitempty" json:"kind,omitempty"` // openai_compatible | anthropic | gemini
	BaseURL      string       `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	Keys         []KeyRefFile `yaml:"keys,omitempty" json:"keys,omitempty"`
	AllowPrivate bool         `yaml:"allow_private,omitempty" json:"allow_private,omitempty"`
	Timeouts     TimeoutsFile `yaml:"timeouts,omitempty" json:"timeouts"`
	Quirks       QuirksFile   `yaml:"quirks,omitempty" json:"quirks"`
}

// KeyRefFile is a provider key reference, written either as a bare string
// ("env:OPENAI_API_KEY") or as {ref, weight}.
type KeyRefFile struct {
	Ref    string `yaml:"ref" json:"ref"`
	Weight int    `yaml:"weight,omitempty" json:"weight,omitempty"`
}

// MarshalYAML writes a key with the default weight as a bare string.
func (k KeyRefFile) MarshalYAML() (any, error) {
	if k.Weight <= 1 {
		return k.Ref, nil
	}
	type plain KeyRefFile
	return plain(k), nil
}

// UnmarshalYAML accepts both the string and the mapping form.
func (k *KeyRefFile) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		k.Ref, k.Weight = n.Value, 1
		return nil
	}
	type plain KeyRefFile
	return n.Decode((*plain)(k))
}

// QuirksFile lists known differences of OpenAI-compatible providers.
type QuirksFile struct {
	NoStreamOptions bool `yaml:"no_stream_options,omitempty" json:"no_stream_options,omitempty"` // rejects stream_options
	// MessagesModels names the models the provider serves only on its
	// Anthropic-format endpoint (/v1/messages) and not on /chat/completions:
	// a hosted gateway that offers Claude next to OpenAI-format models. An
	// entry is an upstream model name, or a prefix ending in "*" such as
	// "claude-*". See ADR-0055.
	MessagesModels []string `yaml:"messages_models,omitempty" json:"messages_models,omitempty"`
}

// TimeoutsFile holds the three stream timeouts (learn/03-streaming-and-sse.md). Zero = default.
type TimeoutsFile struct {
	Connect Duration `yaml:"connect,omitempty" json:"connect,omitempty"`
	Headers Duration `yaml:"headers,omitempty" json:"headers,omitempty"`
	Idle    Duration `yaml:"idle,omitempty" json:"idle,omitempty"`
	Total   Duration `yaml:"total,omitempty" json:"total,omitempty"`
}

// ModelFile is one model a client can name.
type ModelFile struct {
	Name             string         `yaml:"name" json:"name"`
	Provider         string         `yaml:"provider" json:"provider"`
	UpstreamModel    string         `yaml:"upstream_model,omitempty" json:"upstream_model,omitempty"`
	Caps             CapsFile       `yaml:"caps,omitempty" json:"caps"`
	Price            PriceFile      `yaml:"price,omitempty" json:"price"`
	Timeouts         TimeoutsFile   `yaml:"timeouts,omitempty" json:"timeouts"`
	ReasoningBudgets map[string]int `yaml:"reasoning_budgets,omitempty" json:"reasoning_budgets,omitempty"` // effort -> thinking tokens
	DefaultMaxTokens int            `yaml:"default_max_tokens,omitempty" json:"default_max_tokens,omitempty"`
}

// CapsFile declares what a model can do. Unset means "assume yes"; only an
// explicit false removes the model from candidates.
type CapsFile struct {
	Tools     *bool `yaml:"tools,omitempty" json:"tools,omitempty"`
	Vision    *bool `yaml:"vision,omitempty" json:"vision,omitempty"`
	Reasoning *bool `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	Embedding bool  `yaml:"embedding,omitempty" json:"embedding,omitempty"`
}

// PriceFile is USD per million tokens. Cached and cache-write prices
// default to the input price.
type PriceFile struct {
	InputPerMTok       float64  `yaml:"input_per_mtok,omitempty" json:"input_per_mtok"`
	OutputPerMTok      float64  `yaml:"output_per_mtok,omitempty" json:"output_per_mtok"`
	CachedInputPerMTok *float64 `yaml:"cached_input_per_mtok,omitempty" json:"cached_input_per_mtok,omitempty"`
	CacheWritePerMTok  *float64 `yaml:"cache_write_per_mtok,omitempty" json:"cache_write_per_mtok,omitempty"`
}

// RouteFile maps an alias to weighted deployments.
type RouteFile struct {
	Deployments []RouteTargetFile `yaml:"deployments" json:"deployments"`
	Retry       RetryFile         `yaml:"retry,omitempty" json:"retry"`
	Fallback    []string          `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	FallbackOn  []string          `yaml:"fallback_on,omitempty" json:"fallback_on,omitempty"`
}

// RouteTargetFile is one weighted model in a route.
type RouteTargetFile struct {
	Model  string `yaml:"model" json:"model"`
	Weight int    `yaml:"weight,omitempty" json:"weight,omitempty"`
}

// RetryFile tunes retries for a route.
type RetryFile struct {
	MaxAttempts int      `yaml:"max_attempts,omitempty" json:"max_attempts,omitempty"`
	BackoffBase Duration `yaml:"backoff_base,omitempty" json:"backoff_base,omitempty"`
	BackoffMax  Duration `yaml:"backoff_max,omitempty" json:"backoff_max,omitempty"`
}

// DefaultsFile holds gateway-wide defaults.
type DefaultsFile struct {
	KeyLimits            LimitsFile   `yaml:"key_limits,omitempty" json:"key_limits"`
	RequestRetentionDays int          `yaml:"request_retention_days,omitempty" json:"request_retention_days,omitempty"`
	BodyRetentionDays    int          `yaml:"body_retention_days,omitempty" json:"body_retention_days,omitempty"`
	RetryBudgetRatio     float64      `yaml:"retry_budget_ratio,omitempty" json:"retry_budget_ratio,omitempty"` // unused since ADR-0043; kept so old files load
	MaxInflightBodyBytes ByteSize     `yaml:"max_inflight_body_bytes,omitempty" json:"max_inflight_body_bytes,omitempty"`
	Timeouts             TimeoutsFile `yaml:"timeouts,omitempty" json:"timeouts"`
}

// LimitsFile is the default per-key limits. Zero means unlimited.
type LimitsFile struct {
	RPM          int64    `yaml:"rpm,omitempty" json:"rpm,omitempty"`
	TPM          int64    `yaml:"tpm,omitempty" json:"tpm,omitempty"`
	Concurrency  int64    `yaml:"concurrency,omitempty" json:"concurrency,omitempty"`
	MaxBodyBytes ByteSize `yaml:"max_body_bytes,omitempty" json:"max_body_bytes,omitempty"`
}

// Parse decodes YAML (an import), rejecting unknown fields so typos are
// errors. Errors do not name the file: the caller, who knows it, does.
func ParseConfig(b []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		var te *yaml.TypeError
		if errors.As(err, &te) {
			return nil, errors.New(strings.Join(plainTypeErrors(te.Errors), "\n"))
		}
		return nil, err
	}
	return &f, nil
}

// yamlShapes says in words what each part of the file must look like, for
// errors such as "cannot unmarshal !!seq into map[string]RouteFile".
var yamlShapes = map[string]string{
	"[]ProviderFile":       "providers must be a list: - {name: ..., kind: ..., base_url: ...}",
	"ProviderFile":         "each provider must be a map: {name: ..., kind: ..., base_url: ...}",
	"[]ModelFile":          "models must be a list: - {name: ..., provider: ..., upstream_model: ...}",
	"ModelFile":            "each model must be a map: {name: ..., provider: ..., upstream_model: ...}",
	"map[string]RouteFile": "routes must be a map of name → {deployments: [...]}, e.g. routes: {smart: {deployments: [{model: sonnet}]}}",
	"RouteFile":            "each route must be a map: {deployments: [{model: ...}], fallback: [...]}",
	"[]RouteTargetFile":    "deployments must be a list: [{model: NAME}, {model: provider/model}]",
	"RouteTargetFile":      "each deployment must be a map: {model: NAME, weight: N}",
	"map[string]string":    "passthrough must be a map: {openai: PROVIDER}",
	"[]string":             "this must be a list: [a, b]",
	"int":                  "this must be a whole number",
	"int64":                "this must be a whole number",
	"float64":              "this must be a number",
	"bool":                 "this must be true or false",
	"string":               "this must be text",
}

// plainTypeErrors rewrites the YAML decoder's type errors ("line 5: cannot
// unmarshal !!seq into map[string]RouteFile") without Go types.
func plainTypeErrors(errs []string) []string {
	out := make([]string, len(errs))
	for i, e := range errs {
		out[i] = e
		_, goType, ok := strings.Cut(e, " into ")
		if !ok {
			continue
		}
		line, _, _ := strings.Cut(e, ": ")
		goType = strings.ReplaceAll(goType, "gateway.", "")
		if shape, ok := yamlShapes[goType]; ok {
			out[i] = line + ": " + shape
		} else {
			out[i] = strings.ReplaceAll(e, "gateway.", "")
		}
	}
	return out
}

// CheckRouteName refuses a route name with a "/": that form means
// provider/model, so a route "openai/x" would hide the model x on openai.
func CheckRouteName(name string) error {
	if name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("route name %q: must not be empty or contain \"/\" (that form means provider/model)", name)
	}
	return nil
}

// Duration is a time.Duration written as "30s" in YAML.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes a Duration back as "30s", so an edited file stays readable.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// MarshalJSON and UnmarshalJSON use the same "30s" form in the admin API.
func (d Duration) MarshalJSON() ([]byte, error) {
	return strconv.AppendQuote(nil, time.Duration(d).String()), nil
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	s, err := strconv.Unquote(string(b))
	if err != nil {
		return fmt.Errorf("duration must be a string such as \"30s\"")
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// ByteSize is a size written as "25MB", "512KB" or a plain number of bytes.
type ByteSize int64

func (b *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseByteSize(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*b = ByteSize(v)
	return nil
}

// MarshalYAML writes a ByteSize as "25MB" when it is a whole number of
// MB or KB, so an exported file reads like a hand-written one.
func (b ByteSize) MarshalYAML() (any, error) {
	switch {
	case b > 0 && b%(1<<20) == 0:
		return strconv.FormatInt(int64(b)>>20, 10) + "MB", nil
	case b > 0 && b%(1<<10) == 0:
		return strconv.FormatInt(int64(b)>>10, 10) + "KB", nil
	}
	return int64(b), nil
}

// ParseByteSize parses "25MB", "512KB", "1GB" or "1048576" (powers of 1024).
func ParseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		m      int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(s, u.suffix) {
			s, mult = strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), u.m
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mult, nil
}
