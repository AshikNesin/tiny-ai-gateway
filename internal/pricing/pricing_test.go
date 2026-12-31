package pricing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const sample = `{
  "anthropic": {"id": "anthropic", "models": {
    "claude-haiku-4-5": {"name": "Haiku", "cost": {"input": 1, "output": 5, "cache_read": 0.1, "cache_write": 1.25},
      "reasoning": true, "modalities": {"input": ["text", "image", "pdf"]}, "limit": {"context": 200000, "output": 64000}},
    "no-price": {"name": "x"}
  }},
  "google": {"models": {"gemini-x": {"cost": {"input": 0.3, "output": 2.5}}}},
  "openrouter": {"models": {"anthropic/claude-sonnet-4.6": {"cost": {"input": 3, "output": 15}}}},
  "fireworks-ai": {"models": {"accounts/fireworks/models/glm-x": {"cost": {"input": 0.5, "output": 1}}}}
}`

func TestBuiltin(t *testing.T) {
	if n := Builtin().Len(); n < 100 {
		t.Fatalf("built-in table has only %d prices", n)
	}
}

func TestLookup(t *testing.T) {
	tb, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if tb.Len() != 4 {
		t.Fatalf("len %d, want 4 (a model with no cost is skipped)", tb.Len())
	}
	cases := []struct {
		provider, model string
		input, cached   float64
		ok              bool
	}{
		{"anthropic", "claude-haiku-4-5", 1, 0.1, true},
		{"anthropic", "claude-haiku-4-5-20251001", 1, 0.1, true},   // date stripped
		{"anthropic", "claude-haiku-4-5-2025-10-01", 1, 0.1, true}, // dashed date
		{"gemini", "gemini-x", 0.3, 0.3, true},                     // alias; cache price defaults to input
		{"gemini", "models/gemini-x", 0.3, 0.3, true},
		{"openrouter", "anthropic/claude-sonnet-4.6", 3, 3, true},
		{"anthropic", "no-price", 0, 0, false},
		{"google", "claude-haiku-4-5", 0, 0, false}, // wrong provider
		{"anthropic", "claude-haiku-4-5-beta", 0, 0, false},
		// A provider the catalog does not know: priced by the model's maker.
		{"exe-dev", "claude-haiku-4-5", 1, 0.1, true},
		{"exe-dev", "claude-haiku-4-5-20251001", 1, 0.1, true},
		{"exe-dev", "anthropic/claude-haiku-4-5", 1, 0.1, true}, // vendor prefix
		{"exe-dev", "gemini-x", 0.3, 0.3, true},
		{"exe-dev", "fireworks/glm-x", 0.5, 0.5, true},      // vendor with its own naming
		{"exe-dev", "nobody/claude-haiku-4-5", 0, 0, false}, // unknown vendor
		{"exe-dev", "llama-3", 0, 0, false},                 // no known maker
		// A provider the catalog knows is never priced by another company.
		{"openrouter", "claude-haiku-4-5", 0, 0, false},
	}
	for _, c := range cases {
		p, ok := tb.Lookup(c.provider, c.model)
		if ok != c.ok || p.Input != c.input || p.CachedInput != c.cached {
			t.Errorf("%s/%s: %+v %v", c.provider, c.model, p, ok)
		}
	}
}

func TestInfo(t *testing.T) {
	tb, _ := Parse([]byte(sample))
	want := Info{Context: 200000, Output: 64000, Reasoning: true, Image: true}
	for _, m := range []string{"claude-haiku-4-5", "claude-haiku-4-5-20251001"} {
		if in, ok := tb.Info("anthropic", m); !ok || in != want {
			t.Errorf("%s: %+v %v", m, in, ok)
		}
	}
	// Known but without facts: every field unknown.
	if in, ok := tb.Info("gemini", "gemini-x"); !ok || in != (Info{}) {
		t.Errorf("gemini-x: %+v %v", in, ok)
	}
	if _, ok := tb.Info("anthropic", "no-price"); ok {
		t.Error("a model with no price has no info either")
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	tb, _ := Parse([]byte(sample))
	again, err := Parse(tb.Encode())
	if err != nil {
		t.Fatalf("%v\n%s", err, tb.Encode())
	}
	for k, p := range tb.prices {
		if again.prices[k] != p || again.info[k] != tb.info[k] {
			t.Fatalf("%s: %+v %+v != %+v %+v", k, again.prices[k], again.info[k], p, tb.info[k])
		}
	}
}

func TestCatalogDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.Write([]byte(`{"x": {"models": {}}}`))
			return
		}
		w.Write([]byte(sample))
	}))
	defer srv.Close()
	c := NewCatalog()
	if c.Len() != Builtin().Len() {
		t.Fatal("a new catalog starts with the built-in table")
	}
	if _, err := Download(context.Background(), srv.Client(), srv.URL+"/bad"); err == nil || !strings.Contains(err.Error(), "no prices") {
		t.Fatalf("an empty catalog must be refused, got %v", err)
	}
	tb, err := Download(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c.Set(tb)
	if _, ok := c.Lookup("google", "gemini-x"); !ok || c.Len() != 4 {
		t.Fatal("the downloaded table did not replace the built-in one")
	}

	// Refresh keeps what the current table prices and the download drops.
	ctx, cancel := context.WithCancel(context.Background())
	c = NewCatalog()
	done := make(chan struct{})
	go func() { c.Refresh(ctx, srv.URL, time.Hour); close(done) }()
	for range 500 {
		if _, ok := c.Lookup("google", "gemini-x"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if _, ok := c.Lookup("google", "gemini-x"); !ok {
		t.Fatal("the refresh did not load the download")
	}
	if c.Len() < Builtin().Len() {
		t.Errorf("after a refresh %d models, the built-in table had %d: a refresh must not drop prices", c.Len(), Builtin().Len())
	}
}

// A model the new catalog drops keeps its old price and facts; a model
// both list takes the new price.
func TestKeep(t *testing.T) {
	old, err := Parse([]byte(`{"openai": {"models": {
		"gpt-old": {"cost": {"input": 1, "output": 2}, "limit": {"context": 100, "output": 10}},
		"gpt-both": {"cost": {"input": 1, "output": 2}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := Parse([]byte(`{"openai": {"models": {
		"gpt-both": {"cost": {"input": 3, "output": 4}},
		"gpt-new": {"cost": {"input": 5, "output": 6}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := fresh.Keep(old); n != 1 || fresh.Len() != 3 {
		t.Fatalf("kept %d, now %d models; want 1 and 3", n, fresh.Len())
	}
	if p, ok := fresh.Lookup("openai", "gpt-old"); !ok || p.Input != 1 {
		t.Errorf("gpt-old: %+v %v, want its old price", p, ok)
	}
	if i, ok := fresh.Info("openai", "gpt-old"); !ok || i.Context != 100 {
		t.Errorf("gpt-old info: %+v %v", i, ok)
	}
	if p, _ := fresh.Lookup("openai", "gpt-both"); p.Input != 3 {
		t.Errorf("gpt-both: %+v, want the new price", p)
	}
}

func TestModels(t *testing.T) {
	tb, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tb.Models("anthropic"), ","); got != "claude-haiku-4-5" {
		t.Errorf("anthropic: %q (a model with no price is left out)", got)
	}
	if got := strings.Join(tb.Models("gemini"), ","); got != "gemini-x" {
		t.Errorf("gemini via its alias: %q", got)
	}
	if got := tb.Models("nobody"); len(got) != 0 {
		t.Errorf("unknown provider: %v", got)
	}
}
