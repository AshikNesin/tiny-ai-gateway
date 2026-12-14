# 07. Reliability: retries, the commit point, circuit breakers

*Status: built (`internal/reliability`, `internal/server/run.go`).*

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
- **A `429` is not a breaker event.** It gets a **cooldown**: park the
  provider key until the time in its `Retry-After` header (5 s without one,
  at most 2 minutes). A `401` or `403` (the provider refused our key) gets
  a five-minute one.
- **The cooldown belongs to the key, the breaker to the deployment.** A rate
  limit or a revoked key is a fact about the key, whatever model it was used
  for, so the cooldown is kept per provider key, named `provider#i`
  (`anthropic#0`). A 429 on `sonnet` through `anthropic#0` also parks
  `haiku` on that key and passthrough requests (`/anthropic/...`) that would
  use it. A run of 5xx, by contrast, can be one model's outage, so the
  breaker stays per deployment (`sonnet#0`, the **deployment id**: model name
  and key index).

  Worked example: two keys, `anthropic#0` and `anthropic#1`. `sonnet` gets a
  429 with `Retry-After: 20` on key 0. For 20 seconds every request for
  `sonnet`, `haiku` or `/anthropic/v1/messages` picks key 1; after that key 0
  is back.

### Telling the client not to retry

OpenAI's and Anthropic's SDKs retry every 429 and 5xx by themselves, a few
times with backoff. That is right for "busy, try later" and wasteful for
"this will never work": a spent budget, a revoked gateway key, a model the
key may not use, or a provider disabled because its key cannot be read
(chapter 05). For those the gateway sends the header
**`x-should-retry: false`**, which both SDKs obey over their own rule. The
code is `rejection.final` in `internal/server/call.go` and
`UpstreamError.Final` for a disabled provider (`internal/server/run.go`).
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

- `internal/reliability/reliability.go`: `Health` (breaker per deployment,
  linked to the `KeyHealth` cooldown of its provider key; `KeyID` is set in
  `internal/config/snapshot.go`), `Pick` (weighted random among healthy deployments), `Backoff`
  (full jitter), `Budget` (retry budget, 0.2 tokens per request).
- `internal/server/send.go`: `send`, the one step every attempt shares
  (passthrough, chat, embeddings, the admin page's model test). It makes
  the request, classifies a failure and tells the deployment's health, so
  the breaker sees every caller's failures the same way. Before it existed
  the step was written four times and the copies had begun to differ: only
  passthrough treated a redirect as a client error.
- `internal/server/run.go`: the loop that ties them together: retries within
  a route, fallback to the next route for the classes in `fallback_on`, and
  no retry once a byte has reached the client.
- `internal/schema`: `ErrClass` and `Retryable`, the failure taxonomy.
- `internal/mockllm`: injects each failure on demand (`fail503`, `fail429`,
  `failpct50`, `stall10`, `trunc10`, `err10`).
- The breaker uses a small mutex rather than atomics: its state changes only
  when a request finishes, and a mutex is easier to read correctly.
- Decision: [ADR-0009](../docs/adr/0009-retries-and-breakers.md).

## Try it

Add to `/tmp/lab.yaml` and load it with `config import -replace` (chapter
00), or add the same models and route on the admin page:

```yaml
models:
  - {name: flaky, provider: mock, upstream_model: mock_failpct100}
  - {name: good,  provider: mock, upstream_model: mock_tokens5}
routes:
  pair: {deployments: [{model: flaky}, {model: good}]}
```

1. Send 20 requests to `pair`. All succeed. In the request log, early ones
   have `attempts: 2`; after five failures the breaker opens and the rest
   have `attempts: 1`. `curl localhost:8080/admin/api/config` shows `flaky#0` as
   `open`.
2. Change `flaky` to `mock_tokens5` (healed). After 30 seconds the breaker
   lets one probe through, and traffic returns.
3. Request `mock/mock_err3_tokens10` with streaming: three tokens, then an
   error event in the stream, and `attempts: 1`. The client already had
   bytes, so the gateway could not retry.
4. Press Test on `flaky` in the Models tab six times. Each answer shows the
   provider's 503, but `flaky#0`'s state and error count on the Status tab
   do not change: a test uses a throwaway health, so checking a model never
   pauses it for clients.
5. Send a request to a provider whose key variable is not set (chapter 05,
   "A key that cannot be read") with `curl -i`. The answer is 503 with
   `X-Gateway-Provider` naming it and `x-should-retry: false`, and no
   `Retry-After`: waiting does not help, only a config change does.

## Check yourself

1. Why is a `400` never retried but a `503` is?
2. What problem does jitter solve that backoff alone does not?
3. During a total provider outage with a 20% retry budget, roughly how much
   traffic does the provider receive compared with normal?
4. State the commit point in one sentence. Why can the gateway not retry after
   it?
5. Why is the breaker per deployment and not per provider?
6. Why does a `429` cause a cooldown instead of counting toward the breaker?
7. `send` tells the breaker about a failure, but the caller tells it about a
   success. Why can `send` not report success itself? (Hint: what can still
   go wrong after the headers arrive?)

## Go deeper

Research document, section 10.
