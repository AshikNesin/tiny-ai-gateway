# 01. HTTP and proxies

*Status: built (`internal/server`, `internal/upstream`).*

## The problem

The gateway is an HTTP server and an HTTP client at the same time. Every
request comes in on one connection and goes out on another. To build it you
need to know what Go does for you on each side, and which defaults are wrong
for long-lived streams.

## The idea

### The server side

When you call `http.Server.Serve`, Go accepts TCP connections and starts **one
goroutine per connection**. A goroutine is a lightweight thread managed by the
Go runtime: its stack starts at about 2 KB and grows as needed, so thousands
are cheap. Your handler runs on that goroutine and can simply block; the
runtime parks it and runs others.

Your handler gets two things:

- `*http.Request`: method, URL, headers, and `Body`, a stream you read.
- `http.ResponseWriter`: you set headers, then write bytes.

Two facts matter for a proxy:

1. **Writes are buffered.** `Write` puts bytes in a 4 KB buffer. They are sent
   when the buffer fills or the handler returns. For streaming you must call
   `Flush` yourself (chapter 03).
2. **`r.Context()` is cancelled when the client goes away.** That is how you
   learn that nobody is listening any more.

### The client side

`http.Client` sends requests through an `http.Transport`. The transport is the
interesting part: it owns a **connection pool**.

Opening a connection to a provider costs a TCP handshake and a TLS handshake:
one to three network round trips plus real CPU. A pool keeps finished
connections open and reuses them, so most requests skip all of that.

The traps:

- **Create one transport and share it.** A new transport per request means a
  new pool per request, so nothing is ever reused.
- **`MaxIdleConnsPerHost` defaults to 2.** Under load, the third idle
  connection to the same host is closed, then reopened a moment later. A
  gateway talks to very few hosts with many connections each, so raise it.
- **`http.Client.Timeout` covers the whole response body.** For a stream that
  runs a minute, a 30-second client timeout kills it mid-answer. Do not set
  it. Chapter 03 explains the three timeouts that replace it.

### HTTP/1.1 and HTTP/2

With HTTP/1.1 a connection carries one request at a time. A hundred concurrent
streams need a hundred connections.

HTTP/2 **multiplexes**: many independent streams share one connection. Go's
transport negotiates HTTP/2 automatically over TLS. A hundred concurrent
streams may need only one or two connections.

### What a reverse proxy does

A reverse proxy handler is this, in outline:

```go
func handler(w http.ResponseWriter, r *http.Request) {
    // 1. Build the outbound request from the inbound one.
    out, _ := http.NewRequestWithContext(r.Context(), r.Method, upstreamURL, r.Body)
    copyAllowedHeaders(out.Header, r.Header)
    out.Header.Set("Authorization", "Bearer "+realKey)

    // 2. Send it.
    resp, err := client.Do(out)
    if err != nil { /* 502 */ return }
    defer resp.Body.Close()

    // 3. Copy the response back.
    copyAllowedHeaders(w.Header(), resp.Header)
    w.WriteHeader(resp.StatusCode)
    io.Copy(w, resp.Body) // not good enough for streams: no flush
}
```

Three details in that sketch carry most of the meaning:

- `NewRequestWithContext(r.Context(), ...)` ties the outbound call to the
  inbound one. If the client disconnects, the provider call is cancelled.
- Headers are copied by **allowlist**. You never forward the client's
  `Authorization` (it is the virtual key), and never forward **hop-by-hop**
  headers such as `Connection` or `Transfer-Encoding`, which describe one
  connection and not the message.
- `io.Copy` does not flush, so tokens would arrive in bursts. Chapter 03
  replaces it.

### Server timeouts

A server with no timeouts can be held open by a client that sends its headers
one byte a minute (a "slowloris"). Set `ReadHeaderTimeout` and `IdleTimeout`.
Do **not** set `WriteTimeout`: it limits the whole response and would cut
streams. Per-write deadlines do that job safely.

## In this codebase

- `internal/server/server.go`: the gateway's one route table, in release-hub's
  style (`http.ServeMux` with patterns like `"POST /v1/chat/completions"` and
  `"/{provider}/{path...}"`). `/admin/` is handed to the admin table in
  `admin.go` through `http.StripPrefix` (ADR-0026).
- `cmd/tiny-ai-gateway/main.go`: the one `http.Server`. Note what is *not*
  set: `WriteTimeout`, which would cut long streams.
- `internal/upstream/client.go`: one `http.Client` per provider, with
  `MaxIdleConnsPerHost: 256`, no proxy from the environment, no redirects.
- `internal/upstream/watch.go`: the request timeouts (chapter 03).
- Decisions: [ADR-0002](../docs/adr/0002-go-and-net-http.md),
  [ADR-0014](../docs/adr/0014-two-listeners.md).

## Try it

Using the lab from [chapter 00](00-start-here.md#try-it), send 200 requests at once and look
at how many connections the gateway opens to the mock:

```bash
./bin/loadgen -model mock/mock_tokens20_tps20 -rate 200 -duration 5s &
sleep 2; ss -tn state established '( dport = :9999 )' | wc -l
```

Now set `MaxIdleConnsPerHost` to 2 in `internal/upstream/client.go`, rebuild,
and repeat. Count the connections again and compare loadgen's p99. Every
connection above 2 is closed after use and a new one opened next time.

## Check yourself

1. Why is "one goroutine per connection" affordable in Go?
2. What is wrong with creating an `http.Client` with its own transport inside
   the handler?
3. Why must a streaming proxy not set `http.Client.Timeout` or
   `http.Server.WriteTimeout`?
4. What happens to the provider call when the client closes its connection,
   and which line of the sketch makes that happen?
5. Why is the client's `Authorization` header never forwarded?

## Go deeper

Research document, sections 3.2, 5 and 9.1.
