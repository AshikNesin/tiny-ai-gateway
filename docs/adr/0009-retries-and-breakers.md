# 0009. Retries only before the commit point; breakers per deployment

- Status: Accepted; decision 4 superseded and decision 5 amended by 0043
- Date: 2026-12-06
- Learn: [07 Reliability](../../learn/07-reliability.md)

## Context

Providers fail often and in different ways: connection errors, 429 rate
limits, 5xx errors, Anthropic's 529 overload, slow first tokens, stalled
streams. A gateway can hide many of these. It can also make things worse:
retries multiply load during an outage, and retrying after the client has seen
part of an answer would duplicate or contradict it.

## Decision

1. **Commit point.** A request may be retried or fall back only until the
   first response byte is written to the client. After that, a failure becomes
   an in-stream error event.
2. **What is retried.** Connect errors, header timeouts, 429 (on another key
   or deployment), 500, 502, 503, 529. Never 400, 404, 422, 401 or 403.
3. **Backoff.** Exponential with full jitter, capped.
4. **Retry budget.** Retries may be at most 20% of recent requests, plus a
   small floor.
5. **Circuit breaker.** One per deployment (provider + model + key). Opens at
   50% failures over at least 20 requests in 30 seconds; half-opens after a
   cooldown that doubles on repeated failure. Counts only 5xx, 529, timeouts
   and connect errors.
6. **Cooldown.** A 429 parks that deployment until `Retry-After`, separately
   from the breaker.
7. **Fallback.** When a route has no usable deployment, move to its fallback
   route.

## Alternatives considered

- **Retry mid-stream by re-sending the request.** The client would see two
  partial answers. Rejected outright.
- **Hold the first event before sending headers, to widen the retry window.**
  Adopted in a limited form: the gateway waits for the upstream status and
  first event before committing, which costs almost no TTFT.
- **Breaker per provider.** One bad key or one overloaded model would take out
  a whole provider.
- **No retry budget.** A provider outage would turn every request into several.
- **Active health probes.** Probes that generate tokens cost money. Passive
  health from real traffic is free and accurate. A cheap probe is used only as
  the half-open check.

## Consequences

- Clients see fewer transient errors.
- A retried request may be billed twice by the provider. Every attempt is
  logged and costed so this is visible.
- Passthrough routes get retries on the same provider but no cross-provider
  fallback.

## Revisit when

Real traffic shows the thresholds are wrong. They are configuration, not code.
