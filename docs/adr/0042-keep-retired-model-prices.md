# 0042. A price refresh never drops a model: retired models keep their last price

- Status: Accepted
- Date: 2026-12-18
- Learn: [09-usage-and-cost.md](../../learn/09-usage-and-cost.md)

## Context

The list prices built into the gateway come from models.dev (ADR-0027).
`make prices` rebuilds `internal/pricing/models.json` from it, and
`-pricing-refresh` downloads it again while the gateway runs. Both used to
replace the whole table.

models.dev removes a model once its provider retires or renames it. The
December 2026 refresh dropped 196 models, among them OpenAI's `gpt-5`,
`gpt-5-mini`, `gpt-5-nano`, `gpt-5-pro`, `o3` and `o3-pro`. Providers keep
serving a model for months after it leaves a catalog, and a gateway's
configuration still names it. Once its price is gone, a request to it has
no price: it is recorded as $0 with `price_source = none`, and a key with a
budget can use it without limit (the startup check even says so). A refresh
meant to make costs more accurate would make them silently wrong.

## Decision

A refreshed table keeps every model the old table priced and the new
download does not list, at its old price and with its old facts.
`Table.Keep(old)` does the merge.

- `cmd/pricegen` keeps what the `models.json` it replaces priced.
- `Catalog.Refresh` keeps what the current table priced, which starts as
  the built-in table, so a running gateway never prices fewer models than
  its binary did.
- A model both list takes the new price. Only missing models are kept.

## Alternatives considered

- **Replace the table, as before.** Simple and always matches models.dev,
  but it turns cost tracking and budgets off for exactly the models people
  are still running in production. That is the failure this decision fixes.
- **Fail the refresh, or warn, when models disappear.** It puts a decision
  on the operator every time, and with ~200 removals per refresh the useful
  answer is always "keep them".
- **Pin only the models the configuration names.** `pricegen` runs at build
  time and does not know any gateway's configuration, and a model can be
  added on the admin page after the build.
- **Copy prices into the configuration.** Already rejected in ADR-0027:
  operators would have to maintain prices by hand.

## Consequences

- No model loses its price because models.dev stopped listing it.
- `models.json` only grows. A kept price is frozen: if a provider changes
  the price of a model models.dev no longer lists, the gateway does not
  learn of it. A configured price (`price:` on the model) still wins.
- To drop a price on purpose, delete it from `models.json` by hand, or
  delete the file before `make prices` to start from models.dev alone.
- A running gateway with `-pricing-refresh` also keeps everything it
  priced; a restart starts again from the built-in table.

## Revisit when

`models.json` grows large enough to matter for the binary size or startup
time, or models.dev starts to mark retired models instead of removing them.
