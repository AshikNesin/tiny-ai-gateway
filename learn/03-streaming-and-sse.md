# 03. Streaming and SSE

*Status: built (`internal/sse`, `internal/upstream`, `internal/edge`).*

## The problem

A model writes its answer a few tokens at a time over many seconds. If the
user had to wait for the whole answer, every chat would feel broken. So
providers send tokens as they are produced, and the gateway must pass each one
on at once. A gateway that collects the answer and then sends it has destroyed
the product.

## The idea

### SSE is just lines of text

Server-Sent Events (SSE) is a text format sent over an ordinary HTTP response
that stays open. The response has `Content-Type: text/event-stream`. The rules:

- The stream is made of **lines**. A line ends with `\n`, `\r\n` or `\r`.
- `field: value` sets a field. The fields are `data`, `event`, `id`, `retry`.
- A line starting with `:` is a **comment**. Servers send comments as
  keep-alive pings.
- A **blank line ends the event**.

Anthropic sends this for one token:

```
event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}

```

OpenAI sends this, and ends the whole stream with a special last line:

```
data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"Hel"}}]}

data: [DONE]

```

### TCP gives you bytes, not events

This is the fact that shapes the parser. When you call `Read` on the response
body, you get whatever bytes have arrived. That might be:

```
read 1:  event: content_block_delta\ndata: {"type":"content_bl
read 2:  ock_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}\n\nevent: co
```

Half an event, then the rest plus the start of the next. A read can even end
in the middle of a multi-byte UTF-8 character. So the parser must be
**incremental**: it keeps the unfinished tail and joins it to the next read.

The parser, in words:

1. Read bytes into a buffer.
2. Find complete lines. For each: a blank line means "emit the event"; a line
   starting with `:` is a comment; otherwise split at the first colon and
   store the field.
3. Keep any incomplete last line at the front of the buffer.
4. If a line grows past a cap (1 MB), fail the stream. Without the cap, a
   provider that never sends a newline could make memory grow forever.

### Flushing

Go's `ResponseWriter` buffers writes. For a stream, call
`http.NewResponseController(w).Flush()` after every event. Without it, tokens
reach the user in clumps of 4 KB.

Proxies in front of the gateway buffer too. The header `X-Accel-Buffering: no`
tells NGINX not to.

### Backpressure

What if the client reads slowly? There are two designs.

**One loop** (ours):

```go
for {
    ev, err := decoder.Next()   // read from provider
    if err != nil { break }
    out := encode(ev)           // translate
    if _, err := w.Write(out); err != nil { break }  // write to client
    flush()
}
```

If the client is slow, `Write` blocks when the kernel's send buffer is full.
While blocked, the loop is not reading from the provider. The provider's data
piles up in the kernel's receive buffer, TCP tells the provider to slow down,
and it does. Memory in the gateway stays at one buffer. This is
**backpressure**: slowness travels backwards to the source.

**Two goroutines and a channel** (the trap): one goroutine reads the provider
into a channel, another writes to the client. If the channel is unbounded, a
slow client makes it grow without limit. The gateway absorbs the whole answer
in memory, for every slow client at once.

### Cancellation

If the user closes the tab, the provider keeps generating and billing unless
someone tells it to stop. In Go, `r.Context()` is cancelled when the client
connection closes. Because the upstream request was built with that context,
the transport aborts it. A write error means the same thing: stop.

### Three timeouts

Ask "how long should a request take?" of a stream and there is no single
answer. There are three questions:

| Question | Timeout | Typical |
| --- | --- | --- |
| Is the provider answering at all? | Time until response headers | 30 s |
| Has the stream stalled? | Longest silence between chunks (pings count as activity) | 90 s |
| Is this request running forever? | Total | 10 min |

### Ending a stream

The HTTP status is sent with the first byte. If the provider fails after that,
the gateway cannot change 200 into 500. It sends one more event carrying an
error object and closes. And if the provider's connection simply ends with no
final event, that is **truncation**, and it is recorded as a failure, never as
success.

## In this codebase

- `internal/sse/reader.go`: the incremental reader. `reader_test.go` has the
  one-byte-at-a-time test and `FuzzChunking`.
- `internal/upstream/watch.go`: the three timeouts (headers, idle, total),
  each cancelling the request with its own cause.
- `internal/edge/response.go`: `StreamEncoder` turns canonical events into
  OpenAI chunks; it builds the constant start of each chunk once.
- `internal/server/unified.go`, `tryChat`: the commit point. Nothing is
  written to the client until the first event arrives, so failures before
  it can be retried.
- `internal/mockllm`: streams with adjustable delays, stalls and truncation.
- Decision: [ADR-0008](../docs/adr/0008-streaming-loop-and-sse-parser.md).

## Try it

Using the lab from [chapter 00](00-start-here.md#try-it):

1. Watch a stream arrive: `curl -N localhost:8080/v1/chat/completions -H
   "Authorization: Bearer $TINY_AIGW_KEY" -d
   '{"model":"mock/mock_tokens20_tps5","stream":true,"messages":[{"role":"user","content":"hi"}]}'`.
   One `data:` line every 200 ms. The gateway did not wait for the end.
2. Run the same with `mock_tokens100_tps5` and press Ctrl-C after a second.
   The request log line (on the gateway's stdout) shows `client_cancelled:
   true` and a `total_ms` of about a second: the upstream request was
   cancelled, not left running.
3. Try `mock/mock_stall3_tokens10`: three tokens, then silence. After the idle
   timeout (90 s by default; set `timeouts: {idle: 2s}` on the provider to
   wait less) the stream ends with an error event.
4. Run `go test -run TestReader -v ./internal/sse`. Read the one-byte-reads
   case and convince yourself it covers every way TCP can split a stream.

## Check yourself

1. In SSE, what ends an event? What is a line starting with `:` for?
2. Why can a parser not assume one `Read` returns one event?
3. What does the line-length cap protect against?
4. Explain backpressure in the one-loop design, step by step, starting from
   "the client stops reading".
5. Why is one timeout not enough for a stream?
6. The provider dies after 50 tokens. What does the client receive, and why
   can it not be a 500?

## Go deeper

Research document, section 8. The SSE rules are in the WHATWG HTML standard,
"Server-sent events", section "Parsing an event stream".
