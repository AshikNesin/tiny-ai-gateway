# 0010. In-memory GCRA with reserve-then-settle

- Status: Accepted
- Date: 2026-12-06
- Learn: [08 Rate limiting](../../learn/08-rate-limiting.md)

## Context

Each virtual key needs limits on requests per minute, tokens per minute,
concurrent streams and dollars per month. LLM requests vary in cost by orders
of magnitude, and the true cost is known only when the response ends, but the
decision to admit must be made when it starts.

There is one gateway instance (ADR-0003).

## Decision

1. Use GCRA (generic cell rate algorithm), which is a token bucket expressed
   as a single timestamp per key. State is one `atomic.Int64`; an update is a
   compare-and-swap loop.
2. Token limits use **reserve, then settle**: reserve an estimate at admission
   (prompt bytes / 4 plus `max_tokens`), then refund or charge the difference
   when real usage arrives.
3. Concurrency is an atomic counter per key.
4. Budgets are checked at admission against in-memory monthly totals that are
   loaded from SQLite at startup and persisted by the usage writer.
5. All of it lives in process memory, outside the config snapshot.

## Alternatives considered

- **Fixed window counters.** Trivial, but allow twice the limit across a
  window boundary.
- **Sliding window log.** Exact, but stores every request timestamp.
- **Classic token bucket (tokens + last refill time).** Equivalent behavior,
  two fields to update atomically instead of one.
- **A real tokenizer for the estimate.** More accurate, but costs CPU per
  request and differs per provider. Settling corrects the error right after,
  so accuracy at admission matters little.
- **Redis.** Only needed to share limits across instances.

## Consequences

- Admission costs nanoseconds and no I/O.
- Limits reset on restart (buckets refill within a minute anyway). Budgets do
  not reset.
- A request in flight can overshoot a limit or budget by its own size.
- A crash can lose up to one batch window of spend.

## Revisit when

More than one instance runs, or a key needs a hard budget that may never be
overshot.
