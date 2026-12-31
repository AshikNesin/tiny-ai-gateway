# 11. Performance and memory

*Status: built; first measurements recorded below.*

## The problem

"Small and fast" is a claim. Without a way to measure it, it is a hope. And
the things that make a gateway slow or large are not the ones intuition
suggests.

## The idea

### Where the time goes

A request through the gateway spends its time like this:

```
client ──▶ gateway ──▶ provider thinks (500 ms to 60 s) ──▶ gateway ──▶ client
            ~0.1 ms                                          ~0.1 ms
```

The gateway's own work is parsing some JSON, hashing a key, a few map lookups
and copying bytes. That is microseconds. The provider is thousands of times
slower. So **average latency is not the problem**. These are:

- **Tail latency**: the rare slow case. A garbage-collection pause, a lock
  everyone waits on, a blocked log write.
- **Time to first token**: any buffering here is felt directly by the user.
- **Memory under concurrency.**

### Where the memory goes

A web server handling short requests has few in flight at once. An LLM gateway
is different: one stream lasts 30 seconds, so at 50 requests per second there
are 1,500 streams open *simultaneously*. Memory follows this formula:

```
memory = idle + (cost per stream x concurrent streams) + request bodies in flight + caches
```

**Concurrency, not request rate, drives memory.**

A rough budget for one stream in Go (an estimate to verify with the harness):

| Item | Size |
| --- | --- |
| Goroutine stacks (server side, client side) | 4 to 16 KB |
| `net/http` read and write buffers | about 8 KB |
| Transport and TLS buffers | 4 to 32 KB, shared across streams on HTTP/2 |
| SSE parse and encode buffers | 8 KB, pooled |
| Per-request structs | 2 to 10 KB |
| **Total, excluding the body** | **about 30 to 60 KB** |

A thousand streams at 60 KB is 60 MB. That fits the target.

Now the term that does not: **the request body**. A vision request with a
base64 image can be 20 MB. One of those outweighs 300 idle streams. So:

- Keep the body only while a retry is still possible (until the commit point,
  chapter 07), then release it.
- In passthrough without retries, stream the body through and never hold it.
- Cap body size per key, and cap total in-flight body bytes for the process.

### The garbage collector

Go frees memory with a **garbage collector** (GC): periodically it finds
objects nothing points to and reclaims them. Two consequences:

- **Headroom.** By default the heap may grow to about twice the live data
  before a collection. `GOMEMLIMIT` sets a soft ceiling so the GC works harder
  as the process approaches its container's limit, instead of being killed.
- **Scanning cost.** The GC must follow every pointer in live memory. A large,
  long-lived structure full of pointers (a big in-memory cache of structs) is
  rescanned on every cycle. Discord famously hit latency spikes this way. The
  rule for us: keep the long-lived heap small. Per-request garbage is cheap;
  big pointer-heavy caches are not.

### Allocating less

Each allocation is work for the GC later. Three techniques, applied only where
a profile shows they matter:

- **Buffer pools** (`sync.Pool`): reuse read and write buffers instead of
  allocating new ones per request. Never return a huge buffer to a pool, or it
  stays alive forever.
- **Borrowed slices**: pass a slice of an existing buffer instead of copying
  into a new string (chapter 04).
- **Lazy JSON**: do not decode what you do not read. Passthrough needs two
  fields out of a body that may be megabytes.

### Connection reuse

A new TLS connection costs round trips and CPU. Reusing connections
(chapter 01) often matters more than any code optimisation. Cloudflare's
well-known proxy rewrite got most of its gains from better connection reuse.

One socket option can cost more than all your code: with Nagle's algorithm
left on, small writes can be delayed by about 40 ms. Go turns it off by
default (`TCP_NODELAY`), but the lesson is to test latency at low concurrency
too, where such stalls show.

### Measuring honestly

**Use a mock provider.** Real providers are slow, variable and cost money;
their noise would bury the gateway's microseconds. `mockllm` answers with
whatever timing you configure.

**Measure the difference.** Run the same load straight at the mock, then
through the gateway. Overhead is the difference at each percentile.

**Send at a fixed rate.** Many load tools send the next request only when the
previous one returns. If the server stalls for a second, such a tool simply
sends fewer requests during that second, and the stall barely appears in the
results. This is called **coordinated omission**. A tool that sends at a fixed
rate regardless (`oha`, `vegeta`) records the stall properly.

**Measure memory as a slope.** Record resident memory (RSS) at 100, 1,000 and
5,000 concurrent streams. The slope of that line is the true cost per stream.

**Profile before optimising.** `net/http/pprof` shows where CPU time and
allocations actually go. Expect TLS, JSON and system calls at the top. If your
own code is at the top, something is wrong.

**Turn budgets into tests.** `testing.AllocsPerRun` can assert "at most 2
allocations per streamed text event". Then a regression fails CI instead of
appearing in production.

### The targets

| Metric | Target |
| --- | --- |
| Idle RSS | 20 MB or less |
| Per stream, excluding body | 64 KB or less |
| RSS at 1,000 streams | 150 MB or less |
| Added latency p50 / p99 | 0.3 ms / 2 ms |
| Added TTFT p99 | 1 ms or less |

These are goals. They become facts only when `learn/journal.md` records a
measurement.

## In this codebase

- `internal/mockllm` and `cmd/loadgen`: the harness. loadgen is open-loop:
  it sends at a fixed rate whether or not earlier requests have finished.
- `internal/llm/client.go`: pool settings.
- `internal/llm/openai_response.go`: the chunk encoder appends into one reused
  buffer (`BenchmarkEncodeText`: about 45 ns and zero allocations per chunk).
- No `sync.Pool` yet: measurements did not show a need for it.
- First numbers, 2026-12-06, 4 vCPU container, 500 requests per second of
  50-token streams against the mock:

  | | p50 time to first byte | p99 total | RSS |
  | --- | --- | --- | --- |
  | Direct to mock | 0.22 ms | 1.28 ms | |
  | Through the gateway, unified | 0.53 ms | 1.65 ms | 28 MB |
  | Through the gateway, passthrough | 0.55 ms | 2.09 ms | |

  So the gateway adds about 0.3 ms per request.
- Decision: [ADR-0002](../docs/adr/0002-go-and-net-http.md).

## Try it

With the lab running:

```bash
./bin/loadgen -url http://127.0.0.1:9999 -model mock_tokens50 -rate 500 -duration 10s   # baseline
./bin/loadgen -model mock/mock_tokens50 -rate 500 -duration 10s                           # through the gateway
ps -o rss= -C tiny-ai-gateway                                                               # memory, in KB
```

Subtract the first from the second. Then raise `-rate` until p99 bends, and
take a CPU profile while it does:
`go tool pprof http://localhost:8080/backstage/debug/pprof/profile?seconds=10`.

## Check yourself

1. Why does concurrency, not request rate, determine memory?
2. At 20 requests per second with 45-second streams, how many streams are open
   at once?
3. Why is one 20 MB image request a bigger memory problem than 300 text
   streams?
4. What does `GOMEMLIMIT` do, and what kind of heap makes the GC expensive?
5. What is coordinated omission, and how do you avoid it?
6. Why measure against a mock?

## Go deeper

Research document, sections 3, 9 and 20.
