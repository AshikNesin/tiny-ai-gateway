// Package pricing knows the list prices of models, taken from models.dev,
// so the gateway can price a request to a model nobody configured a price
// for. A copy of the list is built into the binary (models.json); an
// optional background refresh replaces it with a fresh download. A model
// models.dev stops listing keeps its last known price (ADR-0042).
//
// Prices here are the fallback. The cost a provider reports itself comes
// first, then a price in the configuration. See
// learn/09-usage-and-cost.md and ADR-0027.
//
// The same catalog also says what each model can take: its context window,
// its output limit, and whether it reasons and reads images (Info). GET
// /v1/models passes these on to clients that pick models from the list,
// such as pi (ADR-0041).
package pricing

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Price is USD per million tokens of each kind.
type Price struct {
	Input, Output, CachedInput, CacheWrite float64
}

// DefaultURL is models.dev's catalog of providers and models.
const DefaultURL = "https://models.dev/api.json"

// MaxBytes limits a downloaded catalog. The file was about 7 MB in
// December 2026.
const MaxBytes = 64 << 20

//go:embed models.json
var builtin []byte

// Table maps a provider and model to a price. It is never changed after
// Parse returns, so many goroutines can read it without locks.
type Table struct {
	prices map[string]Price // "provider/model"
	info   map[string]Info  // same keys; only models with a price
	known  map[string]bool  // the providers with at least one price
}

// Info is what the catalog says a model can take. A zero field means the
// catalog does not say.
type Info struct {
	Context   int  // tokens in the context window, input and output together
	Output    int  // most tokens in one answer
	Reasoning bool // it can think before answering
	Image     bool // it reads images
}

// file is the part of models.dev's api.json the gateway reads. The
// built-in models.json has the same shape, with everything but prices,
// limits, reasoning and image input left out.
type file map[string]struct {
	Models map[string]struct {
		Cost *struct {
			Input      float64  `json:"input"`
			Output     float64  `json:"output"`
			CacheRead  *float64 `json:"cache_read"`
			CacheWrite *float64 `json:"cache_write"`
		} `json:"cost"`
		Reasoning  bool `json:"reasoning"`
		Modalities struct {
			Input []string `json:"input"`
		} `json:"modalities"`
		Limit struct {
			Context int `json:"context"`
			Output  int `json:"output"`
		} `json:"limit"`
	} `json:"models"`
}

// Parse reads a catalog in models.dev's shape. Models without a "cost"
// are skipped. A missing cache price defaults to the input price, as it
// does in gateway.yaml.
func Parse(data []byte) (*Table, error) {
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("pricing: %w", err)
	}
	t := &Table{prices: map[string]Price{}, info: map[string]Info{}, known: map[string]bool{}}
	for pid, p := range f {
		for mid, m := range p.Models {
			c := m.Cost
			if c == nil {
				continue
			}
			pr := Price{Input: c.Input, Output: c.Output, CachedInput: c.Input, CacheWrite: c.Input}
			if c.CacheRead != nil {
				pr.CachedInput = *c.CacheRead
			}
			if c.CacheWrite != nil {
				pr.CacheWrite = *c.CacheWrite
			}
			t.prices[pid+"/"+mid] = pr
			t.known[pid] = true
			t.info[pid+"/"+mid] = Info{Context: m.Limit.Context, Output: m.Limit.Output,
				Reasoning: m.Reasoning, Image: slices.Contains(m.Modalities.Input, "image")}
		}
	}
	if len(t.prices) == 0 {
		return nil, errors.New("pricing: the catalog lists no prices")
	}
	return t, nil
}

// Len returns how many models have a price.
func (t *Table) Len() int { return len(t.prices) }

// Keep copies into t every model that old prices and t does not, and
// returns how many it copied. models.dev drops a model once its provider
// retires it, but gateways keep calling it for months; without its last
// known price such a request would be recorded as free and slip past
// every budget (ADR-0042). Call Keep on a fresh table before anything
// else reads it.
func (t *Table) Keep(old *Table) int {
	n := 0
	for k, p := range old.prices {
		if _, ok := t.prices[k]; ok {
			continue
		}
		t.prices[k] = p
		pid, _, _ := strings.Cut(k, "/")
		t.known[pid] = true
		if i, ok := old.info[k]; ok {
			t.info[k] = i
		}
		n++
	}
	return n
}

// aliases maps a gateway provider name to its models.dev id where the
// two differ. Every other provider is looked up by its own name, so a
// provider named "groq" or "deepseek" finds its prices too.
var aliases = map[string]string{"gemini": "google"}

// Lookup returns the list price of a model on a provider. It tries the
// name as given, then without a "models/" prefix (Gemini) and without a
// trailing date ("claude-haiku-4-5-20251001" -> "claude-haiku-4-5"). For a
// provider the catalog does not know at all, it then tries the company
// that makes the model (maker, ADR-0057).
func (t *Table) Lookup(provider, model string) (Price, bool) {
	k, ok := t.key(provider, model)
	return t.prices[k], ok
}

// Info returns what the catalog says a model can take, found the same way
// as Lookup finds its price.
func (t *Table) Info(provider, model string) (Info, bool) {
	k, ok := t.key(provider, model)
	return t.info[k], ok
}

// key finds the catalog's "provider/model" key for a model, trying the
// names Lookup describes.
func (t *Table) key(provider, model string) (string, bool) {
	if id, ok := aliases[provider]; ok {
		provider = id
	}
	model = strings.TrimPrefix(model, "models/")
	if k, ok := t.find(provider, model); ok {
		return k, true
	}
	if t.known[provider] {
		// The catalog lists this provider's own prices and this model is
		// not among them. Another company's price would be a wrong guess.
		return "", false
	}
	if p, m, ok := t.maker(model); ok {
		return t.find(p, m)
	}
	return "", false
}

// find looks one model up under one catalog provider, with and without a
// trailing date.
func (t *Table) find(provider, model string) (string, bool) {
	if _, ok := t.prices[provider+"/"+model]; ok {
		return provider + "/" + model, true
	}
	if base, ok := stripDate(model); ok {
		_, ok := t.prices[provider+"/"+base]
		return provider + "/" + base, ok
	}
	return "", false
}

// vendors maps the first part of a "vendor/model" name to the catalog
// provider and the prefix that provider puts before its model names, where
// the vendor is not simply a catalog provider under the same name.
var vendors = map[string][2]string{
	"fireworks": {"fireworks-ai", "accounts/fireworks/models/"},
}

// makers maps the start of a model name to the company that makes it.
var makers = []struct{ prefix, provider string }{
	{"claude-", "anthropic"},
	{"gpt-", "openai"},
	{"chatgpt-", "openai"},
	{"gemini-", "google"},
	{"grok-", "xai"},
}

// maker guesses which catalog provider makes a model, from its name alone,
// and returns that provider and the model's name there. A reseller (a
// provider that sells other companies' models under its own name) is not
// in the catalog, but the models it sells are: "claude-sonnet-5-6" is
// Anthropic's, "xai/grok-4.5" is xAI's. The maker's list price is the best
// estimate there is of what such a request cost (ADR-0057).
func (t *Table) maker(model string) (provider, name string, ok bool) {
	if vendor, rest, found := strings.Cut(model, "/"); found {
		if v, ok := vendors[vendor]; ok {
			return v[0], v[1] + rest, true
		}
		if t.known[vendor] {
			return vendor, rest, true
		}
		return "", "", false
	}
	for _, m := range makers {
		if strings.HasPrefix(model, m.prefix) {
			return m.provider, model, true
		}
	}
	// OpenAI's o-series: o1, o3-mini, o4-mini.
	if len(model) > 1 && model[0] == 'o' && model[1] >= '1' && model[1] <= '9' {
		return "openai", model, true
	}
	return "", "", false
}

// Models lists the priced models of one provider, sorted by name. The
// admin page offers them as model names on the Connect page.
func (t *Table) Models(provider string) []string {
	if id, ok := aliases[provider]; ok {
		provider = id
	}
	out := []string{}
	for k := range t.prices {
		if m, ok := strings.CutPrefix(k, provider+"/"); ok {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}

// stripDate removes a trailing "-20251001" or "-2025-10-01".
func stripDate(m string) (string, bool) {
	if i := len(m) - 9; i > 0 && m[i] == '-' && digits(m[i+1:]) {
		return m[:i], true
	}
	if i := len(m) - 11; i > 0 && m[i] == '-' && m[i+5] == '-' && m[i+8] == '-' &&
		digits(m[i+1:i+5]) && digits(m[i+6:i+8]) && digits(m[i+9:]) {
		return m[:i], true
	}
	return "", false
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// Encode writes the table in models.dev's shape, sorted, one model per
// line, so a refreshed models.json shows up in git as a readable diff.
func (t *Table) Encode() []byte {
	keys := make([]string, 0, len(t.prices))
	for k := range t.prices {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	type cost struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
	}
	type limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	}
	type modalities struct {
		Input []string `json:"input"`
	}
	// The fields a model does not have are left out, to keep the file
	// small: most models have no image input, some do not reason.
	type model struct {
		Cost       cost        `json:"cost"`
		Limit      *limit      `json:"limit,omitempty"`
		Reasoning  bool        `json:"reasoning,omitempty"`
		Modalities *modalities `json:"modalities,omitempty"`
	}
	var b bytes.Buffer
	b.WriteString("{")
	last := ""
	for i, k := range keys {
		pid, mid, _ := strings.Cut(k, "/") // provider ids have no slash; model ids may
		if pid != last {
			if last != "" {
				b.WriteString("\n}},")
			}
			name, _ := json.Marshal(pid)
			fmt.Fprintf(&b, "\n%s:{\"models\":{", name)
			last = pid
		} else if i > 0 {
			b.WriteString(",")
		}
		p, in := t.prices[k], t.info[k]
		m := model{Cost: cost{p.Input, p.Output, p.CachedInput, p.CacheWrite}, Reasoning: in.Reasoning}
		if in.Context > 0 || in.Output > 0 {
			m.Limit = &limit{in.Context, in.Output}
		}
		if in.Image {
			m.Modalities = &modalities{[]string{"text", "image"}}
		}
		name, _ := json.Marshal(mid)
		c, _ := json.Marshal(m)
		fmt.Fprintf(&b, "\n%s:%s", name, c)
	}
	if last != "" {
		b.WriteString("\n}}")
	}
	b.WriteString("\n}\n")
	return b.Bytes()
}

// Builtin returns the table built into the binary.
var Builtin = sync.OnceValue(func() *Table {
	t, err := Parse(builtin)
	if err != nil {
		panic("pricing: built-in models.json: " + err.Error()) // caught by TestBuiltin
	}
	return t
})

// Download fetches and parses a catalog. The body is limited to MaxBytes.
func Download(ctx context.Context, client *http.Client, url string) (*Table, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pricing: download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pricing: download: %s answered %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("pricing: download: %w", err)
	}
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("pricing: download: larger than %d bytes", MaxBytes)
	}
	return Parse(data)
}

// Catalog holds the current table. Lookups read an atomic pointer, so a
// refresh never makes a request wait.
type Catalog struct {
	t atomic.Pointer[Table]
}

// NewCatalog returns a catalog that starts with the built-in table.
func NewCatalog() *Catalog {
	c := &Catalog{}
	c.t.Store(Builtin())
	return c
}

// Lookup returns the list price of a model on a provider.
func (c *Catalog) Lookup(provider, model string) (Price, bool) {
	return c.t.Load().Lookup(provider, model)
}

// Info returns what the catalog says a model on a provider can take.
func (c *Catalog) Info(provider, model string) (Info, bool) {
	return c.t.Load().Info(provider, model)
}

// Models lists the priced models of one provider, sorted by name.
func (c *Catalog) Models(provider string) []string { return c.t.Load().Models(provider) }

// Len returns how many models the current table prices.
func (c *Catalog) Len() int { return c.t.Load().Len() }

// Set replaces the table.
func (c *Catalog) Set(t *Table) { c.t.Store(t) }

// Refresh downloads the catalog now and then every interval until ctx is
// done. A failed download is logged and the current table is kept. A
// model the download no longer lists keeps its current price (Keep). Prices
// change rarely, so the interval is at least an hour: a typo like "1s"
// must not hammer models.dev.
func (c *Catalog) Refresh(ctx context.Context, url string, every time.Duration) {
	every = max(every, time.Hour)
	client := &http.Client{Timeout: time.Minute}
	for {
		dctx, cancel := context.WithTimeout(ctx, time.Minute)
		t, err := Download(dctx, client, url)
		cancel()
		if err != nil {
			slog.Warn("pricing: refresh failed; keeping the current prices", "err", err)
		} else {
			kept := t.Keep(c.t.Load())
			c.Set(t)
			slog.Info("pricing: refreshed", "models", t.Len(), "kept", kept)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
