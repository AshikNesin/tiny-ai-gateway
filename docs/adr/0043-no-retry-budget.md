# 0043. No retry budget; a deployment pauses after five failures in a row

- Status: Accepted (supersedes decision 4 of 0009 and amends decision 5)
- Date: 2026-12-19
- Learn: [07 Reliability](../../learn/07-reliability.md)

## Context

ADR-0009 gave the gateway three mechanisms against failing providers: a
circuit breaker per deployment (planned as "50% failures over at least 20
requests", built as "5 failures in a row" with a half-open probe), a
cooldown per provider key for 429s and refused keys, and a retry budget
(retries at most 20% of recent requests, a token bucket). They lived in
`internal/reliability` with a registry that pruned idle entries.

The retry budget protects a provider from a retry storm caused by many
clients retrying together. Here retries per request are already capped by
the route's `max_attempts` (default 3), happen only before the first byte,
and there are few clients. The budget added a third state to explain on the
admin page and in tests, and never limited anything in practice.

The rewrite also considered keeping health per provider key only (one record
for every model on a key). That was rejected: a run of 5xx is often one
model's problem (one model overloaded while others answer), and a route's
fallback to another model on the same key would then be paused with it.

## Decision

- **No retry budget.** Retries are bounded per request by `max_attempts` and
  the commit point (ADR-0009, decisions 1 to 3 and 7 stand).
- **Failures pause the deployment** (model × provider key, `sonnet#0`): five
  5xx, timeout, connect or truncated failures in a row pause it for 30
  seconds. While failures go on after the pause, each one pauses it again at
  once, twice as long, up to 5 minutes. A success clears the count. This is
  the half-open probe of ADR-0009 without a separate state.
- **Rate limits and refused keys pause the provider key** (`anthropic#0`), as
  before: a 429 for its `Retry-After` (5 seconds without one, at most 2
  minutes), a 401 or 403 for 5 minutes. Every model on the key, and
  passthrough, waits.
- Both kinds of record are one small type in `internal/gateway/health.go`;
  an attempt reports to its deployment's record and its key's.

`retry_budget_ratio` is still read from old config files and ignored.

## Alternatives considered

- **Keep the retry budget.** Correct, but it never bound in this deployment
  and cost a mechanism to read and explain.
- **Health per provider key only.** One record fewer, but a model's outage
  would pause every model on the key, same-provider fallbacks included.
- **A failure rate over a window (ADR-0009 as planned).** More precise; five
  in a row is simpler and enough for one operator.

## Consequences

- A retry storm is bounded per request, not globally.
- The Status page lists deployments and provider keys in one table.
- Records for models that were removed stay until restart (a few bytes
  each, bounded by the config's history).

## Revisit when

The gateway serves enough clients that retries could multiply load on a
provider, or a provider's failures are not caught by "five in a row".
