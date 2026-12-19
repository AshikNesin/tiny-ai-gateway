package gateway

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
)

// TestPriceSources sends one request per price source and checks the
// cost and source recorded for each (ADR-0027).
func TestPriceSources(t *testing.T) {
	g := newGateway(t)
	// A stand-in for models.dev: it prices one mock model on provider oai.
	tb, err := pricing.Parse([]byte(`{"oai":{"models":{"mock_tokens7":{"cost":{"input":1,"output":1000}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	g.s.prices.Set(tb)
	// A configured price on a model whose provider also reports a cost.
	if code, out := g.adminCall(t, "PUT", "/api/config/models/paid", `{"version":1,"model":{"provider":"oai",
		"upstream_model":"mock_tokens5_cost900","price":{"input_per_mtok":1,"output_per_mtok":2}}}`); code != 200 {
		t.Fatalf("add model: %d %v", code, out)
	}

	cases := []struct {
		model, source string
		cost          func(in, out int) float64
	}{
		// The provider's reported cost wins over a configured price.
		{"paid", PriceProvider, func(int, int) float64 { return 0.0009 }},
		// "fast" has a configured price (1 in, 2 out per million).
		{"fast", PriceConfig, func(in, out int) float64 { return (float64(in)*1 + float64(out)*2) / 1e6 }},
		// The provider reports $0.0015; nothing is configured.
		{"oai/mock_tokens6_cost1500", PriceProvider, func(int, int) float64 { return 0.0015 }},
		// Only the catalog knows this one.
		{"oai/mock_tokens7", PriceModelsDev, func(in, out int) float64 { return (float64(in)*1 + float64(out)*1000) / 1e6 }},
		// Nobody knows this one: $0, and it shows up as unpriced.
		{"oai/mock_tokens8", PriceNone, func(int, int) float64 { return 0 }},
	}
	for _, c := range cases {
		for _, stream := range []bool{false, true} {
			if r := g.post(t, "/v1/chat/completions", g.key, chatBody(c.model, stream)); r.StatusCode != 200 {
				t.Fatalf("%s: %d", c.model, r.StatusCode)
			}
			row := g.lastRow(t)
			want := c.cost(row.InputTokens, row.OutputTokens)
			if row.PriceSource != c.source || math.Abs(row.CostUSD-want) > 1e-12 || row.OutputTokens == 0 {
				t.Errorf("%s stream=%t: source %q cost %v, want %q %v", c.model, stream, row.PriceSource, row.CostUSD, c.source, want)
			}
			g.db.Exec(`DELETE FROM requests`) // so lastRow sees the next one
		}
	}

	// Passthrough reads the reported cost from the untouched response.
	g.post(t, "/openai/v1/chat/completions", g.key, chatBody("mock_tokens2_cost700", false))
	if row := g.lastRow(t); row.PriceSource != PriceProvider || row.CostUSD != 0.0007 {
		t.Errorf("passthrough: %q %v", row.PriceSource, row.CostUSD)
	}

	// Only the model nobody prices is listed as unpriced.
	g.post(t, "/v1/chat/completions", g.key, chatBody("oai/mock_tokens8", false))
	g.post(t, "/v1/chat/completions", g.key, chatBody("oai/mock_tokens7", false))
	g.rows(t, 3)
	_, f := g.adminCall(t, "GET", "/api/config/all", "")
	un, _ := json.Marshal(f["unpriced"])
	if !strings.Contains(string(un), `"mock_tokens8"`) || strings.Contains(string(un), "mock_tokens7") || strings.Contains(string(un), "cost700") {
		t.Fatalf("unpriced: %s", un)
	}
}
