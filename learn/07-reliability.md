# 07. Reliability: retries, the commit point, circuit breakers

*Status: planned. Built in M7 (`internal/reliability`, `internal/router`).*

## The problem

Providers fail a lot, and in different ways: a connection is refused, a `429`
says slow down, a `503` or Anthropic's `529` says overloaded, the first token
takes a minute, a stream stops halfway. A gateway can hide much of this from
clients. Done carelessly, it makes outages worse and bills you twice.

## The idea

### Words first

- A **deployment** is one concrete place to send a request: a provider, a
  model, and a key.
- A **route** is the name a client asks for, such as `smart`. It maps to one
  or more deployments.
- A **retry** sends the same request again, to the same or another deployment
  of the same route.
- A **fallback** gives up on the route and tries a different route.

### Which failures are worth retrying?

Ask one question of each failure: *would the same request succeed if tried
again or elsewhere?*

| Failure | Retry? | Reasoning |
| --- | --- | --- |
| Could not connect | Yes, elsewhere | The provider never received it. Free to retry. |
| No response headers in time | Yes, with care | The provider may be working on it and may bill it. |
| `429` | Yes, on another key or deployment | Limits are per key. Another key may have room. |
| `500`, `502`, `503`, `529` | Yes | The provider's own transient trouble. |
| `400`, `404`, `422` | **No** | The request itself is wrong. It will fail everywhere. |
| `401`, `403` | No | The key is broken. Stop using that key and say so loudly. |

### Backoff and jitter

If a provider is struggling and every client retries immediately, the provider
gets hit by a wave of retries exactly when it is weakest. So wait between
attempts, longer each time: **exponential backoff**. And add randomness,
**jitter**, so that a thousand clients that failed together do not retry
together:

```
delay = random between 0 and min(cap, base x 2^attempt)
base 200 ms: attempt 0 -> up to 200 ms, 1 -> up to 400 ms, 2 -> up to 800 ms
```

### The retry budget

Even with backoff, if every request may retry twice, an outage triples the
traffic sent to the failing provider. A **retry budget** caps retries as a
share of normal traffic: for example, at most 20% extra. Picture a bucket:
every ordinary request drops in 0.2 of a token; every retry takes out one.
When the bucket is empty, failures are returned instead of retried. In normal
times nobody notices. In an outage it stops the pile-on.

### The commit point

This is the idea that is special to streaming.

HTTP sends the status code first, then the body. Once the gateway has written
the first byte of a response to the client, it has **committed**: the client
has `200 OK` and perhaps the first words of an answer.

If the provider fails after that, the gateway cannot retry. A second attempt
would produce a second answer with different words. The client would see half
of one answer glued to another.

So:

- **Before the first byte**: retry and fall back freely. The client sees
  nothing but a slightly longer wait.
- **After the first byte**: a failure is reported inside the stream as an
  error event (chapter 03).

The gateway widens the safe window slightly by waiting for the provider's
status and first event before sending anything to the client.

### Circuit breakers

A deployment that is down fails slowly: each request waits for a timeout. A
**circuit breaker** notices repeated failure and stops sending traffic there
for a while, so requests fail fast (and move to another deployment) and the
deployment gets room to recover.

Three states:

```
            too many failures                cooldown over
  CLOSED ───────────────────────▶ OPEN ───────────────────────▶ HALF-OPEN
 (normal)                    (send nothing)                  (send one probe)
    ▲                              ▲                               │
    │         probe succeeds       │        probe fails            │
    └──────────────────────────────┴───────────────────────────────┘
```

- **Closed**: traffic flows. Failures are counted over a sliding window.
- **Open**: when at least half of at least 20 recent requests failed, stop.
  Wait 30 seconds.
- **Half-open**: let one request through. If it works, close. If not, open
  again and wait longer.

Details that matter:

- **One breaker per deployment**, not per provider. One exhausted key should
  not block a healthy key on the same provider.
- **Only count failures that say the deployment is unhealthy**: 5xx, 529,
  timeouts, connect errors. A `400` is the client's mistake.
- **A `429` is not a breaker event.** It gets a **cooldown**: park that
  deployment until the time in its `Retry-After` header.
- **The minimum request count** (20) stops one failure out of one request
  from reading as "100% failing".

### Retrying costs money

If a request reached the provider and then timed out, the provider may have
done the work. Retrying means possibly paying twice for one answer. That is
acceptable for transient failures, but it must be visible: every attempt is
logged with its outcome and counted in cost.

### Putting it together

```
for each attempt (up to max_attempts, while the retry budget allows):
    candidates = route's deployments, minus open breakers, minus cooldowns
    if none: move to the fallback route, or return 503
    pick one (weighted random)
    send
    if success: commit and stream
    if retryable failure: record it on the breaker, back off, continue
    if non-retryable failure: return it
```

## In this codebase

- `internal/reliability`: backoff, retry budget, breaker, cooldowns.
- `internal/router`: candidate selection and the fallback chain.
- `cmd/mockllm`: can inject each failure on demand, for chaos tests.
- Decision: [ADR-0009](../docs/adr/0009-retries-and-breakers.md).

## Try it

After M7, with `mockllm` set to fail 100% on one deployment of a
two-deployment route:

1. Send 100 requests. All should succeed. The log should show the first few
   with `attempts: 2`, then `attempts: 1` once the breaker opens.
2. Heal the mock. Within the cooldown, traffic should return to it.
3. Set the mock to fail *after* sending three chunks. The client should get an
   in-stream error, and `attempts` should be 1.

## Check yourself

1. Why is a `400` never retried but a `503` is?
2. What problem does jitter solve that backoff alone does not?
3. During a total provider outage with a 20% retry budget, roughly how much
   traffic does the provider receive compared with normal?
4. State the commit point in one sentence. Why can the gateway not retry after
   it?
5. Why is the breaker per deployment and not per provider?
6. Why does a `429` cause a cooldown instead of counting toward the breaker?

## Go deeper

Research document, section 10.
