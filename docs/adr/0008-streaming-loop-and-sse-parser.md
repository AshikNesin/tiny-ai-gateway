# 0008. Hand-written SSE parser and a single-loop stream

- Status: Accepted
- Date: 2026-12-06
- Learn: [03 Streaming and SSE](../../learn/03-streaming-and-sse.md)

## Context

Streaming is the user experience of an LLM. The gateway must pass tokens on as
they arrive, hold little memory per stream, slow down when the client is slow,
and stop paying the provider when the client leaves.

Provider streams use Server-Sent Events (SSE): UTF-8 lines over a long HTTP
response. TCP delivers arbitrary byte chunks, so a parser must carry state
between reads. The bytes are untrusted input.

## Decision

1. Write our own incremental SSE reader in `internal/sse` (about 100 lines).
   It handles `\n`, `\r\n` and lone `\r`, comment lines, multi-line `data`,
   returns slices into its own buffer, and enforces a maximum line length.
2. Each stream is one loop in the handler's goroutine: read one upstream
   frame, translate, write, flush. No goroutine-and-channel pipeline between
   reader and writer.
3. Fuzz the parser. The key property: splitting the same input at any byte
   positions yields the same events.

## Alternatives considered

- **`bufio.Scanner`.** Close, but it does not treat a lone `\r` as a line end
  by default, its token limit fails awkwardly, and we would still write the
  field logic. Owning 100 lines is cheaper than working around it.
- **A third-party SSE library.** Most are clients built for browsers'
  semantics (reconnects, last-event-id) and allocate a string per event. This
  parser is also the most security-sensitive code we have; it should be code
  the owner has read.
- **Reader goroutine feeding a channel to a writer goroutine.** Tempting for
  timers, but an unbounded channel breaks backpressure: a slow client makes
  memory grow without limit. If a split is ever needed, the channel has
  capacity 1.
- **`httputil.ReverseProxy` for everything.** Good for passthrough (and used
  as a reference there), but it cannot translate events.

## Consequences

- Backpressure comes for free: a blocked `Write` stops the loop reading
  upstream, and TCP slows the provider.
- Memory per stream is one read buffer and one encode buffer.
- The idle timeout cannot be a blocking read with a deadline on the response
  body directly; it is a timer that cancels the request context.
- We own a parser and its test corpus.

## Revisit when

A provider needs a framing that is not SSE (Bedrock's binary event-stream).
That gets its own decoder behind the same `StreamDecoder` interface.
