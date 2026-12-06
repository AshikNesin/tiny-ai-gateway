# Design: tiny-ai-gateway

| | |
| --- | --- |
| Owner | Ashik Nesin |
| Status | Draft for review |
| Date | 6 Dec 2026 |
| Related | [PRD.md](PRD.md), [ADRs](adr/README.md), [learn/](../learn/README.md), [research](../learn/research/2026-11-25-ai-gateway-first-principles.md) |

This document says how the gateway is built. The PRD says what it must do and
why. Each ADR says why one choice beat its alternatives. The `learn/` chapters
teach the concepts behind each section; every section below names its chapter.

Numbers marked **[target]** are goals, not measurements. Milestone M0 builds
the harness that measures them.

## 1. Context and goals

tiny-ai-gateway is one Go binary that sits between every app I run and every
LLM provider I pay for. It serves one operator on one small server.

It does four jobs, in priority order:

1. **One endpoint.** Any OpenAI SDK, and any provider-native SDK, points at
   one base URL.
2. **Visibility.** Every request records model, tokens, cost, time to first
   token (TTFT) and outcome.
3. **Control.** Virtual keys per app, with model allowlists, rate limits and
   monthly budgets.
4. **Reliability.** Timeouts, retries, fallbacks and circuit breakers hide
   provider failures.

Decisions at a glance:

| Decision | Choice | ADR |
| --- | --- | --- |
| Language and HTTP stack | Go with standard-library `net/http` | [0002](adr/0002-go-and-net-http.md) |
| Deployment shape | One binary, one process, SQLite as the only store | [0003](adr/0003-single-binary-sqlite.md) |
| Internal request shape | OpenAI Chat Completions as the canonical schema | [0004](adr/0004-canonical-schema.md) |
| First thing built | Native passthrough routes, then translation | [0005](adr/0005-passthrough-first.md) |
| Configuration | YAML for topology, SQLite for runtime state, one immutable snapshot | [0006](adr/0006-config-and-snapshot.md) |
| Virtual keys | `tgw_<id>_<secret>`, stored as SHA-256 | [0007](adr/0007-virtual-keys.md) |
| Streaming | Hand-written SSE parser, one read-translate-write loop | [0008](adr/0008-streaming-loop-and-sse-parser.md) |
| Retries | Only before the first byte reaches the client | [0009](adr/0009-retries-and-breakers.md) |
| Rate limits | In-memory GCRA with reserve-then-settle | [0010](adr/0010-rate-limiting.md) |
| Logging and usage | Bounded queues that never block a request | [0011](adr/0011-non-blocking-observability.md) |
| Scope | What v1 leaves out | [0012](adr/0012-v1-scope-cuts.md) |
| Dependencies | Standard library first | [0013](adr/0013-dependency-policy.md) |
| Listeners | Separate data and admin ports | [0014](adr/0014-two-listeners.md) |
| Process | `learn/` and ADRs are part of done | [0015](adr/0015-learn-and-adrs-are-part-of-done.md) |

## 2. Design principles

Six rules recur in every section. When a design question comes up, these
decide it.

1. **Never buffer a whole response.** Bytes flow from provider to client as
   they arrive.
2. **Touch only the JSON you need.** In passthrough, read `model` and `stream`
   and leave the rest as bytes.
3. **Bound everything.** Bodies, lines, queues, caches, concurrency and retry
   counts all have limits.
4. **Nothing on the request path waits on storage or logging.** Records go
   into a bounded queue. A full queue drops and counts.
5. **Cancellation flows both ways.** A client hang-up cancels the provider
   call. A provider failure ends the client stream with a clean error.
6. **The config snapshot is immutable.** Readers never lock. A reload swaps a
   pointer.

## 3. Architecture

*Learn: [00](../learn/00-start-here.md), [01](../learn/01-http-and-proxies.md).*

```mermaid
flowchart TB
  C[Your apps and tools<br/>OpenAI SDK, Anthropic SDK, Claude Code] -->|virtual key| E

  subgraph GW[tiny-ai-gateway: one Go process]
    direction TB
    E[Edge middleware<br/>request id, body cap, key lookup, rate limit] --> R[Router<br/>alias to deployment, breakers, fallback]
    R --> A[Adapter or passthrough<br/>translate, or swap auth only]
    A --> U[Upstream client and stream loop<br/>pooled conns, timeouts, read-translate-write-flush]
    S[Config snapshot<br/>gateway.yaml + keys from SQLite<br/>immutable, atomic swap] -.read-only.-> E
    S -.-> R
    S -.-> A
    L[Live state<br/>rate buckets, breakers, latency] <--> R
    U -->|non-blocking send| Q[(Usage queue<br/>bounded)]
  end

  U <-->|real provider key| P[LLM providers<br/>OpenAI-compatible, Anthropic, Gemini]
  Q -->|batched insert| DB[(SQLite<br/>keys, request log, spend)]
  DB -.keys on load and change.-> S
```

There are two planes in one process:

- The **data plane** is the request path: the four boxes on the left. It reads
  only memory.
- The **control plane** is everything that decides what the data plane does:
  the config file, the keys table, the CLI and later the admin UI. It produces
  a new snapshot; the data plane picks it up with one pointer load.

The process listens on two ports (ADR-0014): a data port (default `:8080`) for
LLM traffic and an admin port (default `127.0.0.1:8081`) for the admin API,
metrics and the profiler.

## 4. Request lifecycle

*Learn: [03](../learn/03-streaming-and-sse.md), [07](../learn/07-reliability.md).*

A streaming unified request, step by step:

```mermaid
sequenceDiagram
  autonumber
  participant C as Client
  participant G as Gateway
  participant P as Provider
  C->>G: POST /v1/chat/completions {model:"smart", stream:true}
  Note over G: cap body, assign request id
  Note over G: auth: parse key, look up id in snapshot, compare hash
  Note over G: admit: allowlist, budget, reserve estimated tokens
  Note over G: route: "smart" -> candidates, drop open breakers, pick one
  Note over G: translate canonical request -> provider format
  G->>P: POST /v1/messages (pooled connection, real key)
  P-->>G: 200 + first SSE event
  Note over C,P: commit point: no retries below this line
  G-->>C: 200 + first chunk (flush)
  loop each upstream event
    P-->>G: content delta
    G-->>C: chunk (flush)
  end
  P-->>G: usage + end of stream
  G-->>C: final chunk, usage, data: [DONE]
  Note over G: settle reservation, compute cost
  G--)G: enqueue usage record (non-blocking)
```

What can go wrong at each step, and the response:

| Step | Failure | Response |
| --- | --- | --- |
| Read request | Body too large; slow headers | 413; `ReadHeaderTimeout` closes the connection |
| Auth | Unknown, revoked or expired key | 401 |
| Admit | Model not allowed; over budget; over rate | 403; 429 with `Retry-After` |
| Route | No healthy deployment and no fallback | 503 |
| Upstream, before first byte | Connect error, 429, 5xx, 529, header timeout | Retry or fall back (section 11) |
| Upstream, after first byte | Error event, stall, truncation | In-stream error event; log `stream_truncated` |
| Client | Disconnects | Cancel upstream; record `client_cancelled` and tokens so far |

Passthrough requests follow the same steps without "translate": the body is
forwarded as received, and a tap on the response extracts usage.

## 5. API surface

| Route | Port | Purpose |
| --- | --- | --- |
| `POST /v1/chat/completions` | data | Unified mode. OpenAI-shaped request, any provider, streaming or not. |
| `POST /v1/embeddings` | data | Unified embeddings for OpenAI-compatible upstreams. |
| `GET /v1/models` | data | Models and aliases the calling key may use. |
| `/openai/*` | data | Passthrough to OpenAI, including the Responses API. |
| `/anthropic/*` | data | Passthrough to Anthropic. Claude Code and the Anthropic SDK point here. |
| `/gemini/*` | data | Passthrough to Gemini AI Studio. |
| `/p/{provider}/*` | data | Passthrough to any configured OpenAI-compatible provider. |
| `GET /health` | data | Liveness check. |
| `/admin/api/*` | admin | Keys, usage queries, config status. |
| `GET /metrics` | admin | Prometheus metrics. |
| `/debug/pprof/*` | admin | Go profiler. |

**Client authentication.** `Authorization: Bearer tgw_...` everywhere.
Passthrough routes also accept the virtual key in the provider's own header
(`x-api-key` for Anthropic, `x-goog-api-key` for Gemini), so a native SDK
works by changing only its base URL and key.

**Errors.** Unified routes return the OpenAI error shape
(`{"error":{"message","type","param","code"}}`) so SDKs raise their normal
exception classes. Passthrough routes return the provider's error body
unchanged; errors raised by the gateway itself on a passthrough route (401,
429) use that provider's error shape.

**Response headers added by the gateway.** `x-request-id`,
`x-gateway-provider`, `x-gateway-model`, `x-gateway-attempts`, and when
relevant `x-gateway-emulated` and `x-gateway-dropped-params`.

## 6. Provider abstraction

*Learn: [02](../learn/02-llm-apis.md), [04](../learn/04-translation.md). ADRs: 0004, 0005.*

### 6.1 Two modes

**Passthrough** forwards a provider-native request almost untouched:

1. Read `model` and `stream` from the body without a full decode.
2. Check the virtual key and the model allowlist.
3. Replace the client's auth header with the real provider key.
4. Copy the request upstream and the response back, flushing as bytes arrive.
5. A tap watches the response for that provider's usage event.

New provider features work the day they ship, because nothing is translated.
Passthrough cannot fall back to a different provider, because the wire format
is fixed.

**Unified** accepts an OpenAI Chat Completions request and can send it to any
provider. With N client formats and M providers, translating each pair costs
N x M converters. A canonical schema in the middle costs N + M: each edge
converts to canonical, each adapter converts canonical to its wire format.

### 6.2 Canonical schema

The canonical types live in `internal/schema` and import nothing else from the
module. They follow OpenAI Chat Completions, as Go types, with additions for
what other providers can express (cache breakpoints, thinking blocks).

```go
// Shape only; fields will change as adapters are written.
type ChatRequest struct {
    Model       string
    Messages    []Message
    Tools       []Tool
    ToolChoice  *ToolChoice
    MaxTokens   *int
    Temperature *float64
    TopP        *float64
    Stop        []string
    Stream      bool
    ResponseFmt *ResponseFormat
    Reasoning   *Reasoning
    Extensions  map[string]json.RawMessage // provider-specific knobs, passed verbatim
}

type Message struct {
    Role       Role   // system | user | assistant | tool
    Parts      []Part // text, image, tool_call, tool_result, thinking
    ToolCallID string
}

type StreamEvent struct {
    Kind     EventKind // Start | TextDelta | ThinkingDelta | ToolCallStart | ToolArgsDelta | Usage | Finish | Error
    Index    int
    Text     []byte // borrowed from the decoder's buffer; valid until the next call
    ToolCall *ToolCallDelta
    Usage    *Usage
    Finish   FinishReason // stop | length | tool_calls | content_filter
}
```

Tool-call arguments stay raw JSON bytes. The gateway never needs to understand
them, only to move them between a JSON string (OpenAI) and a JSON object
(Anthropic, Gemini).

### 6.3 Adapter interface

```go
type Adapter interface {
    Capabilities(model string) Caps
    BuildRequest(ctx context.Context, d *Deployment, req *schema.ChatRequest) (*http.Request, error)
    ParseResponse(resp *http.Response, body []byte) (*schema.ChatResponse, error)
    NewStreamDecoder(resp *http.Response) StreamDecoder
    ParseError(resp *http.Response, body []byte) *schema.UpstreamError
}

type StreamDecoder interface {
    // Next returns one canonical event, or io.EOF.
    // It buffers at most one upstream frame.
    Next() (schema.StreamEvent, error)
}
```

The edge encoder (`internal/edge/openai`) is separate: it consumes
`StreamEvent`s and writes OpenAI chunks. An Anthropic-shaped edge later is a
second encoder over the same events.

| Adapter | Covers | Milestone |
| --- | --- | --- |
| `openaicompat` | OpenAI, OpenRouter, Groq, Together, Fireworks, DeepSeek, Mistral, vLLM, Ollama | M1 |
| `anthropic` | Anthropic Messages API | M4, M5 |
| `gemini` | Gemini AI Studio | M6 |
| `bedrock`, Vertex, Azure | AWS event-stream framing, SigV4, OAuth refresh | After v1 |

An OpenAI-compatible provider needs no code, only config with a short list of
known quirks (for example whether `stream_options` is accepted).

### 6.4 When a provider cannot do what was asked

| Situation | Policy | Example |
| --- | --- | --- |
| Hard capability missing | Remove that deployment from the candidates; 400 if none remain | An image request never goes to a text-only model |
| Soft capability with an emulation | Emulate only if configured; say so in `x-gateway-emulated` | `json_schema` on Anthropic as one forced tool |
| Harmless parameter unsupported | Drop it and list it in `x-gateway-dropped-params` | `logit_bias`, `seed` |
| `n > 1` on a provider without it | 400 | Fanning out would multiply cost silently |

Known translation traps the adapters must handle: Anthropic requires
`max_tokens` and strictly alternating roles (merge consecutive same-role
messages); tool results are user-role blocks in Anthropic and a separate
`tool` role in OpenAI; Gemini uses `model` instead of `assistant` and sends
tool calls whole instead of as fragments; stop reasons differ by provider and
map to `stop`, `length`, `tool_calls`, `content_filter`.

## 7. Streaming

*Learn: [03](../learn/03-streaming-and-sse.md). ADR: 0008.*

A stream is one loop per request: read an upstream frame, translate it, write
it to the client, flush. Nothing else holds response bytes.

- **Parsing.** TCP delivers bytes, not events. One read may hold half an event
  or three. `internal/sse` is a hand-written incremental reader that keeps
  leftover bytes between reads, handles `\n`, `\r\n` and `\r`, returns `data`
  as a slice into its buffer, and fails the stream if a line exceeds 1 MB.
- **Encoding.** The OpenAI edge precomputes the constant prefix of a chunk for
  this response and appends only the JSON-escaped delta. No reflection-based
  marshalling per token.
- **Flushing.** `http.NewResponseController(w).Flush()` after every event.
  Headers: `Content-Type: text/event-stream`, `Cache-Control: no-cache`,
  `X-Accel-Buffering: no`.
- **Backpressure.** A slow client blocks `Write`. While blocked, the loop does
  not read upstream, the provider's TCP window fills, and the provider slows
  down. Memory per stream stays at one buffer. There is no unbounded channel
  between reader and writer.
- **Cancellation.** The upstream request is built with the client's request
  context. A closed connection or a write error cancels it at once.
- **Keep-alives.** Upstream comment lines and pings are forwarded as `: ping`
  so idle timers in clients and proxies do not fire during long reasoning.
- **Usage.** For OpenAI-compatible upstreams the gateway always sets
  `stream_options.include_usage: true`, and removes the extra usage chunk if
  the client did not ask for it.

Three timeouts per deployment, because one number cannot describe a stream:

| Timeout | Detects | Default | Implemented with |
| --- | --- | --- | --- |
| Response headers | A provider that is down or not accepting work | 30 s | `Transport.ResponseHeaderTimeout`, dial and TLS timeouts |
| Idle gap | A stalled stream; pings count as activity | 90 s | A timer reset on every upstream read; on fire, cancel the context |
| Total | A request that never ends | 10 min | `context.WithTimeout` |

`http.Client.Timeout` and `http.Server.WriteTimeout` are not used: both cover
the whole body and would kill long streams. A per-write deadline
(`ResponseController.SetWriteDeadline`) stops a client that stopped reading
from holding a stream forever.

How a stream ends:

| Case | What the client receives | Logged as |
| --- | --- | --- |
| Success | Final chunk with `finish_reason`, usage chunk if requested, `data: [DONE]` | status 200 |
| Upstream error after first byte | An SSE event carrying an OpenAI-style `{"error":{...}}`, then close | `error_type` set |
| Upstream closes without a terminal event | Same as an error | `stream_truncated=true` |
| Client disconnects | Nothing | `client_cancelled=true` |

## 8. Configuration and state

*Learn: [05](../learn/05-config-and-snapshots.md). ADR: 0006.*

Configuration lives in two places, split by who changes it and how often.

| What | Where | Changed by |
| --- | --- | --- |
| Providers, models, prices, routes, default limits | `gateway.yaml`, kept in git | Editing the file; reload on SIGHUP or file change |
| Provider API keys | Environment variables or files, referenced as `env:NAME` or `file:/path` | The deploy platform |
| Virtual keys and their limits and budgets | SQLite | CLI, later the admin UI |
| Request log and spend | SQLite | The gateway itself |
| Process settings (ports, paths) | Flags with `TINYGW_*` environment overrides | The deploy platform |

### 8.1 The snapshot

Loading has three phases: **parse**, **validate**, **compile**. Compile turns
config into lookup-ready structures: a map of keys by id, routes with resolved
deployment pointers, precomputed header sets.

The result is an immutable `Snapshot` behind `atomic.Pointer[Snapshot]`.

```go
snap := current.Load() // once, at the start of the request
// use only snap from here on
```

A request that loaded the old snapshot finishes with the old snapshot. A
reload builds a complete new snapshot, validates it, and only then swaps the
pointer. If validation fails, the old snapshot keeps serving and the error is
logged. A bad edit can never take the gateway down.

Key changes (create, revoke) go through the same path: write SQLite, rebuild
the snapshot, swap.

### 8.2 State that outlives a snapshot

Rate-limit buckets, circuit breakers, latency averages, spend totals and
connection pools live outside the snapshot, in registries keyed by stable ids
(key id, deployment id). A new snapshot looks them up by id. If they lived
inside the snapshot, every reload would reset every limit, which is a bypass.

### 8.3 Example

```yaml
providers:
  - name: anthropic
    kind: anthropic
    keys: [env:ANTHROPIC_API_KEY]
  - name: openai
    kind: openai_compatible
    base_url: https://api.openai.com/v1
    keys: [env:OPENAI_API_KEY]
  - name: ollama
    kind: openai_compatible
    base_url: http://10.0.0.5:11434/v1
    allow_private: true            # SSRF guard exception, this provider only

models:
  - name: claude-sonnet            # what a client sends
    provider: anthropic
    upstream_model: claude-sonnet-5-5
    caps: { tools: true, vision: true, reasoning: true }
    price: { input_per_mtok: 0, output_per_mtok: 0 }   # fill in from the provider's pricing page
    timeouts: { headers: 30s, idle: 90s, total: 10m }

routes:
  smart:
    deployments:
      - { model: claude-sonnet, weight: 1 }
    retry: { max_attempts: 3, budget_ratio: 0.2, backoff: { base: 200ms, max: 2s } }
    fallback: [fast]
    fallback_on: [rate_limited, unavailable]

defaults:
  key_limits: { rpm: 600, tpm: 200000, concurrency: 50, max_body_bytes: 25MB }
  request_retention_days: 30
```

## 9. Data model

*Learn: [09](../learn/09-usage-and-cost.md). ADR: 0003.*

SQLite, opened in WAL mode through `modernc.org/sqlite` (pure Go, so
`CGO_ENABLED=0` builds work). Migrations are numbered SQL files embedded in
the binary; queries are generated by sqlc. Both follow release-hub.

```sql
-- Sketch; the real schema is db/migrations/001-base.sql.
CREATE TABLE api_keys (
  id                TEXT PRIMARY KEY,        -- short public id, safe to log
  secret_hash       BLOB NOT NULL,           -- SHA-256 of the secret
  name              TEXT NOT NULL,           -- "blog-summarizer", "claude-code-laptop"
  models            TEXT NOT NULL DEFAULT '[]', -- JSON list; empty = all
  rpm               INTEGER,                 -- NULL = default from gateway.yaml
  tpm               INTEGER,
  max_concurrency   INTEGER,
  budget_usd_month  REAL,
  log_bodies        INTEGER NOT NULL DEFAULT 0,
  created_at        TEXT NOT NULL,
  expires_at        TEXT,
  revoked_at        TEXT
);

CREATE TABLE requests (
  id               TEXT PRIMARY KEY,         -- request id, also sent as x-request-id
  ts               TEXT NOT NULL,
  key_id           TEXT NOT NULL,
  mode             TEXT NOT NULL,            -- unified | passthrough
  route            TEXT,
  provider         TEXT NOT NULL,
  upstream_model   TEXT NOT NULL,
  stream           INTEGER NOT NULL,
  status           INTEGER NOT NULL,
  attempts         INTEGER NOT NULL,
  ttft_ms          INTEGER,
  total_ms         INTEGER NOT NULL,
  input_tokens     INTEGER, output_tokens INTEGER,
  cached_tokens    INTEGER, reasoning_tokens INTEGER,
  cost_usd         REAL,
  usage_estimated  INTEGER NOT NULL DEFAULT 0,
  error_type       TEXT,
  client_cancelled INTEGER NOT NULL DEFAULT 0,
  stream_truncated INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX requests_ts ON requests(ts);
CREATE INDEX requests_key_ts ON requests(key_id, ts);

CREATE TABLE spend (
  key_id TEXT NOT NULL, month TEXT NOT NULL,  -- "2026-12"
  cost_usd REAL NOT NULL, input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  PRIMARY KEY (key_id, month)
);
```

Rules:

- **No request reads or writes SQLite on the hot path.** Keys are served from
  the snapshot. Budgets are checked against in-memory totals loaded from
  `spend` at startup.
- **One writer.** A single background goroutine inserts request rows and
  upserts spend, in one transaction per batch (every second or every 500
  rows). SQLite allows one writer at a time, so one goroutine matches it.
- **Retention.** A daily job deletes `requests` older than
  `request_retention_days`. `spend` is kept forever; it is tiny.

## 10. Auth and virtual keys

*Learn: [06](../learn/06-auth-and-virtual-keys.md). ADR: 0007.*

Key format: `tgw_<keyid>_<secret>`.

- `keyid` is 8 base62 characters, public, used for lookup and in logs.
- `secret` is 32 random bytes from `crypto/rand`, base62-encoded.
- Only `SHA-256(secret)` is stored. The secret has 256 bits of entropy, so a
  fast hash is safe; bcrypt or Argon2 exist to protect guessable passwords and
  would add milliseconds per request.
- Lookup is by `keyid` in the snapshot map. The hash comparison uses
  `subtle.ConstantTimeCompare` so timing does not reveal how many bytes
  matched.
- The `tgw_` prefix lets secret scanners find leaked keys.

Provider keys are `secret.Secret` values whose `String()` and `MarshalJSON()`
return `***`, so a stray log of a config struct cannot leak them. Several keys
per provider are allowed, with weights, for rate-limit headroom and rotation.

The admin API is protected by an admin token (`TINYGW_ADMIN_TOKEN`) at first;
the M10 UI adds a session login like release-hub's.

## 11. Reliability

*Learn: [07](../learn/07-reliability.md). ADR: 0009.*

Vocabulary: a **deployment** is one concrete target (provider, upstream model,
key). A **route** is the alias a client asks for; it maps to deployments. A
**retry** tries the same request on the same or another deployment in the
route. A **fallback** moves to another route.

| Failure | Action |
| --- | --- |
| Connection refused, DNS or TLS failure | Retry on another deployment. The provider never saw the request. |
| Timeout before response headers | Retry, counted against the retry budget. The provider may still bill it. |
| 429 | Try another key or deployment. Cooldown on this one until `Retry-After`. |
| 500, 502, 503, Anthropic 529 | Retry with exponential backoff and jitter. |
| 400, 404, 422 | Never retry. Context-length errors may fall back if configured. |
| 401, 403 | Never retry on that key. Mark the key unhealthy and log loudly. |
| Anything after the first byte was sent | Never retry (the commit point). |

**Backoff.** A random delay in `[0, base x 2^attempt]`, capped. The randomness
(jitter) stops many clients retrying at the same instant.

**Retry budget.** Retries are capped at 20% of recent requests plus a small
floor, with a token bucket that requests fill and retries drain. Without it, a
provider outage multiplies traffic to that provider.

**Circuit breaker.** One per deployment, three states:

```mermaid
stateDiagram-v2
  [*] --> Closed
  Closed --> Open: failures >= 50% of >= 20 requests in 30s
  Open --> HalfOpen: cooldown elapsed (30s, then doubling)
  HalfOpen --> Closed: probe succeeds
  HalfOpen --> Open: probe fails
```

Only failures that say something about the deployment count: 5xx, 529,
timeouts, connect errors. A 400 is the client's fault. A 429 triggers a
cooldown, which is separate from the breaker. Counters are atomics in a ring
of time buckets; the hot path takes no lock.

**Load balancing.** Weighted random at first. Latency-aware selection (pick
two at random, use the one with the lower average TTFT) is added only if one
route ever has more than two deployments.

**Cost visibility.** A retried request may be billed twice by providers. Every
attempt is logged and counted in cost.

## 12. Rate limits and budgets

*Learn: [08](../learn/08-rate-limiting.md). ADR: 0010.*

| Limit | Protects | Mechanism |
| --- | --- | --- |
| Requests per minute | Gateway and providers from floods | GCRA, cost 1 per request |
| Tokens per minute | Shared provider quota | GCRA, cost = tokens |
| Concurrent streams | Memory | Atomic counter per key |
| Dollars per month | The bill | In-memory spend total checked at admission |

GCRA (generic cell rate algorithm) is a token bucket stored as one timestamp
per key, updated with a compare-and-swap. The worked example is in
[learn/08](../learn/08-rate-limiting.md).

A request's token cost is unknown when it starts, so admission uses
**reserve, then settle**:

1. Estimate: input tokens = prompt bytes / 4; output = `max_tokens` or a
   per-model default.
2. Reserve that amount. If it does not fit, return 429 with `Retry-After`.
3. When real usage arrives, refund the difference or charge the overshoot.

Accepted inaccuracies: a request in flight can overshoot a budget by its own
cost, and a crash loses at most one batch window of spend.

## 13. Usage, cost and observability

*Learn: [09](../learn/09-usage-and-cost.md), [10](../learn/10-observability.md). ADR: 0011.*

**Usage** comes from the provider's own numbers:

| Provider | Where usage appears |
| --- | --- |
| OpenAI-compatible | `usage` in the body; in streams, a final chunk when `include_usage` is set |
| Anthropic | Input in `message_start`, cumulative output in `message_delta` |
| Gemini | `usageMetadata`, authoritative on the last event |

If a client cancels mid-stream, output tokens are estimated from the bytes
sent and the record is marked `usage_estimated`.

**Cost** = input x input price + cached input x cached price + output
(including reasoning) x output price, from the model's prices in
`gateway.yaml`.

**Pipeline.**

```mermaid
flowchart LR
  H[Request handler] -->|select with default| Q[(Bounded channel)]
  Q --> B[Batcher goroutine<br/>1s or 500 records]
  B --> S1[stdout JSON line]
  B --> S2[SQLite: requests + spend]
  H -.queue full.-> D[drop log record,<br/>count it]
  H -->|always| M[in-memory spend totals<br/>atomic add]
```

The handler never waits. Request-log records are dropped when the queue is
full, and `gateway_log_dropped_total` counts them. Spend is different: it is
added to per-key in-memory totals with an atomic add, which cannot fail or
block, and the batcher persists those totals. Money is never dropped.

**Logs.** One JSON line per request through `log/slog`. Headers are logged by
allowlist. No prompts, responses or keys.

**Metrics** (admin port, Prometheus format): `gateway_requests_total`,
`gateway_request_duration_seconds`, `gateway_ttft_seconds`,
`gateway_tokens_total`, `gateway_cost_usd_total`,
`gateway_upstream_errors_total`, `gateway_circuit_state`,
`gateway_inflight_requests`, `gateway_inflight_body_bytes`,
`gateway_log_dropped_total`. Labels are provider, model, route and status
class. Key id is never a label: one time series per key would grow without
bound. Per-key detail lives in SQLite.

**Traces.** OpenTelemetry spans with GenAI attribute names, optional, off by
default, after v1 unless needed sooner.

## 14. Security

*Learn: [12](../learn/12-security.md).*

- **SSRF.** A gateway makes outbound requests on demand, so every outbound
  request is restricted. Base URLs come only from `gateway.yaml`. A custom
  `net.Dialer` `Control` function checks the resolved IP at connect time and
  refuses loopback, link-local (including `169.254.0.0/16`, the cloud metadata
  range), private, CGNAT and multicast addresses, and their IPv6 equivalents.
  Checking at connect time defeats DNS rebinding. A provider on a private
  network needs `allow_private: true`.
- **Image URLs.** v1 does not fetch images on behalf of clients. Providers
  that accept URLs receive the URL; providers that need bytes receive bytes
  only if the client sent bytes.
- **Headers.** Client headers are forwarded by allowlist (`content-type`,
  `accept`, and provider-specific ones such as `anthropic-version` and
  `anthropic-beta` in passthrough). The client's `Authorization`, cookies,
  `Host` and hop-by-hop headers are never forwarded. Provider rate-limit
  headers are not returned to clients unless configured.
- **Limits.** Bodies capped per key with `http.MaxBytesReader` (25 MB
  default, 413 beyond). A global cap on in-flight body bytes (512 MB default)
  returns 503 instead of letting memory climb. `ReadHeaderTimeout`,
  `IdleTimeout`, `MaxHeaderBytes` are set on both servers.
- **Error bodies.** On unified routes, upstream errors are normalized, not
  echoed, because some include request details.
- **Transport.** TLS is terminated by a reverse proxy in front. The admin port
  binds to `127.0.0.1` by default.

## 15. Code layout

```
tiny-ai-gateway/
  cmd/
    gateway/           flags with TINYGW_* env overrides, start, signals, `keys` subcommand
    mockllm/           mock provider for tests and benchmarks (M0)
  internal/
    server/            http.Server setup, the route table, middleware
    config/            parse, validate, compile to Snapshot; reload
    auth/              virtual key parsing, hashing, lookup
    schema/            canonical types; imports nothing else in this module
    edge/openai/       decode OpenAI requests, encode responses and SSE chunks
    provider/          Adapter interface, registry
      openaicompat/
      anthropic/
      gemini/
    sse/               incremental SSE reader and writer (fuzzed)
    upstream/          shared transports, SSRF-safe dialer, timeouts
    passthrough/       native-route proxy: peek, auth swap, usage tap
    router/            alias to deployments, load balancing, fallback chain
    reliability/       retry budget, backoff, circuit breaker, cooldowns
    ratelimit/         GCRA buckets, reservations
    usage/             token accounting, price table, cost, async writer
    telemetry/         slog setup, metrics, bounded queues
    secret/            Secret type, env: and file: resolvers
  db/
    db.go              Open (WAL pragmas on the DSN), RunMigrations
    migrations/        NNN-name.sql, embedded
    queries/           sqlc input
    dbgen/             sqlc output
  web/                 embedded admin UI (M10)
  test/
    conformance/       official SDK suites
    load/              k6 and oha scripts
  docs/                PRD.md, DESIGN.md, adr/
  learn/               the course, the journal, the research
  gateway.example.yaml
  Dockerfile  Makefile  AGENTS.md
```

Module path: `github.com/ashiknesin/tiny-ai-gateway`.

What is borrowed from release-hub and what differs:

| Borrowed from release-hub | Different here |
| --- | --- |
| `http.ServeMux` with method patterns; one canonical route table | Two listeners: data and admin |
| `modernc.org/sqlite`, WAL, embedded numbered migrations, sqlc | SQLite is written only by a background batcher |
| Flags with environment overrides | Topology in a hot-reloaded YAML file |
| `Options` struct injected into `New` | `internal/` packages per concept instead of one `srv` package |
| Multi-stage Dockerfile, `CGO_ENABLED=0`, `/health` | Distroless or scratch runtime image |
| React UI embedded with `go:embed` | UI arrives at M10; the gateway works without it |
| `log/slog` | One JSON line per request with a fixed field set |

Dependencies (ADR-0013): the standard library on the request path, plus
`modernc.org/sqlite`, a YAML parser and the Prometheus client. sqlc is a build
tool, not a runtime dependency.

## 16. Build plan

Each milestone ends with something runnable, a test that proves it, a `learn/`
chapter, and any ADRs it forced. The next one does not start until the current
one's numbers are measured.

| # | Milestone | Done when | Teaches |
| --- | --- | --- | --- |
| M0 | Mock LLM and benchmark harness | `mockllm` streams OpenAI-style SSE with configurable TTFT, tokens per second and errors; load scripts report p50, p99 and RSS against the mock directly | SSE on the wire; honest latency measurement; the baseline |
| M1 | Transparent proxy to one OpenAI-compatible upstream | `/v1/chat/completions` forwards with the real key injected; streams flush per event; a client disconnect cancels upstream; overhead measured | `net/http` server and client, pooling, flushing, cancellation, timeouts |
| M2 | Config, virtual keys, passthrough routes | YAML snapshot with hot reload; keys in SQLite with a `keys` CLI; `/openai`, `/anthropic`, `/gemini`, `/p/{provider}` passthrough with auth swap; unknown key 401, disallowed model 403 | Immutable snapshots, `atomic.Pointer`, hashing, reverse proxying |
| M3 | SSE reader, usage and cost | Fuzzed SSE parser (chunking property holds); usage tapped from all three provider families; request log and spend in SQLite through the async writer; JSON request log | Incremental parsing, fuzzing, non-blocking pipelines, SQLite single writer |
| M4 | Canonical schema and Anthropic, non-streaming | OpenAI request in, Anthropic call, OpenAI response out; golden tests from recorded fixtures; errors normalized | Schema design, message merging, tool mapping, golden testing |
| M5 | Streaming translation | Anthropic stream to OpenAI chunks including tool-call deltas and usage; three timeouts; in-stream errors; allocation budget test | Backpressure, borrowed buffers, stream endings |
| M6 | Gemini adapter | Passes the same golden and SDK conformance suites | Whether the abstraction holds |
| M7 | Reliability | Retries with budget and jitter, fallbacks, per-deployment breakers, 429 cooldowns; chaos tests from the mock pass | Failure taxonomy, commit point, state machines |
| M8 | Rate limits and budgets | GCRA per key (rpm, tpm, concurrency) with reserve-then-settle; monthly budgets enforced | Rate-limit algorithms, eventual consistency in accounting |
| M9 | Metrics | Prometheus metrics on the admin port; a stalled sink never blocks; drop counters | Cardinality, proving the hot path never waits |
| M10 | Admin API and UI | Create and revoke keys, browse usage and spend in the embedded UI | Control plane and data plane |
| M11 | Hardening and performance pass | SSRF dialer, header allowlists, body limits, redaction tests; pprof-driven allocation cuts; section 18 targets measured and recorded | Proxy security, profiling, `GOMEMLIMIT` |

The first dogfood point is the end of M2: every app and tool can use the
gateway through passthrough. Usage and cost follow in M3.

After v1, in rough order: exact-match cache, an Anthropic-compatible unified
edge, Bedrock, Vertex and Azure adapters, plugin hooks, and an MCP server like
release-hub's.

## 17. Testing

*Learn: [13](../learn/13-testing.md).*

| Test | Proves | Lives in |
| --- | --- | --- |
| Golden files per adapter | A request and a recorded provider stream translate to exactly the expected bytes | `internal/provider/*/testdata/` |
| Fuzzing | The SSE parser never panics or grows without bound; splitting a stream at any byte yields the same events | `internal/sse` |
| SDK conformance | The official OpenAI and Anthropic SDKs work against the gateway, including error classes and mid-stream errors | `test/conformance` |
| Chaos from the mock | Slow first token, stalled stream, truncated stream, 429, 529 and connection resets are each handled as designed | `cmd/mockllm` plus Go tests |
| Load and soak | Overhead, added TTFT and RSS stay inside the targets; goroutine count returns to baseline | `test/load` |

Golden cases are folders:

```
internal/provider/anthropic/testdata/tool_call_streaming/
  in.openai.json        request from the client
  want.upstream.json    exact request the gateway must send
  upstream.sse          recorded provider stream
  want.client.sse       exact OpenAI-format stream the gateway must emit
  want.usage.json       usage the gateway must extract
```

Fixtures are recorded once from real providers with keys scrubbed, then
replayed through a fake transport, so tests are fast, free and deterministic.

## 18. Performance and memory

*Learn: [11](../learn/11-performance-and-memory.md).*

| Metric | Target |
| --- | --- |
| Idle RSS | 20 MB or less |
| Memory per in-flight stream, excluding the request body | 64 KB or less |
| RSS at 1,000 concurrent streams (mock upstream, 4 KB prompts) | 150 MB or less |
| Added latency, non-streaming, p50 / p99 at 1,000 RPS on 2 vCPU | 0.3 ms / 2 ms |
| Added TTFT, p99 | 1 ms or less |
| Throughput against a zero-latency mock on 2 vCPU | 5,000 RPS or more |
| Cold start to first 200 | 200 ms or less |
| Docker image | 30 MB or less |

How the design aims at them:

- **Memory is concurrency times per-stream cost, plus bodies.** Request bodies
  are the dominant term. A body is kept only while a retry is still possible
  (until the first byte out), then released. Passthrough without retries
  streams the body straight upstream and never holds it.
- **Connection reuse.** One shared `http.Transport` per upstream host with
  `MaxIdleConnsPerHost` raised from the default of 2, HTTP/2 where the
  provider offers it.
- **Buffer pools.** `sync.Pool` in size classes for read and encode buffers.
  Oversized buffers are not returned to the pool.
- **Lazy JSON.** Passthrough reads two fields. OpenAI-compatible unified
  requests decode large fields as `json.RawMessage`. Only translated providers
  need a full decode.
- **GC.** `GOMEMLIMIT` at 80 to 90% of the container limit, `GOGC` at its
  default. No large, long-lived, pointer-heavy heap.
- **Measurement.** Always against `mockllm`, at a fixed request rate, as the
  difference between "direct to mock" and "through the gateway".

## 19. Departures from the research

The design follows the
[25 Nov 2026 research](../learn/research/2026-11-25-ai-gateway-first-principles.md)
except where one operator on one server changes the answer.

| Research said | This design | Why |
| --- | --- | --- |
| Passthrough at milestone 11 | Passthrough at M2 | It is the cheapest path and puts all real traffic on the gateway early |
| Usage accounting after reliability | Usage at M3 | Visibility is the second goal, and passthrough needs it at once |
| Bedrock, Vertex and Azure in v1 | After v1 | Three adapters prove the abstraction; the rest add signing and binary framing |
| Org, team and key hierarchy | Keys only | One operator |
| Keys in the YAML file; optional Redis | Keys in SQLite; no Redis | Keys are created at runtime; there is one instance |
| No UI in v1 | Small embedded admin UI at M10 | release-hub already has the pattern, and usage is easier to read on a page |
| Fetch image URLs for providers that need bytes | Not in v1 | It is the riskiest SSRF path and no v1 provider requires it |
| P2C with EWMA load balancing | Weighted random first | A personal gateway rarely has more than two deployments per route |

## 20. Open questions

See [PRD section 11](PRD.md#11-open-questions). Technical ones that remain:

1. **JSON library.** Standard `encoding/json` plus `json.RawMessage` to start.
   Check whether `encoding/json/v2` is stable in the Go version used at M4.
2. **Lazy field reads in passthrough.** Write a small scanner for `model` and
   `stream`, or allow `gjson` as a fourth dependency? Decide at M2 with an ADR.
3. **File watching.** SIGHUP only, or also watch the file (needs `fsnotify` or
   polling)? Polling the file's mtime every few seconds needs no dependency.
4. **Admin auth.** A static admin token is enough until M10. The UI then needs
   a session login.
