# 10. Observability

*Status: built (`internal/gateway`, `internal/gateway/metrics.go`).*

## The problem

When something is wrong, you need to answer two kinds of question. "What
happened to *this* request?" and "How is the system doing *overall*?". And the
machinery that answers them must never become the reason requests fail.

## The idea

### Three signals

| Signal | What it is | Answers | Cost |
| --- | --- | --- | --- |
| **Logs** | One record per event, with details | "What happened to request X?" | Grows with traffic |
| **Metrics** | Numbers added up over time: counters and histograms | "What is the error rate? The p99 TTFT?" | Fixed, small |
| **Traces** | A timeline of one request across steps or services | "Where did the time go?" | Grows with traffic |

For a single service, a good log record already contains a small trace:
`ttft_ms`, `total_ms`, `attempts`. So this gateway starts with logs and
metrics, and leaves traces for later.

### The log record

One JSON line per request, with a fixed set of fields:

```json
{"ts":"2026-12-06T10:07:00.123Z","request_id":"req_01J...","key_id":"7Hk2ab9Q",
 "mode":"unified","route":"smart","provider":"anthropic","upstream_model":"claude-sonnet-5-5",
 "stream":true,"status":200,"attempts":2,"ttft_ms":455,"total_ms":8120,
 "tokens":{"input":1834,"output":612,"cached_input":1024,"reasoning":0},
 "cost_usd":0.0147,"client_cancelled":false,"stream_truncated":false,"error_type":null}
```

What is deliberately absent: prompts, responses, and any key. Headers are
logged from an **allowlist** (only named safe ones), not a denylist. A
denylist fails open: the day a provider adds a new secret header, it leaks.

### Metrics and the cardinality trap

A metric with labels is really many time series, one per combination of label
values. `gateway_requests_total{provider, model, status_class}` with 4
providers, 20 models and 5 status classes is at most 400 series. Fine.

Add `key_id` as a label and the count multiplies by the number of keys, and
keeps growing as keys are created. Memory in the gateway and in the metrics
store grows without bound. This is the **cardinality** problem.

Rule: metric labels come only from small, fixed sets (provider, model, route,
status class). Anything per key or per request belongs in the log, where a row
is a row.

### Histograms and percentiles

An average hides the bad cases. If 99 requests take 10 ms and one takes 2 s,
the average is 30 ms and tells you nothing. A **percentile** does: p99 = 2 s
means 1 request in 100 is that slow or slower. Latency metrics are stored as
**histograms** (counts per bucket of duration), from which percentiles are
computed.

The gateway's key latency numbers:

- **TTFT**, time to first token: from request in to first content byte out.
  This is what a user feels.
- **Overhead**: time the gateway itself added, not the provider.

### Never block the request

Suppose the handler writes its log line to stdout, and stdout is a pipe to a
log collector that has stalled. The write blocks. The handler blocks. Soon
every request is stuck behind a logging problem.

The fix is a pattern used throughout this gateway:

```go
select {
case queue <- record:   // room in the queue: hand it over
default:                // queue full: do not wait
    dropped.Add(1)
}
```

- The queue is a **bounded** channel. Bounded means it has a fixed capacity,
  so it cannot eat all memory.
- `select` with `default` is a **non-blocking send**: if the channel is full,
  the `default` branch runs immediately.
- A background goroutine drains the queue in batches.

Under normal load nothing is dropped. Under a stalled sink, requests continue
and some records are lost. The drop counter is itself a metric, so the loss is
visible. Losing a few log lines is better than losing requests.

The three choices, side by side:

| Design | Stalled sink causes |
| --- | --- |
| Write inline | Requests stall |
| Unbounded queue | Memory grows until the process is killed; everything is lost |
| Bounded queue, drop on full | Some records lost, counted; requests unaffected |

### Storing bodies, opt in

The log record says *what happened*; it never says *what was said*. Usually
that is right: a prompt can hold anything, and a gateway that keeps every
prompt is a target. But sometimes you need the words: an app got a strange
answer, or a tool sent a prompt you did not expect.

The answer here is an **opt-in**: a choice that is off until someone turns
it on, for one key at a time ([ADR-0028](../docs/adr/0028-opt-in-body-storage.md)).
A key with `log_bodies` on gets its **bodies** (the request's JSON and the
response's bytes) stored in a separate table, `request_bodies`. Everything
else keeps today's privacy.

Three problems had to be solved.

**A stream is never in one piece.** The gateway forwards a stream event by
event and keeps nothing. To store it, something has to copy the bytes as
they pass. Go makes this neat: every handler writes to an
`http.ResponseWriter`, which is an interface. A small type that holds the
real writer, copies what it is given, then passes it on, is itself a
`ResponseWriter`. This is the **wrapper** (or decorator) pattern:

```go
type bodyCapture struct {
    http.ResponseWriter // embedded: every other method passes straight through
    buf       []byte
    truncated bool
}

func (b *bodyCapture) Write(p []byte) (int, error) {
    // keep a copy of up to maxStoredResponse bytes, then forward
    return b.ResponseWriter.Write(p)
}
```

Swap `w` for the wrapper right after the key is checked, and every byte the
client receives (a translated stream, a passthrough answer, an error the
gateway wrote) also lands in `buf`. Flushing still works because the wrapper
has an `Unwrap` method, which `http.ResponseController` uses to reach the
real writer underneath.

**Bodies are big.** A log row is a few hundred bytes; an agent's prompt can
be hundreds of kilobytes, because an agent resends its whole conversation
every turn. Every copy needs a limit (ADR-0011), but a body cut short is no
longer valid JSON and cannot be read, so the limits sit where they cost
nothing in practice (ADR-0032):

- The request is stored whole. It is already in memory, whole, and the
  key's `max_body_bytes` (25 MiB unless set) capped it on the way in.
- The response is copied up to 32 MiB (`maxStoredResponse`). Nothing else
  limits a response, so this guards against a runaway stream; past it the
  rest is **truncated** (cut) and a flag says so.
- The queue that carries rows to SQLite also counts body bytes: past
  256 MiB queued, new bodies are dropped (and counted in
  `tinygw_body_dropped_total`) while their rows still go through. A queue
  counted only in rows would let 10,000 large bodies use gigabytes.

The price is disk: 2,000 agent calls a day at 400 KB is 800 MB a day.

**Bodies are compressed** (ADR-0034). Text with repeats can be stored in
fewer bytes: **compression** finds repeated runs and writes "the same as
the 300 bytes 2 KB back" instead of the bytes again. **gzip** (the
DEFLATE method, in Go's `compress/gzip`) does exactly that. Prompts are
JSON and code, full of repeats, and shrink about 3-4x; a streamed reply
repeats the same JSON wrapper around every few characters, and shrinks
50x. `store.WriteBatch` compresses on the background writer, so a request
never waits for it, and marks the row `encoding = 'gzip'`;
`store.RequestBody` decompresses, so nothing above the database knows. Rows
from before have `encoding = ''` and are read as they are. Decompressing
is bounded too (`maxBodyText`): a damaged row could otherwise claim to
expand to gigabytes.

**Bodies are private.** They are kept for a short time
(`body_retention_days`, 7 by default), go only to SQLite (never the stdout
log), and are read only through the admin API.

Worked example: key `7Hk2ab9Q` has bodies on, and an app streams a chat
request. The handler reads the 400-byte request body and keeps a reference
to it. The capture copies each SSE event the client receives: 3,100 bytes in
all. At the end, `finish` builds the row as always plus a `BodyRow` (the
request, the 3,100 bytes, both `truncated` flags false), and `Submit` queues
them together. One second later the writer stores both in one transaction.
On the Requests page the row shows a **Body** button.

### Fail open

"Fail open" means: when a supporting system breaks, keep doing the main job.
Logging, metrics and the usage writer all fail open. The main job is
forwarding LLM requests.

## In this codebase

- `internal/gateway/recorder.go`: the request log line and the database row are
  both produced from a bounded queue by background goroutines. `Submit`
  never blocks; when a queue is full the row is dropped and counted.
- `internal/gateway/metrics.go`: Prometheus metrics. Labels come only from
  the config or small fixed sets, so the number of series stays bounded.
- Metrics, the profiler and the admin page are served under `/backstage/`,
  behind the admin token ([ADR-0026](../docs/adr/0026-one-port-admin-under-prefix.md)).
- Decision: [ADR-0011](../docs/adr/0011-non-blocking-observability.md).
- `internal/gateway/bodies.go`: `bodyCapture`, the writer that copies what
  the client receives, and `call.bodyRow`. `internal/gateway/recorder.go`: the
  body byte limit on the queue. `internal/store/requests.go`: `request_bodies`
  (migration 004). Decision: [ADR-0028](../docs/adr/0028-opt-in-body-storage.md).

## Try it

Run the gateway with stdout piped into a process that never reads:

```bash
./bin/tiny-ai-gateway serve -config /tmp/lab.yaml -db /tmp/lab.db | sleep 100000 &
./bin/loadgen -model mock/mock_tokens5 -rate 200 -duration 10s
curl -s localhost:8080/backstage/metrics | grep tinygw_log_dropped_total
```

Requests keep succeeding and the drop counter rises. `TestBlockedLogNeverBlocksSubmit`
in `internal/gateway` proves the same thing in a test.

Store a key's bodies and read one back:

```bash
./bin/tiny-ai-gateway keys bodies -db /tmp/lab.db <key-id> on
curl -s localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINY_AIGW_KEY" \
  -d '{"model":"mock/mock_tokens5","stream":true,"messages":[{"role":"user","content":"hi"}]}' -D - | grep -i request-id
curl -s localhost:8080/backstage/api/requests/<request-id>/body | jq -r .response
```

The response is the exact stream you just saw. Turn it off again with
`keys bodies <key-id> off` and send another request: its row appears
without a body. `TestBodiesOptIn` in `internal/gateway` checks the same.

See the compression: compare what the database holds with what the API
returns.

```bash
sqlite3 /tmp/lab.db "SELECT encoding, length(request), length(response) FROM request_bodies"
curl -s localhost:8080/backstage/api/requests/<request-id>/body | jq '.request | length'
```

Then send a long prompt (paste a source file into `content`) and compare
again: the longer and more repetitive the text, the bigger the saving.

## Check yourself

1. Which signal answers "what happened to request X?" and which answers "what
   is the error rate?"
2. Why are headers logged by allowlist?
3. What is cardinality, and why is `key_id` a bad metric label?
4. Why report p99 instead of the average?
5. What do "bounded" and "non-blocking" each prevent?
6. What does "fail open" mean for the logger?
7. Why is a stored stream captured by wrapping the `ResponseWriter` instead
   of being rebuilt from the events?
8. Why does the queue limit body bytes and not only rows?
9. Why is a streamed reply compressed so much more than its prompt?
10. Bodies are compressed in `WriteBatch`, not in the request handler.
    What would compressing in the handler cost, and what would it save?

## Go deeper

Research document, section 14.
