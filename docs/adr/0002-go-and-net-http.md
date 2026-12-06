# 0002. Go with standard-library net/http

- Status: Accepted
- Date: 2026-12-06
- Learn: [01 HTTP and proxies](../../learn/01-http-and-proxies.md), [11 Performance and memory](../../learn/11-performance-and-memory.md)

## Context

A gateway spends almost all its time waiting on the network. It does small
bursts of CPU work per request (TLS, JSON, SSE framing) and holds many
long-lived streams. It needs predictable tail latency and low memory per
connection. The owner also wants to understand every line, and already runs a
Go service (release-hub).

A provider call takes hundreds of milliseconds to tens of seconds. Gateway
overhead of well under a millisecond is invisible behind that.

## Decision

Write the gateway in Go, using the standard library's `net/http` for both the
server and the upstream client. No web framework.

## Alternatives considered

- **Rust (Tokio, hyper, axum).** No garbage collector and the lowest possible
  memory floor. Rejected because the gain is microseconds behind
  multi-second provider calls, while async Rust (pinning, lifetimes across
  `.await`, stream adapters) would put the language in front of the gateway
  concepts the owner wants to learn. The one reproducible third-party-run
  benchmark in the research shows a Go gateway at 76 MB peak and two Go
  gateways differing by 5x in memory: design matters more than language.
- **fasthttp.** Fewer allocations, but no HTTP/2 and awkward handling of large
  streamed bodies. Its own README recommends `net/http` for most uses.
  Streaming and HTTP/2 upstreams are core here.
- **A router or framework (chi, gin, echo).** `http.ServeMux` has supported
  method and path patterns since Go 1.22. A framework adds a dependency and
  hides the mechanics.

## Consequences

- One static binary, cross-compiled, small image.
- The garbage collector exists and must be respected: no large, long-lived,
  pointer-heavy heap; `GOMEMLIMIT` set in production.
- Allocation hot spots are removed where profiles show them, not up front.

## Revisit when

After the M11 performance pass, the memory or tail-latency targets cannot be
met and profiles blame the runtime rather than our code.
