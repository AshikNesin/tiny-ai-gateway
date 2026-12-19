# 08. Rate limiting: token buckets, GCRA, reserve-then-settle

*Status: built (`internal/gateway`).*

## The problem

A buggy loop in one app can send a thousand requests a minute. A leaked key
can run up a bill overnight. Each key needs limits. But LLM requests are
awkward to limit: one costs 50 tokens and the next costs 50,000, and you only
learn the real cost when the answer ends, long after you had to decide whether
to let it start.

## The idea

### Four different limits

| Limit | Unit | Protects |
| --- | --- | --- |
| Requests per minute (RPM) | requests | Against floods |
| Tokens per minute (TPM) | tokens | Your provider quota, shared by all your apps |
| Concurrency | open streams | Memory |
| Budget | dollars per month | Your bill |

Concurrency is a counter: add one at the start, subtract one at the end,
refuse above the cap. The budget is a running total compared with a cap. The
interesting ones are RPM and TPM.

### Attempt 1: fixed window

Count requests in the current minute; reset at :00. Limit 60.

The flaw: 60 requests at 11:59:59 and 60 more at 12:00:00 are both allowed.
That is 120 in two seconds, twice the limit.

### Attempt 2: token bucket

Imagine a bucket that holds up to `B` tokens. Tokens drip in at a steady rate
`r`. Each request takes tokens out. If there are not enough, the request is
refused.

- A full bucket allows a **burst** of up to `B`.
- Over time the average cannot exceed `r`.
- A request can take **any number** of tokens, which is exactly what LLM
  traffic needs: a request costs its token count.

No window edges, no double burst.

### GCRA: the same bucket as one number

A token bucket stores two things: how many tokens, and when it was last
topped up. **GCRA** (generic cell rate algorithm) stores one: a timestamp
called the **theoretical arrival time** (TAT). Think of TAT as "the moment
this key's debt is fully paid off".

Definitions, for a limit of `L` units per period `P` with burst `B`:

- `T = P / L`: the time one unit "costs". For 60 per minute, `T` = 1 second.
- `window = B x T`: how far into the future the debt may reach.

To admit a request of cost `n` at time `now`:

```
tat     = max(stored_tat, now)     // if the debt is already paid, start from now
new_tat = tat + n x T              // this request adds n x T of debt
if new_tat - now > window:  refuse; retry after (new_tat - window - now)
else:                       store new_tat; allow
```

### A worked example

Limit: 60 requests per minute, burst 10. So `T` = 1 s and `window` = 10 s.
Stored TAT starts at 0.

| Time | Request | tat | new_tat | new_tat - now | Result |
| --- | --- | --- | --- | --- | --- |
| 100.0 | 1st | 100.0 | 101.0 | 1.0 | allow |
| 100.0 | 2nd | 101.0 | 102.0 | 2.0 | allow |
| ... | ... | | | | |
| 100.0 | 10th | 109.0 | 110.0 | 10.0 | allow (exactly at the window) |
| 100.0 | 11th | 110.0 | 111.0 | 11.0 | **refuse**, retry after 1.0 s |
| 101.0 | 12th | 110.0 | 111.0 | 10.0 | allow (one second of debt was paid off) |
| 200.0 | later | 200.0 | 201.0 | 1.0 | allow (old debt long gone) |

Ten at once (the burst), then one per second (the rate). And the "retry after"
value falls straight out of the arithmetic, ready for the `Retry-After`
header.

### Why one number matters

One number fits in an `atomic.Int64`. Updating it is a **compare-and-swap**
loop: read the old value, compute the new one, and store it only if nobody
changed it meanwhile; otherwise try again. No mutex. Thousands of requests on
different goroutines never wait for each other.

### Reserve, then settle

Now the awkward part. For TPM, the cost `n` is the request's token count,
which you do not know yet. So:

1. **Estimate.** Input tokens are roughly prompt bytes divided by 4 (a rule of
   thumb for English; wrong for code, other scripts and images). Output is at
   most `max_tokens`.
2. **Reserve** the estimate with the algorithm above. If it does not fit,
   refuse with 429.
3. **Settle** when the real usage arrives. If the request used less, give the
   difference back (move TAT earlier). If more, charge the extra (move TAT
   later, even past the window, so the next request waits).

Example: estimate 4,500 tokens (500 input + 4,000 `max_tokens`). Actual usage:
500 + 300 = 800. Settle refunds 3,700. The bucket is as if the request had
cost 800 all along.

Because settling corrects the error within seconds, a rough estimate is good
enough. That is why the gateway does not run a real tokenizer on every
request.

### What is not exact

- Several requests admitted at once can each be within the limit and together
  overshoot it until they settle.
- A request that is already running can pass a budget by its own cost.
- Bucket state is in memory. A restart forgets it; within a minute it would
  have refilled anyway. Monthly spend is *not* forgotten: it is reloaded from
  SQLite.

For one operator, these are fine. They are written down in
[ADR-0010](../docs/adr/0010-rate-limiting.md) so nobody is surprised.

## In this codebase

- `internal/gateway/limits.go`: `gcra` (one atomic number per bucket, updated
  with compare-and-swap), `meter` (requests, tokens, in-flight count and
  spend per caller: a key, or the Tailnet caller), `estimateTokens`.
- `internal/gateway/call.go`, `admit`: the order of checks (budget,
  concurrency, requests, tokens) and undoing earlier steps when a later one
  refuses. `finish` settles the token reservation with the real count.
- A simplification: the burst `B` is always the whole per-minute limit, so a
  key may spend its minute at once and then refills smoothly. One less knob;
  revisit if a client needs smoother pacing.
- Buckets live in a registry keyed by key id, outside the config snapshot
  (chapter 05).
- Decision: [ADR-0010](../docs/adr/0010-rate-limiting.md).

## Try it

Work the table by hand for a limit of 120 per minute with burst 5. What is
`T`? What is `window`? Send 6 requests at t = 0: which is refused, and what is
its retry-after? Then read `TestGCRA` in `internal/gateway/limits_test.go` and
add a case with your numbers (remember the code's burst is the full limit).

With the lab: create a key with `-rpm 3` and send five quick requests. The
fourth gets `429` with a `Retry-After` header.

## Check yourself

1. What is wrong with a fixed window?
2. In a token bucket, what do the bucket size and the drip rate each control?
3. What does TAT represent, in plain words?
4. Why does the algorithm take `max(stored_tat, now)` first?
5. Why reserve an estimate instead of charging the real cost at the end?
6. Why is a rough bytes-divided-by-4 estimate acceptable?

## Go deeper

Research document, section 11.
