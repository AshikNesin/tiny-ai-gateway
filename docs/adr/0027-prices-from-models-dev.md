# 0027. Price a request from the provider's reported cost, then config, then models.dev

- Status: Accepted
- Date: 2026-12-12
- Learn: [09 Usage and cost](../../learn/09-usage-and-cost.md)

## Context

Until now a request's cost came only from a price typed into the
configuration. A model with no configured price was recorded at $0. That
covered most real traffic: every `provider/model` name on the unified API
(ADR-0018) and every passthrough call to a model nobody had added. A $0 row
looks like a free request, and a key's monthly budget (ADR-0010) never sees
it, so a budget could be passed without the gateway noticing.

Two better sources exist:

- **The provider's own figure.** OpenRouter puts `cost` (in credits worth $1
  each) next to the token counts in every response. That is the amount
  actually billed. With BYOK (the caller's own provider key) `cost` is only
  OpenRouter's fee, and the provider's charge is in
  `cost_details.upstream_inference_cost`.
- **[models.dev](https://models.dev)**, an open catalog of providers and
  models with list prices per million tokens (input, output, cache read,
  cache write). Its `api.json` is keyed by provider id, then model id: the
  same two names the gateway records.

## Decision

Each request that used tokens is priced from the first source that has an
answer. The source is stored in a new column, `requests.price_source`:

1. `provider`: the cost the provider reported in the response. It is what
   was actually billed, so it is the source of truth whenever it exists.
2. `config`: a price on the configured model (input or output above 0): the
   owner's own figure, for example a self-hosted model or a contract rate.
3. `models.dev`: the list price from the pricing catalog, looked up by
   provider and upstream model. It is a fallback: an estimate for when
   nothing better is known.
4. `none`: no price. The cost stays $0, and the model is listed on the
   Models page under "no price".

The catalog lives in `internal/pricing`:

- **A copy is built into the binary** (`internal/pricing/models.json`, read
  with `go:embed`), trimmed to prices only and written one model per line so
  an update reads as a diff. `make prices` (`cmd/pricegen`) rebuilds it.
  The gateway prices requests offline and from its first second.
- **An optional refresh**, off by default: `-pricing-refresh 24h`
  (`TINY_AIGW_PRICING_REFRESH`) downloads `-pricing-url` (default
  `https://models.dev/api.json`) on start and then at that interval. It runs
  in its own goroutine and swaps an atomic pointer. A request never waits
  for it, a failed download keeps the current table, the body is limited to
  64 MB, and the interval is at least an hour.
- **Lookup** uses the gateway's provider name. `gemini` is mapped to
  models.dev's `google`; any other provider is looked up by its own name, so
  one named `groq` or `deepseek` finds its prices. A `models/` prefix and a
  trailing date (`-20251001`) are tried away if the exact name is missing.

## Alternatives considered

- **Download at startup, no built-in copy.** The gateway's cost tracking
  would depend on a third-party site being up when it starts, and a machine
  without internet access would record $0 again.
- **Refresh on by default.** Makes an outbound call nobody asked for and
  changes prices under the operator without a visible change. The built-in
  copy is updated with each release; operators who want newer prices turn
  the refresh on.
- **Configured price above the provider's cost.** A configured price is a
  deliberate statement by the owner, but it is typed in by hand and goes
  stale when the provider changes prices. The provider's figure is the
  amount on the invoice, so the owner chose it as the source of truth
  (2026-12-12). A configured price still beats models.dev.
- **Copy models.dev prices into the configuration.** Every model would show
  up as "configured", hiding which prices the owner actually chose, and
  every price change would be a config change.
- **A third-party Go client for models.dev.** The format is plain JSON and
  the reader is 40 lines (ADR-0013).

## Consequences

- Most traffic gets a cost and counts against budgets without any setup.
- A models.dev price is a list price. It ignores long-context tiers (Gemini
  and others charge more above 200k input tokens), batch discounts and
  negotiated rates, so for those requests the cost is an estimate. The
  stored `price_source` says so.
- The binary grows by about 1 MB for the price list, and the gateway keeps
  about 10,000 prices in memory.
- A provider whose gateway name differs from its models.dev id (other than
  `gemini`) is not found; give it a configured price.
- `price_source` is empty for rows written before this change and for
  requests that used no tokens.

## Revisit when

- Long-context or other tiered pricing makes the estimates visibly wrong
  for real traffic.
- More providers report their own cost; each needs a line in the parser.
- Operators need a provider name to point at a different models.dev id.


## Later note (2026-12-26, ADR-0054)

ADR-0054 adds a fifth price source, `plan`, for worker-backed agent models
that run on the owner's subscription plan rather than a metered API key:
`price_source = "plan"`, `cost_usd = 0`. The admin unpriced warning treats
`plan` as priced.
