# Design: tiny-ai-gateway

| | |
| --- | --- |
| Owner | Ashik Nesin |
| Status | Built (v1), rewritten 19 Dec 2026 (journal). Updated to match the code on 19 Dec 2026 |
| Date | 6 Dec 2026 |
| Related | [PRD.md](PRD.md), [ADRs](adr/README.md), [learn/](../learn/README.md), [research](../learn/research/2026-11-25-ai-gateway-first-principles.md) |

This document says how the gateway is built. The PRD says what it must do and
why. Each ADR says why one choice beat its alternatives. The `learn/` chapters
teach the concepts behind each section; every section below names its chapter.

Numbers marked **[target]** are goals; measured numbers are in section 18.
Where the code and this document disagree, the code wins and this document
has a bug: fix it in the same change (AGENTS.md, definition of done).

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
4. **Reliability.** Timeouts, retries, fallbacks and pausing failing
   deployments hide provider failures.

Decisions at a glance:

| Decision | Choice | ADR |
| --- | --- | --- |
| Language and HTTP stack | Go with standard-library `net/http` | [0002](adr/0002-go-and-net-http.md) |
| Deployment shape | One binary, one process, SQLite as the only store | [0003](adr/0003-single-binary-sqlite.md) |
| Internal request shape | OpenAI Chat Completions as the canonical schema | [0004](adr/0004-canonical-schema.md) |
| First thing built | Native passthrough routes, then translation | [0005](adr/0005-passthrough-first.md) |
| Configuration | Everything in SQLite, edited on the admin page; one immutable snapshot; YAML only for import and export | [0006](adr/0006-config-and-snapshot.md), [0021](adr/0021-config-in-sqlite.md) |
| Provider keys at rest | `env:`/`file:` references by default; a pasted key is stored AES-GCM encrypted with `TINY_AIGW_SECRET_KEY`, which `serve` requires | [0022](adr/0022-provider-keys-at-rest.md), [0025](adr/0025-master-key-required.md) |
| Virtual keys | `tgw_<id>_<secret>`, stored as SHA-256 | [0007](adr/0007-virtual-keys.md) |
| Streaming | Hand-written SSE parser, one read-translate-write loop | [0008](adr/0008-streaming-loop-and-sse-parser.md) |
| Retries | Only before the first byte reaches the client | [0009](adr/0009-retries-and-breakers.md) |
| Pausing failing providers | Five failures in a row pause a deployment; a 429 or refused key pauses the provider key; no retry budget | [0043](adr/0043-no-retry-budget.md) |
| Rate limits | In-memory GCRA with reserve-then-settle | [0010](adr/0010-rate-limiting.md) |
| Logging and usage | Bounded queues that never block a request | [0011](adr/0011-non-blocking-observability.md) |
| Scope | What v1 leaves out | [0012](adr/0012-v1-scope-cuts.md) |
| Dependencies | Standard library first; tsnet for the tailnet | [0013](adr/0013-dependency-policy.md), [0044](adr/0044-embedded-tailnet-node.md) |
| Tailnet | Optional embedded tsnet node; the tailnet's own machines may call without a key, as the caller Tailnet; optional outbound exit-node routing with direct fallback | [0044](adr/0044-embedded-tailnet-node.md), [0045](adr/0045-keyless-tailnet-caller.md), [0053](adr/0053-tailscale-exit-node.md) |
| Which app called | The `X-App-Name` header, stored as a label | [0046](adr/0046-app-name-header.md) |
| Code layout | Five packages: `llm`, `store`, `gateway`, `tailnet`, `worker` (amended by 0054) | [0048](adr/0048-four-packages.md), [0054](adr/0054-agent-worker-bridge.md) |
| Antigravity workers | Outbound `tiny-ai-worker` speaks ACP to the signed-in CLI; gateway exposes `agent_worker` providers with `tgww_...` worker tokens and `plan` pricing | [0054](adr/0054-agent-worker-bridge.md) |
| Listeners | One port; admin API, UI, metrics and profiler under `/backstage/` | [0026](adr/0026-one-port-admin-under-prefix.md) (supersedes [0014](adr/0014-two-listeners.md)) |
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
  C[Your apps and tools<br/>OpenAI SDK, Anthropic SDK, Claude Code] -->|virtual key, public port| E
  T[Your machines on the tailnet] -->|key, or none: WhoIs| E

  subgraph GW[tiny-ai-gateway: one Go process]
    direction TB
    E[Edge<br/>request id, body cap, key or tailnet caller, rate limit] --> R[Router<br/>alias to deployment, skip paused ones, fallback]
    R --> A[Adapter or passthrough<br/>translate, or swap auth only]
    A --> U[Upstream client and stream loop<br/>pooled conns, timeouts, read-translate-write-flush]
    S[Config snapshot<br/>config + keys from SQLite<br/>immutable, atomic swap] -.read-only.-> E
    S -.-> R
    S -.-> A
    L[Live state<br/>rate buckets, deployment and key health, spend] <--> R
    U -->|non-blocking send| Q[(Usage queue<br/>bounded)]
  end

  U <-->|real provider key| P[LLM providers<br/>OpenAI-compatible, Anthropic, Gemini]
  U <-->|SSE control + NDJSON job events| W[tiny-ai-worker<br/>dial out, separate machine]
  W <-->|ACP over stdio| CLI[agy acp --stdio<br/>signed-in CLI]
  Q -->|batched insert| DB[(SQLite<br/>keys, request log, spend, worker tokens)]
  DB -.keys on load and change.-> S
```

There are two planes in one process:

- The **data plane** is the request path: the four boxes on the left. It reads
  only memory.
- The **control plane** is everything that decides what the data plane does:
  the config and keys tables in SQLite, the admin page and the CLI. It produces
  a new snapshot; the data plane picks it up with one pointer load.

The process listens on one port (ADR-0026, default `:8080`). LLM traffic uses
`/v1/*` and `/{provider}/*`; the admin API, UI, metrics and profiler live
under `/backstage/`, behind the admin token.

When the tailnet node is on (ADR-0044), the same handler is also served on
the tailnet: `http://tiny-ai-gateway/` (port 80) and, when the tailnet has
HTTPS certificates, `https://tiny-ai-gateway.<tailnet>.ts.net/` (port 443).
Requests that arrive that way are marked, and only they may run without a key
(section 10).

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
  Note over G: route: "smart" -> candidates, skip paused deployments and keys, pick one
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

Routes marked *admin* are served under `/backstage/`: `Server.Handler` cuts the
prefix off and hands them to the admin route table, so `/api/keys` below is
`/backstage/api/keys` on the wire. `/backstage` and `/` redirect to `/backstage/`.

| Route | Side | Purpose |
| --- | --- | --- |
| `POST /v1/chat/completions` | data | Unified mode. OpenAI-shaped request, any provider, streaming or not. |
| `POST /v1/messages` | data | Unified mode in Anthropic's format (ADR-0019), for Claude Code and the Anthropic SDKs. Any provider; Anthropic models get the body forwarded unchanged. Errors use Anthropic's error shape. |
| `POST /v1/embeddings` | data | Unified embeddings for OpenAI-compatible upstreams. |
| `POST /v1/messages/count_tokens` | data | Token count for Claude Code and the Anthropic SDKs: forwarded to the provider for a model called in Anthropic's format (an `anthropic` provider, or a `quirks.messages_models` model, ADR-0057), otherwise an estimate (about four bytes per token). Not logged or billed. |
| `GET /v1/models` | data | Routes and models the calling key may use, the names on its allowlist, then `provider/model` for every model each enabled provider serves: the provider's own model list (cached 10 minutes, 3 s timeout, a failure remembered for a minute) merged with the pricing catalog. Other `provider/model` names work too. Models of a disabled provider (one with a `problem`, section 8) are left out. Each entry carries what the gateway knows, each field left out when unknown (ADR-0041): `format` (the provider's wire format: `openai`, `anthropic`, `gemini`), `upstream` (first target's `provider/model`), `context_length` and `max_output_tokens` (the smallest across a route's targets and fallbacks), `reasoning` and `input_modalities` (only if every target has them and the config did not turn them off), `pricing` (USD per million tokens: configured, else list price). |
| `/v1/*` (anything else) | data | 405 for a known path with the wrong method, otherwise 404 naming the four unified routes and the passthrough prefix. Without it, `/v1/responses` would be read as a provider named `v1`. |
| `/{provider}/*` | data | Passthrough to that provider's own API: `/openai/v1/...` (Responses API included), `/anthropic/v1/messages` (Claude Code, Anthropic SDK), `/gemini/v1beta/...`, `/openrouter/v1/...`, or any configured provider's name (ADR-0018). A path name can also be an alias that `passthrough:` points at another provider (section 8.3). |
| `GET /health` | data, admin | Liveness check (`/health` and `/backstage/health`). |
| `GET /*` | admin | The admin UI (ADR-0024): any path the rows below do not claim gets the built React app, so its own routes (`/requests`, `/settings/keys`) survive a reload. |
| `/api/*` | admin | Keys (`PUT /api/keys/{id}` edits name, models, limits and budget, keeping the secret, ADR-0038; `PATCH /api/keys/{id}` turns body storage on or off), usage summary (`GET /api/usage?since=&group=`, group by `model`, `key`, `provider`, `route`, `app`, `machine` or `day`), recent requests (`GET /api/requests?limit=&key=&app=&client=&since=`, ADR-0031), a request's stored bodies (`GET /api/requests/{id}/body`, ADR-0028), running config with deployment and provider key health, reload. |
| `GET /api/tailnet`, `PUT /api/tailnet` | admin | The tailnet node's state (off, starting, needs_login with the login link, running with its name, tailnet and addresses, error), live outbound exit-node status (`active_path`, active peer, fallback reason, discovered exit nodes), and the Tailnet caller's spend; `PUT` saves Settings > Tailnet alone (ADR-0044, ADR-0045, ADR-0053). |
| `/api/config/...` | admin | Edit the stored config: `GET all`, `GET export` (YAML), `PUT`/`DELETE` `providers/{name}`, `models/{name}`, `routes/{name}`, `PUT settings`, `GET providers/{name}/models` (the provider's own model list with list prices, or models.dev's when the provider cannot be asked; ADR-0039), `POST models/{name}/test` (one tiny request as the built-in `admin` identity, logged and priced like any other, with a throwaway health record so a test never pauses a deployment). Every change carries the version it was based on (section 8). |
| `GET /metrics` | admin | Prometheus metrics. |
| `/debug/pprof/*` | admin | Go profiler. |

The unified API accepts three kinds of model name: a saved route,
a saved model, or `provider/model` (for example
`anthropic/claude-sonnet-4-5`), which needs no configuration. On
`/v1/messages` only, a bare name that matches none of these means
`anthropic/<name>`, so Claude Code's default model names work.

For passthrough, the client's path is appended to the provider's base URL.
When the base URL already ends with the path's first segment
(`https://api.openai.com/v1` and `v1/chat/completions`), the duplicate is
dropped, so each SDK's usual base path works.

**Client authentication.** `Authorization: Bearer tgw_...` everywhere.
Passthrough routes also accept the virtual key in the provider's own header
(`x-api-key` for Anthropic, `x-goog-api-key` for Gemini), so a native SDK
works by changing only its base URL and key. On the tailnet listener a
request with no key at all may run as the caller Tailnet (section 10).

**Naming the app.** A client may send `X-App-Name: <name>` (ADR-0046). It is
cleaned (control characters removed, trimmed, at most 100 characters) and
stored in the request log's `app` column, a label for filtering and grouping
only.

**Errors.** Unified routes return the OpenAI error shape
(`{"error":{"message","type","param","code"}}`) so SDKs raise their normal
exception classes. Passthrough routes return the provider's error body
unchanged; errors raised by the gateway itself on a passthrough route (401,
429) use that provider's error shape. On unified routes a provider's 401 or
403 (the operator's provider key is wrong) becomes 502 with type
`upstream_auth`, so the client is not told its own key is wrong (ADR-0023).
Errors the gateway writes itself say what would work: an unknown model lists
the providers and configured names; a key error says gateway keys start with
`tgw_`; a paused route says it is tried again shortly.

**Response headers added by the gateway.** `X-Gateway-Request-Id` on every
response; on unified responses also `X-Gateway-Provider` (on errors too: it
says who failed), `X-Gateway-Model` (the provider's name for the model) and,
when a provider cannot honour a parameter, `X-Gateway-Dropped-Params`.
A refusal that retrying cannot fix (a spent budget, a bad or revoked key, a
model the key may not use, a disabled provider) also carries
`x-should-retry: false`, which OpenAI's and Anthropic's SDKs obey over their
own rule of retrying every 429 and 5xx.

**The model name in a response.** The `model` field of a response echoes the
name the client sent (a route, a model, or `provider/model`), forwarded or
translated, streamed or not, so a client that checks it is not surprised by
the upstream name. The upstream name is in `X-Gateway-Model`.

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

The canonical types live in `internal/llm` (`types.go`), a package that
imports nothing else from the module. They follow OpenAI Chat Completions, as Go types, with additions for
what other providers can express (cache breakpoints, thinking blocks).

The real types are in `internal/llm/types.go`. In outline:

- `ChatRequest`: model, messages, tools, tool choice, sampling parameters,
  `Stream`, `IncludeUsage`, `ReasoningEffort`, plus `Fields` (the top-level
  keys the client sent, to report dropped ones), `Format` (the client's
  format: OpenAI or Anthropic), `Raw` (the original body, forwarded almost
  unchanged when the provider speaks the client's format) and `Beta` (the
  client's `anthropic-beta` header).
- `Message`: role, `Parts` (text or image), `ToolCalls`, `ToolCallID`.
- `StreamEvent`: one of `EvRaw` (an upstream event already in the client's
  format, with its SSE event `Name` if it has one),
  `EvText`, `EvReasoning`, `EvToolStart`, `EvToolArgs`, `EvUsage`,
  `EvFinish`, `EvError`. `Data` is borrowed from the decoder and valid until
  the next call.
- `Usage`: `Input` includes cached and cache-write tokens; `Output` includes
  reasoning tokens. Each adapter normalizes to this.
- `UpstreamError` with an `ErrClass` (`rate_limited`, `unavailable`,
  `timeout`, `context_length_exceeded`, ...) that decides retries.

Tool-call arguments stay raw JSON bytes. The gateway never needs to understand
them, only to move them between a JSON string (OpenAI) and a JSON object
(Anthropic, Gemini).

### 6.3 Adapter interface

```go
// internal/llm/provider.go
type Adapter interface {
    Chat(ctx context.Context, m *Model, key string, req *ChatRequest) (*http.Request, []string /*dropped*/, error)
    ParseChat(body []byte) (*ChatResponse, error)
    Stream(body io.Reader, req *ChatRequest) Decoder
    Embeddings(ctx context.Context, m *Model, key string, body []byte) (*http.Request, error)
    ParseEmbeddings(body []byte, model string, inputBytes int) ([]byte, Usage, error)
    Authorize(h http.Header, key string)   // passthrough: set the provider's credential
    ParseError(status int, h http.Header, body []byte) *UpstreamError
}

type Decoder interface {
    Next() (StreamEvent, error) // io.EOF after the end; ErrTruncated if it ended early
}
```

`llm.Model` is what an adapter needs of a model (base URL, upstream name,
reasoning settings); the gateway builds it from its config. The provider key
reaches the adapter as a plain string, revealed from the gateway's `Secret`
only for the call. Capabilities live in config (`caps:` per model), not in
the adapter. The client side is separate: it parses the client's format into
the canonical request and consumes `StreamEvent`s to write the client's
format back. There are two: OpenAI chunks (`openai_request.go`,
`openai_response.go`) and Anthropic Messages events (`messages.go`,
ADR-0019).

Each request carries its client format. When the provider speaks the same
one, adapters forward the body and events as they are (`EvRaw`) instead of
translating: OpenAI to OpenAI-compatible, Anthropic to Anthropic. Every
other pair goes through the canonical schema.

| Client format | Provider | What happens |
| --- | --- | --- |
| OpenAI | OpenAI-compatible | Forwarded; model swapped, `include_usage` added |
| OpenAI | Anthropic, Gemini | Translated both ways |
| Anthropic | Anthropic | Forwarded; model swapped, `anthropic-beta` passed on |
| Anthropic | OpenAI-compatible, Gemini | Translated both ways; reasoning and Anthropic-only fields dropped and listed |

| Adapter | File | Covers |
| --- | --- | --- |
| `OpenAI` | `internal/llm/openai.go` | OpenAI, OpenRouter, and any OpenAI-compatible server (Groq, vLLM, Ollama, ...) |
| `Anthropic` | `internal/llm/anthropic.go` | Anthropic Messages API |
| `Gemini` | `internal/llm/gemini.go` | Gemini AI Studio, including embeddings |
| `Worker` | `internal/llm/worker.go` | `agent_worker` providers backed by `tiny-ai-worker` (Antigravity CLI over ACP); text only, no client tools |
| Bedrock, Vertex, Azure | not built | AWS event-stream framing, SigV4, OAuth refresh: after v1 |

An OpenAI-compatible provider needs no code, only config, with two known
quirks:

- `quirks: {no_stream_options: true}` for servers that reject
  `stream_options`;
- `quirks: {messages_models: [claude-sonnet-5-6, "claude-*"]}` for a hosted
  gateway that serves some models only on its Anthropic-format
  `/v1/messages` (ADR-0055). A model that matches is called with the
  Anthropic adapter at the base URL without its trailing `/v1`, keeping the
  provider's bearer key. `Model.kind()` in `internal/gateway/snapshot.go`
  is the format a model is called in; it is the provider's kind otherwise.
  The entries that are names (not prefixes) are listed by `GET /v1/models`.

An upstream error whose body is plain text, not JSON, reaches the client
as the error message (`plainText` in `internal/llm/provider.go`).

When an adapter builds a request (it does not when it forwards one in the
client's own format), it also leaves out what the named model rejects
(ADR-0056): `temperature`, `top_p`, thinking budgets and forced
`tool_choice` for newer Claude models (`parseClaudeModel` in
`internal/llm/anthropic.go`), and `max_tokens` in favour of
`max_completion_tokens` for OpenAI's o-series and gpt-5 and later
(`needsMaxCompletionTokens` in `internal/llm/openai.go`). Each one is
listed in `X-Gateway-Dropped-Params`.

### 6.4 Worker-backed models (Antigravity)

A provider of kind `agent_worker` (ADR-0054) has no base URL and no API key.
`internal/llm/worker.go` turns a canonical chat request into a `WorkerJob`
(text messages, system text, optional reasoning effort and max tokens) and
turns the worker's event stream (`start`, `delta`, `reasoning_delta`,
`usage`, `finish`, `error`) back into canonical stream events. Images and
client-side tools are rejected as `bad_request`.

`cmd/tiny-ai-worker` runs on the machine with the signed-in Antigravity CLI.
It spawns `agy acp --stdio`, speaks ACP JSON-RPC over stdio, and dials out to
the gateway's `/backstage/workers/...` endpoints (no inbound port): register,
an SSE control stream for job and cancel commands, heartbeats, and one
streaming NDJSON upload per job. The gateway accepts a dedicated hashed,
revocable worker token (`tgww_...`), keeps online workers in an in-memory
registry (`internal/gateway/workers.go`), and models the worker as an
`http.RoundTripper` (`workerTransport`) in the client pool so routes, retries,
fallbacks and the first-byte commit point are unchanged. `RoundTrip` waits
for the worker's `start` event before returning headers, so failures before
`start` are retryable; `cancel` commands are pushed on the SSE stream when the
client disconnects.

One ACP session serves one prompt; prior turns are flattened into a transcript
and system text uses ACP's `systemPrompt.append` when advertised. Defaults:
ACP `default` mode (ordinary answers; `plan` is opt-in and returns an
implementation-plan artifact), tool permissions cancelled unless
`-allow-tools`, read-only workspace-confined file reads (1 MiB cap), bounded
concurrency, timeouts and queues. Tokens reported by ACP `turnUsage` are
recorded; cost is `price_source = "plan"`, `cost_usd = 0` (subscription plan,
not metered API).
Tests use a fake ACP server and an httptest gateway (`internal/worker`), plus
gateway token/registry/transport/full-flow tests (`internal/gateway/workers_test.go`).

### 6.5 When a provider cannot do what was asked

| Situation | Policy | Example |
| --- | --- | --- |
| Hard capability missing | Remove that deployment from the candidates; 400 if none remain | An image request never goes to a text-only model |
| Soft capability with an emulation | Not built in v1: the parameter is dropped and listed (next row) | `response_format` on Anthropic |
| Parameter unsupported | Drop it and list it in `X-Gateway-Dropped-Params` | `logit_bias`, `seed` |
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
  or three. `internal/llm/sse.go` is a hand-written incremental reader that keeps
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
| Response headers | A provider that is down or not accepting work | 60 s | A timer from send to headers; dial and TLS have their own (10 s) |
| Idle gap | A stalled stream; pings count as activity | 90 s | A timer reset on every upstream read |
| Total | A request that never ends | 10 min | A timer for the whole exchange |

All three cancel one context with `context.WithCancelCause`, each with its
own cause, so the error says which limit fired
(`internal/llm/watch.go`). Each is configurable per provider and per
model under `timeouts:`.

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

Configuration lives in SQLite (ADR-0021). The admin page is where it is
edited; a YAML file is only an import and export format.

| What | Where | Changed by |
| --- | --- | --- |
| Built-in providers (OpenAI, Anthropic, Gemini, OpenRouter) | Enabled by their key variable, e.g. `ANTHROPIC_API_KEY` (ADR-0018) | The deploy platform |
| Other providers, models, prices, routes, default limits | SQLite, table `config` | The admin page, or `config import`; reload when `config_meta.version` changes (polled every second) or on SIGHUP |
| Provider API keys | References `env:NAME`, `file:/path` (or `value:...` for tests); or pasted and stored as `enc:...` (ADR-0022) | The deploy platform, or the admin page |
| Virtual keys and their limits and budgets | SQLite, table `keys` | The admin page or the CLI |
| Request log and spend | SQLite | The gateway itself |
| Process settings (ports, paths) | Flags with `TINY_AIGW_*` environment overrides | The deploy platform |
| Tailnet node, exit node, and keyless access | SQLite settings (`tailnet:`); `TINY_AIGW_TAILSCALE=1` forces the node on, `TINY_AIGW_TAILSCALE_EXIT_NODE` overrides `tailnet.exit_node`, `TS_AUTHKEY` logs it in; node state in `TINY_AIGW_TAILSCALE_DIR` (default `tailscale/` next to the database) | The admin page (Settings > Tailnet), or the deploy platform |
| The master key for stored provider keys | `TINY_AIGW_SECRET_KEY` environment variable only, no flag (ADR-0022); `serve` does not start without it (ADR-0025) | The deploy platform |

**Changing the config.** Every edit, from the admin page or the CLI, goes
through `State.Change` in `internal/gateway/state.go`:

1. Load the stored config into a `File` in memory.
2. Check that the stored version is the one the editor read. If not, 409.
3. Apply the edit to the in-memory `File`.
4. Build a snapshot from it (section 8.1). If that fails, 422 with every
   error; nothing is written.
5. Save all rows and bump `config_meta.version` in one transaction. The
   `UPDATE ... WHERE version = ?` is the real check: if another writer got
   there first, it changes no row and the answer is 409.
6. Swap in the snapshot that was built in step 4.

This is optimistic concurrency: no lock is held while a person thinks, and a
lost update is impossible. Deleting a provider, model or route that something
still uses is refused, with the users named.

**First start.** With an empty config (version 0), a YAML file given by
`-config` or `TINY_AIGW_CONFIG` is imported once and its path recorded in
`config_meta.imported_from`. After that the file is not read; a warning is
logged if it is still configured. With no file and no saved config, the
gateway starts from the built-in catalog alone.

**A provider whose key cannot be read is disabled, not fatal.** When a key
reference cannot be resolved (an `env:` variable that is not set, an `enc:`
value the current secret key cannot decrypt), the snapshot still builds: the
provider gets a `problem` saying why (for example `nokey is disabled:
TINY_AIGW_TEST_UNSET_KEY is not set`), its unreadable keys are left out, and
if none is left it has no deployments. The admin page shows the problem,
`check` prints it and fails, `/v1/models` leaves the provider out, and a
request to it gets a 503 carrying the problem, `X-Gateway-Provider` and
`x-should-retry: false` (it cannot work until the config changes). One bad
key no longer stops the gateway or blocks edits elsewhere.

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
the snapshot, swap. The admin API rebuilds at once; the CLI writes SQLite and
the running gateway notices within a second (it polls a cheap version query).
The code is `internal/gateway`: `config*.go`, `snapshot.go` and `state.go`.

### 8.2 State that outlives a snapshot

Rate-limit buckets, deployment and key health, spend totals, WhoIs answers and
connection pools live outside the snapshot, in registries keyed by stable ids
(key id, deployment id, provider key id). A new snapshot looks them up by id. If they lived
inside the snapshot, every reload would reset every limit, which is a bypass.

### 8.3 Example

The import and export format (`config export`, `config import FILE`, the
admin page's Export button). The database holds the same structure as JSON
rows.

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
    price: { input_per_mtok: 0, output_per_mtok: 0 }   # 0 = use models.dev's list price (ADR-0027)
    timeouts: { headers: 30s, idle: 90s, total: 10m }

routes:
  smart:
    deployments:
      - { model: claude-sonnet, weight: 1 }
    retry: { max_attempts: 3, backoff_base: 200ms, backoff_max: 2s }
    fallback: [fast]
    fallback_on: [rate_limited, unavailable]   # any of: rate_limited, unavailable, timeout,
                                               # connect, upstream_auth, context_length_exceeded

defaults:
  key_limits: { rpm: 600, tpm: 200000, concurrency: 50, max_body_bytes: 25MB }
  request_retention_days: 30
  body_retention_days: 7        # stored bodies (ADR-0028)

tailnet:                        # optional (ADR-0044, ADR-0045, ADR-0053); also Settings > Tailnet
  enabled: true                 # run the tsnet node
  keyless: true                 # the tailnet's own machines may call without a key
  exit_node: auto               # optional outbound exit node: "", "auto", hostname, DNS name, IP, or node ID
  allow: [100.64.0.0/10]        # IPs or CIDR prefixes; deny wins
  deny: []
  models: [smart]               # the Tailnet caller's allowlist; empty = every model
  budget_usd_month: 20          # its monthly budget; rpm, tpm, concurrency too
  log_bodies: false             # store keyless calls' bodies, like a key's log_bodies

auto_providers: true            # default; false = only the providers listed above
# passthrough:
#   openai: my-azure            # /openai/... goes to a provider named my-azure
```

Two settings that change which providers exist and how passthrough paths
find them (`internal/gateway/catalog.go`, `snapshot.go`):

- `auto_providers` (default `true`): every built-in provider whose key
  variable is set (`OPENAI_API_KEY` and so on) is added even if it is not
  listed. A listed built-in only needs its name; missing fields come from
  the catalog. Set it to `false` to have exactly the providers listed.
- `disabled_providers`: built-in providers that stay off even though
  `auto_providers` is on and their key variable is set. Deleting an
  environment provider on the admin page adds it here; adding it again
  removes it.
- `passthrough`: aliases for `/{provider}/*` paths, such as
  `{openai: ollama}` so that `/openai/...` reaches Ollama. An **alias** here is
  a path name that is not a provider's own name. Without an entry, a path
  name means the provider with that name and nothing else: the gateway never
  picks a stand-in, so a prompt never goes to a provider nobody named for
  it. Naming an unknown provider is a config error.
- A built-in provider (`openai`, `anthropic`, `gemini`, `openrouter`) that is
  not on, because its key variable is not set or it is in
  `disabled_providers`, is still known by name (`Snapshot.Off`). A model,
  route target or request that names it gets the reason ("openai is built in
  but OPENAI_API_KEY is not set", "openai is turned off on the admin page")
  instead of a config error, so one file works with any set of keys. A name
  the gateway does not know at all is still an error.
- A route deployment is a name from `models:` or `provider/model`, the same
  form the unified API takes.

`gateway.example.yaml` in the repository root is a commented version, ready
for `tiny-ai-gateway config import`.

## 9. Data model

*Learn: [09](../learn/09-usage-and-cost.md). ADR: 0003.*

SQLite, opened in WAL mode through `modernc.org/sqlite` (pure Go, so
`CGO_ENABLED=0` builds work). Migrations are numbered SQL files embedded in
the binary, as in release-hub; queries are written by hand (ADR-0016).

```sql
-- Sketch; the real schema is internal/store/migrations/001-base.sql and later.
CREATE TABLE api_keys (
  id                TEXT PRIMARY KEY,        -- short public id, safe to log
  secret_hash       BLOB NOT NULL,           -- SHA-256 of the secret
  name              TEXT NOT NULL,           -- "blog-summarizer", "claude-code-laptop"
  models            TEXT NOT NULL DEFAULT '[]', -- JSON list; empty = all
  rpm               INTEGER,                 -- NULL = default from the settings
  tpm               INTEGER,
  max_concurrency   INTEGER,
  budget_usd_month  REAL,
  log_bodies        INTEGER NOT NULL DEFAULT 0, -- 004: store bodies (ADR-0028)
  created_at        TEXT NOT NULL,
  expires_at        TEXT,
  revoked_at        TEXT
);

CREATE TABLE requests (
  id               TEXT PRIMARY KEY,         -- request id, also sent as X-Gateway-Request-Id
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
  price_source     TEXT NOT NULL DEFAULT '',  -- 003: config | provider | models.dev | none; 0054 adds plan (ADR-0027, ADR-0054)
  usage_estimated  INTEGER NOT NULL DEFAULT 0,
  error_type       TEXT,
  client_cancelled INTEGER NOT NULL DEFAULT 0,
  stream_truncated INTEGER NOT NULL DEFAULT 0,
  app              TEXT NOT NULL DEFAULT '',  -- 006: X-App-Name, cleaned (ADR-0046)
  client           TEXT NOT NULL DEFAULT ''   -- 006: tailnet machine of a keyless call (ADR-0045)
);
CREATE INDEX requests_ts ON requests(ts);
CREATE INDEX requests_key_ts ON requests(key_id, ts);

CREATE TABLE spend (
  key_id TEXT NOT NULL, month TEXT NOT NULL,  -- "2026-12"
  cost_usd REAL NOT NULL, input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  PRIMARY KEY (key_id, month)
);

-- 004-request-bodies.sql: bodies for keys with log_bodies (ADR-0028)
CREATE TABLE request_bodies (
  request_id TEXT PRIMARY KEY, ts TEXT NOT NULL, key_id TEXT NOT NULL,
  request    TEXT NOT NULL,   -- as the client sent it, whole (ADR-0032)
  response   TEXT NOT NULL,   -- as the client received it, at most 32 MiB
  request_truncated INTEGER NOT NULL DEFAULT 0, response_truncated INTEGER NOT NULL DEFAULT 0,
  encoding   TEXT NOT NULL DEFAULT ''  -- 005: 'gzip' = both bodies gzip-compressed (ADR-0034)
);

-- 002-config.sql: the config itself (ADR-0021)
CREATE TABLE config (
  kind     TEXT NOT NULL,     -- provider | model | route | settings
  name     TEXT NOT NULL,
  position INTEGER NOT NULL,  -- keeps the editor's order
  body     TEXT NOT NULL,     -- JSON of the File piece
  PRIMARY KEY (kind, name)
);
CREATE TABLE config_meta (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  version       INTEGER NOT NULL,  -- bumped by every save; 0 = never saved
  updated_at    TEXT,
  imported_from TEXT               -- the YAML file imported on first start
);

-- 007-worker-tokens.sql: worker credentials (ADR-0054)
CREATE TABLE worker_tokens (
  id          TEXT PRIMARY KEY,   -- short public id
  secret_hash BLOB NOT NULL,      -- SHA-256 of the tgww_ secret
  name        TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  revoked_at  TEXT
);
```

Rules:

- **No request reads or writes SQLite on the hot path.** Keys are served from
  the snapshot. Budgets are checked against in-memory totals loaded from
  `spend` at startup.
- **One writer.** A single background goroutine inserts request rows and
  upserts spend, in one transaction per batch (every second or every 500
  rows). SQLite allows one writer at a time, so one goroutine matches it.
- **Retention.** An hourly job deletes `requests` older than
  `request_retention_days` and `request_bodies` older than
  `body_retention_days` (never longer than the requests). `spend` is kept
  forever; it is tiny.

## 10. Auth and virtual keys

*Learn: [06](../learn/06-auth-and-virtual-keys.md). ADR: 0007.*

Key format: `tgw_<keyid>_<secret>`.

- `keyid` is 8 base62 characters, public, used for lookup and in logs.
- `secret` is 43 base62 characters from `crypto/rand` (about 256 bits),
  drawn with rejection sampling so every character is equally likely.
- Only `SHA-256(secret)` is stored. The secret has 256 bits of entropy, so a
  fast hash is safe; bcrypt or Argon2 exist to protect guessable passwords and
  would add milliseconds per request.
- Lookup is by `keyid` in the snapshot map. The hash comparison uses
  `subtle.ConstantTimeCompare` so timing does not reveal how many bytes
  matched.
- The `tgw_` prefix lets secret scanners find leaked keys.

Provider keys are `Secret` values (`internal/gateway/secret.go`) whose `String()` and `MarshalJSON()`
return `***`, so a stray log of a config struct cannot leak them. Several keys
per provider are allowed, with weights, for rate-limit headroom and rotation.

**Signing in to the admin side.** The admin API is protected by an admin
token: the value of the `TINY_AIGW_ADMIN_TOKEN` environment variable, sent as
`Authorization: Bearer <token>` (compared in constant time; a wrong or
missing token gets 401). The admin page asks for it once and keeps it.
`serve` warns if it is shorter than 16 characters. Without a token set, the
admin API answers only requests from this machine (403 otherwise): a
loopback address, a loopback `Host`, and no forwarding header (`Forwarded`, `X-Forwarded-For`,
`X-Forwarded-Host`, `X-Real-IP`), because a reverse proxy on the same machine
connects from loopback. Only `/backstage/api/`, `/backstage/metrics` and
`/backstage/debug/` are guarded; the UI's files hold nothing secret. The UI checks the token
with `GET /backstage/api/keys`, asks for it only when that answers 401, and keeps it in
the browser's local storage.

**Worker tokens** (ADR-0054) are separate: `tgww_<id>_<secret>`, stored as
SHA-256 in `worker_tokens`, created/revoked with `tiny-ai-gateway workers
create|list|revoke` or on the Providers page. They authenticate only
`/backstage/workers/...` (register, SSE control, heartbeat, job event upload),
never `/backstage/api/...` or `/v1/*`; the admin token is not accepted on
worker endpoints. Revoking a token closes its worker's control streams and
fails its jobs. The worker registry itself is in memory and rebuilt as
workers reconnect with backoff.

**Keyless calls from the tailnet** (ADR-0045). A request that arrives on the
tailnet listener with no key is let in as the built-in caller `Tailnet` (id
`tailnet`) when keyless access is on, the caller's address passes the allow
and deny lists (deny wins), and the tailnet's WhoIs says the address belongs
to a machine of this tailnet: not shared in from another tailnet
(`Node.Sharer` is zero, `Hostinfo.ShareeNode` false) and named under this
tailnet's MagicDNS suffix. Otherwise the answer is 403 saying why (401 when
keyless access is off). The Tailnet caller has its own models allowlist,
limits and monthly budget (blank means the gateway default) and its own spend
under `tailnet`. The machine's short name, plus the owner's login for a
machine that is not tagged, goes into the request log's `client` column.

Two rules hold on every listener: a request that sends a key is checked as
that key; when keyless access is enabled on the tailnet listener, a missing,
blank, or invalid key falls through to the `Tailnet` caller (ADR-0051). The public port never runs a
request without a key. WhoIs answers are cached 30 seconds per IP address
(`whoisCache`, `internal/gateway/tailnet.go`); the node itself is
`internal/tailnet` (ADR-0044).

**The admin page** (`web/`, ADR-0024) is the main way to set the gateway up.
It is a React app built like release-hub's (the groot UI kit, React Query),
compiled by `make web` into `web/dist`, embedded by `web/embed.go` and served
by `internal/gateway/spa.go`. The top bar links Overview, Requests,
Providers, Models, Routes, Keys, Connect and Status; Settings holds Limits
and defaults, Tailnet, Backup and Appearance (`/settings/<id>`). Until a
provider, a key and a first request exist, its Overview page shows a
three-step checklist. "Add provider" offers presets (the built-in providers
need only a key; Ollama and LM Studio fill in their local URL). The Connect
page (ADR-0029) has setup steps per coding agent (Claude Code, Pi, OpenCode,
Kilo Code, Hermes, Copilot, Cline, Roo Code, Aider, and "Other" for any
OpenAI- or Anthropic-compatible app), defined as plain data in
`web/src/lib/agents.ts`. Its snippets use the page's own origin (the page is
served by the gateway, so that is the address clients use too), a model from
the config, and a `<your-gateway-key>` placeholder (ADR-0030). Each agent
shows its official logo. A new key is shown once, with the same picker filled
in with the real secret. Overview and Requests refresh every 5 seconds and
can be grouped and filtered by app and machine. Settings > Tailnet shows the
node's state (with the login link while it waits for one) and edits who may
call without a key. The playground was removed (ADR-0047).

## 11. Reliability

*Learn: [07](../learn/07-reliability.md). ADR: 0009, 0043.*

Vocabulary: a **deployment** is one concrete target (provider, upstream model,
key). Its id is the model's name and the key's position, e.g. `sonnet#0`; a
passthrough deployment uses the provider's name instead, e.g. `anthropic#0`.
A **provider key** is one of a provider's API keys, named `provider#i`
(`anthropic#0`). A **route** is the alias a client asks for; it maps to
deployments. A **retry** tries the same request on the same or another
deployment in the route. A **fallback** moves to another route.

| Failure | Action |
| --- | --- |
| Connection refused, DNS or TLS failure | Retry on another deployment. The provider never saw the request. Counts towards pausing the deployment. |
| Timeout before response headers | Retry. The provider may still bill it. Counts towards pausing the deployment. |
| 429 | Try another key or deployment. Pause this provider key (every model on it, and passthrough) until `Retry-After` (5 s without one, at most 2 minutes). |
| 500, 502, 503, Anthropic 529 | Retry with exponential backoff and jitter. Counts towards pausing the deployment. |
| 400, 404, 422 | Never retry. Context-length errors may fall back if configured. |
| 401, 403 | Never retry on that key. Pause the provider key for five minutes. |
| Anything after the first byte was sent | Never retry (the commit point). |

`fallback_on` names which of these failure classes move on to the fallback
route (default `rate_limited, unavailable`). A name that is not a class is
a config error, so a typo cannot quietly turn fallback off. A route tries at
most `max_attempts` times (default 3) before falling back.

**Backoff.** A random delay in `[0, base x 2^attempt]`, capped. The randomness
(jitter) stops many clients retrying at the same instant. A provider's
`Retry-After` wins when it is longer and still under the cap.

**Pausing** (ADR-0043). Two kinds of record, one type
(`internal/gateway/health.go`); an attempt reports to both of its own:

- **The deployment** (`sonnet#0`) counts failures in a row. Five pause it:

```mermaid
stateDiagram-v2
  [*] --> Ok
  Ok --> Paused: 5 failures in a row (30s)
  Paused --> Ok: pause over, next attempt succeeds
  Paused --> Paused: pause over, next attempt fails (pause doubles, up to 5 min)
```

- **The provider key** (`anthropic#0`) is paused by a 429 (its
  `Retry-After`, else 5 s, at most 2 minutes) or a 401/403 from the provider
  (5 minutes). Rate limits and a revoked key belong to the key, so every
  model on it waits, and passthrough (`/anthropic/...`) skips it too.

Only failures that say something about the provider count: 5xx, 529,
timeouts, connect errors, a stream cut short. A 400 is the client's fault and
a client hanging up is nobody's. A run of 5xx stays with its deployment: one
model can be overloaded while others on the key answer, so a route can fall
back to another model of the same provider. A deployment is skipped while it
or its key is paused; when every deployment of a route is, the route falls
back, or the client gets a 503 that names the providers, the error that
paused them and when they are tried again (also as `Retry-After`). The
admin page's Status lists every record: `open` (paused after failures, with
`open_until`) or `closed`, `cooldown_until` for a paused key, and attempts
and failures. `KeyID` is set in `snapshot.go`. A mutex guards each record: it
changes only when an attempt finishes.

There is no retry budget any more (ADR-0043): retries are bounded per request
by `max_attempts` and the commit point.

**Load balancing.** Weighted random among the deployments that are not
paused. Latency-aware selection (pick two at random, use the one with the
lower average TTFT) is added only if one route ever has more than two
deployments.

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

1. Estimate: input tokens = request body bytes / 4; output = the request's
   `max_tokens`, or 1024 when it has none (`estimateTokens`,
   `internal/gateway/limits.go`).
2. Reserve that amount. If it does not fit, return 429 with `Retry-After`.
3. When real usage arrives, refund the difference or charge the overshoot.

Accepted inaccuracies: a request in flight can overshoot a budget by its own
cost, and a crash loses at most one batch window of spend.

Limits and budgets apply per caller: each virtual key, and the built-in
Tailnet caller for keyless tailnet calls (section 10), whose limits come
from Settings > Tailnet.

## 13. Usage, cost and observability

*Learn: [09](../learn/09-usage-and-cost.md), [10](../learn/10-observability.md). ADR: 0011, 0027.*

**Usage** comes from the provider's own numbers:

| Provider | Where usage appears |
| --- | --- |
| OpenAI-compatible | `usage` in the body; in streams, a final chunk when `include_usage` is set |
| Anthropic | Input in `message_start`, cumulative output in `message_delta` |
| Gemini | `usageMetadata`, authoritative on the last event |
| Worker (`agent_worker`) | `turnUsage` from ACP session updates and the prompt result when the agent reports it |

If a client cancels mid-stream, output tokens are estimated from the bytes
sent and the record is marked `usage_estimated`.

A stream that breaks after its first byte is logged with status 200 (that
is what the client got) and `stream_truncated`. The Overview's error count
and the Requests page's `status:error` filter both count it as an error.

**Cost** = uncached input x input price + cached input x cached price +
cache writes x cache-write price + output (including reasoning) x output
price. The price comes from the first source that has one, and the source is
stored in `requests.price_source` (ADR-0027):

1. `provider`: a cost reported in the response (OpenRouter's `usage.cost`,
   plus `cost_details.upstream_inference_cost` with BYOK). It is the
   amount billed, so it is the source of truth.
2. `config`: the configured model's price, if input or output is above 0.
3. `models.dev`: the list price from `internal/pricing`, looked up by
   provider and upstream model (`gemini` maps to `google`; a trailing date
   is retried without it). A provider the catalog has no model for (a
   reseller such as `exe-dev`) is looked up under the model's maker,
   guessed from the name: `claude-*` under `anthropic`, `xai/grok-4.5`
   under `xai` (`Table.maker`, ADR-0057). The table is built into the binary
   (`models.json`, rebuilt by `make prices`); `-pricing-refresh`
   (`TINY_AIGW_PRICING_REFRESH`, default off) re-downloads it in the
   background and swaps an atomic pointer. Neither drops a model: one the
   download no longer lists keeps its last price (`Table.Keep`, ADR-0042).
4. `plan`: $0 for `agent_worker` models that run on the owner's agent
   subscription (ADR-0054); tokens are recorded for visibility, and the
   unpriced warning treats `plan` as priced.
5. `none`: $0, listed on the Models page as having no price.

**Pipeline.**

```mermaid
flowchart LR
  H[Request handler] -->|select with default| Q[(Bounded channel)]
  H -->|select with default| QL[(Bounded log channel)]
  Q --> B[Batcher goroutine<br/>1s or 500 records]
  QL --> LW[Log goroutine] --> S1[stdout JSON line]
  B --> S2[SQLite: requests + spend]
  H -.queue full.-> D[drop record,<br/>count it]
  H -->|always| M[in-memory spend totals<br/>atomic add]
```

The handler never waits. Request-log records are dropped when the queue is
full, and `tinygw_usage_dropped_total` and `tinygw_log_dropped_total` count
them. The log has its own queue so a stalled stdout cannot hold up the
database writer. Spend is different: it is
added to per-key in-memory totals with an atomic add, which cannot fail or
block, and the batcher persists those totals. Money is never dropped.

**Logs.** One JSON line per request on stdout: the request-log row as JSON
(with `app` and `client`).
Operational messages go to stderr through `log/slog`. No headers, prompts,
responses or keys are logged.

**Stored bodies** (ADR-0028). For a key with `log_bodies` on, the handler
wraps its `ResponseWriter` right after authentication (`bodyCapture`,
`internal/gateway/bodies.go`), which copies up to 32 MiB of what the client
receives (ADR-0032; the request is stored whole). `finish` hands the row and a `BodyRow` (the client's request,
the copied response, truncation flags) to `Submit` together; the writer
gzip-compresses the bodies (ADR-0034) and stores both in one transaction. The queue also caps queued body bytes
(256 MiB): over it the body is dropped and counted
(`tinygw_body_dropped_total`), the row is kept. Bodies never go to stdout.

**Metrics** (`/backstage/metrics`, Prometheus format, `internal/gateway/metrics.go`):
`tinygw_requests_total`, `tinygw_request_duration_seconds`,
`tinygw_time_to_first_token_seconds`, `tinygw_tokens_total`,
`tinygw_cost_usd_total`, `tinygw_upstream_attempts_total`,
`tinygw_inflight_requests`, `tinygw_rejected_total`,
`tinygw_usage_dropped_total`, `tinygw_log_dropped_total`, `tinygw_body_dropped_total`,
`tinygw_usage_queue_length`, plus Go runtime and process metrics. Labels are
mode, route, provider, status code and error class. Key id is never a label:
one time series per key would grow without bound. Per-key detail lives in
SQLite. Deployment and key health is in `/backstage/api/config`, not in metrics.

**Traces.** OpenTelemetry spans with GenAI attribute names, optional, off by
default, after v1 unless needed sooner.

## 14. Security

*Learn: [12](../learn/12-security.md).*

- **SSRF.** A gateway makes outbound requests on demand, so every outbound
  request is restricted. Base URLs come only from the stored config, which only the admin API and the CLI can change. A custom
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
  `Host` and hop-by-hop headers are never forwarded. In passthrough, the
  provider's response headers come back (minus hop-by-hop headers and
  cookies), so SDKs see their usual rate-limit headers. Redirects are never
  followed and `HTTP_PROXY` is ignored for provider traffic.
- **Limits.** Bodies capped per key with `http.MaxBytesReader` (25 MB
  default, 413 beyond). A global cap on in-flight body bytes (512 MB default)
  returns 503 instead of letting memory climb. `ReadHeaderTimeout`,
  `IdleTimeout`, `MaxHeaderBytes` are set on the server.
- **Error bodies.** On unified routes, upstream errors are rewritten into the
  client's error shape (OpenAI's, or Anthropic's on `/v1/messages`) with the
  provider's message (cut to 500 characters). In
  passthrough, the provider's error body is returned unchanged.
- **Transport.** TLS is terminated by a reverse proxy in front. Set
  `TINY_AIGW_ADMIN_TOKEN` on any gateway others can reach; a proxy can also
  refuse `/backstage/` outright.
- **The tailnet** (ADR-0044, ADR-0045). Off unless turned on. The node's
  state (its machine key) is in `/data/tailscale`, mode 0700; whoever reads
  it can act as the gateway's machine on the tailnet. tsnet's log upload to
  Tailscale is turned off. Keyless access trusts the tailnet's WhoIs, and
  only for requests that came in on the tailnet listener: shared-in machines,
  machines outside this tailnet's MagicDNS suffix and denied addresses need
  a key. A valid key still runs as that key; on the keyless tailnet listener,
  a blank or invalid key falls back to keyless access (ADR-0051).
- **Provider keys at rest** (ADR-0022). Prefer `env:` or `file:` references.
  A key pasted on the admin page is sealed with AES-256-GCM (key: SHA-256 of
  `TINY_AIGW_SECRET_KEY`, a random 12-byte nonce per value) and stored as
  `enc:base64url(nonce|ciphertext|tag)`. `serve` refuses to start without
  `TINY_AIGW_SECRET_KEY` (ADR-0025). The admin API never returns a key; it shows `env:NAME`,
  `file:/path` or "stored (encrypted)".
- **The admin UI's own files** are served with a Content-Security-Policy
  that allows scripts from the gateway itself and the Quickfix feedback
  widget's origin `https://rocket.ashiknesin.com` (ADR-0058; no inline
  script, no eval) and forbids framing, so an injected value cannot run as
  code and the page cannot be clickjacked. React also escapes every value it
  renders.
- **The admin page in a browser.** Requests that change state must have
  `Content-Type: application/json` (415 otherwise), so a cross-site form post
  (CSRF) cannot reach them and a script needs a CORS preflight the gateway
  never grants. Without an admin token, the `Host` header must be a loopback
  name or address (403 otherwise), which defeats DNS rebinding.

## 15. Code layout

Five packages (ADR-0048, amended by ADR-0054), plus pricing and the mock:

```
tiny-ai-gateway/
  cmd/
    tiny-ai-gateway/   serve | check | keys create|list|revoke|bodies | workers create|list|revoke |
                       config import|export | help; flags with TINY_AIGW_* env overrides; signals;
                       starts the tailnet node. Wiring only
    tiny-ai-worker/    outbound ACP worker for the signed-in Antigravity CLI (ADR-0054); flags with
                       TINY_AIGW_WORKER_* env
    mockllm/           the mock provider as a program
    pricegen/          rebuilds internal/pricing/models.json from models.dev (make prices)
    loadgen/           open-loop load generator (p50/p99)
  internal/
    llm/               wire formats; imports nothing else in this module
                       types.go (canonical schema), errors.go (error classes, the gateway's error bodies),
                       openai_request.go, openai_response.go, messages.go (client formats),
                       provider.go, openai.go, anthropic.go, gemini.go, worker.go, tap.go, models.go (adapters, model lists),
                       sse.go (incremental reader, fuzzed), client.go, watch.go (SSRF-safe client, timeouts)
    store/             SQLite: store.go (Open, migrations), keys.go, worker_tokens.go, requests.go, bodies.go,
                       config.go; migrations/NNN-name.sql, embedded
    gateway/           the gateway itself:
                       server.go (Options, New, Run, the route table), call.go (request lifecycle, auth),
                       run.go (retries and fallback), send.go (one upstream attempt), unified.go, passthrough.go,
                       models.go (/v1/models), health.go (pausing deployments and keys), limits.go (GCRA, spend),
                       recorder.go (the async request log and SQLite writer), bodies.go, metrics.go,
                       config.go, config_rows.go, config_store.go, snapshot.go, catalog.go, resolve.go,
                       state.go (the live snapshot, Change, reload), secret.go, sealed.go (provider keys),
                       keys.go, keys_create.go (virtual keys), worker_tokens.go, workers.go (worker registry,
                       protocol endpoints, workerTransport), tailnet.go (keyless access, WhoIs cache),
                       admin.go, adminconfig.go (admin API), spa.go (serves the UI with groot/core/spa), pool.go (HTTP clients)
    worker/            the Antigravity worker: acp.go (ACP JSON-RPC client over stdio), worker.go (probe, register,
                       SSE control, heartbeats, NDJSON job upload); imports only internal/llm
    tailnet/           the tsnet node: start, stop, status, WhoIs
    pricing/           models.dev list prices and model facts: built-in models.json, lookup, optional refresh
    mockllm/           the mock provider (OpenAI, Anthropic, Gemini formats)
  web/                 the admin UI (ADR-0024): React + Vite + Tailwind, as in release-hub
    src/               pages/ (one per screen), components/, lib/api.ts (admin API + React Query hooks)
    vendor/groot/      the groot UI kit and shell, synced from groot-go (make groot-sync, ADR-0049)
    embed.go           package web: go:embed of dist/, the build output
  groot/               groot-go's Go packages, synced; the gateway uses groot/core/spa only (ADR-0049)
  .groot/              groot-go's sync tool (go run ./.groot; make groot-*), and boilerplate-sync.json
  docs/                PRD.md, DESIGN.md, adr/, groot/ (groot-go's sync guide, synced)
  learn/               the course, the journal, the research
  website/             the project website: a static Astro site, its own npm package (ADR-0020)
  integrations/pi/     the pi coding agent extension, TypeScript, its own npm package (ADR-0041); the root
                       package.json points `pi install git:...` at it
  integrations/pi-roam/  the Pi Roam plugin implementing `pi.providers.model-provider` (ADR-0050); the root
                       package.json's `chord.plugins` points `pi-roam plugin install git:...` at it
  gateway.example.yaml  an example to import with `config import`
  examples/lab.yaml  the mock-provider lab that `make lab` runs (learn/00)
  Dockerfile  Makefile (includes groot.mk)  AGENTS.md  CONTRIBUTING.md
```

Module path: `github.com/ashiknesin/tiny-ai-gateway`.

What is borrowed from release-hub and what differs:

| Borrowed from release-hub | Different here |
| --- | --- |
| `http.ServeMux` with method patterns; one canonical route table | One port, two route tables: LLM traffic, and the admin side under `/backstage/` (ADR-0026) |
| `modernc.org/sqlite`, WAL, embedded numbered migrations | SQLite is written only by a background batcher; hand-written SQL instead of sqlc |
| Flags with environment overrides | Topology in SQLite, edited on the admin page and hot-reloaded |
| `Options` struct injected into `New` | Five `internal/` packages (ADR-0048, amended by ADR-0054) instead of one `srv` package |
| Multi-stage Dockerfile, `CGO_ENABLED=0`, `/health` | Distroless or scratch runtime image |
| React UI from the groot kit, built by pnpm, embedded with `go:embed` (ADR-0024) | The admin API stays plain JSON (`/backstage/api/...`) instead of the shell's `/api/v1` envelope; the token store replaces sessions |
| `log/slog` | One JSON line per request with a fixed field set |

Dependencies (ADR-0013): the standard library on the request path, plus
`modernc.org/sqlite`, `gopkg.in/yaml.v3`, the Prometheus client and, for the
optional tailnet node, `tailscale.com/tsnet` (ADR-0044). The admin
UI's JavaScript packages (`web/package.json`) are build-time only (ADR-0024).
groot-go's Go packages (`groot/`, ADR-0049) add no Go module: it needs only the
standard library and `modernc.org/sqlite`. `tiny-ai-worker` and its ACP
client use only the standard library (ADR-0054).

## 16. Build plan

Each milestone ends with something runnable, a test that proves it, a `learn/`
chapter, and any ADRs it forced. The next one does not start until the current
one's numbers are measured.

| # | Milestone | Done when | Teaches |
| --- | --- | --- | --- |
| M0 | Mock LLM and benchmark harness | `mockllm` streams OpenAI-style SSE with configurable TTFT, tokens per second and errors; load scripts report p50, p99 and RSS against the mock directly | SSE on the wire; honest latency measurement; the baseline |
| M1 | Transparent proxy to one OpenAI-compatible upstream | `/v1/chat/completions` forwards with the real key injected; streams flush per event; a client disconnect cancels upstream; overhead measured | `net/http` server and client, pooling, flushing, cancellation, timeouts |
| M2 | Config, virtual keys, passthrough routes | YAML snapshot with hot reload; keys in SQLite with a `keys` CLI; `/{provider}/*` passthrough (built-in catalog, ADR-0018) with auth swap; unknown key 401, disallowed model 403 | Immutable snapshots, `atomic.Pointer`, hashing, reverse proxying |
| M3 | SSE reader, usage and cost | Fuzzed SSE parser (chunking property holds); usage tapped from all three provider families; request log and spend in SQLite through the async writer; JSON request log | Incremental parsing, fuzzing, non-blocking pipelines, SQLite single writer |
| M4 | Canonical schema and Anthropic, non-streaming | OpenAI request in, Anthropic call, OpenAI response out; golden tests from recorded fixtures; errors normalized | Schema design, message merging, tool mapping, golden testing |
| M5 | Streaming translation | Anthropic stream to OpenAI chunks including tool-call deltas and usage; three timeouts; in-stream errors; allocation budget test | Backpressure, borrowed buffers, stream endings |
| M6 | Gemini adapter | Passes the same golden and SDK conformance suites | Whether the abstraction holds |
| M7 | Reliability | Retries with budget and jitter, fallbacks, per-deployment breakers, 429 cooldowns; chaos tests from the mock pass | Failure taxonomy, commit point, state machines |
| M8 | Rate limits and budgets | GCRA per key (rpm, tpm, concurrency) with reserve-then-settle; monthly budgets enforced | Rate-limit algorithms, eventual consistency in accounting |
| M9 | Metrics | Prometheus metrics on the admin side (`/backstage/metrics`); a stalled sink never blocks; drop counters | Cardinality, proving the hot path never waits |
| M10 | Admin API and UI | Create and revoke keys, browse usage and spend in the embedded UI | Control plane and data plane |
| M11 | Hardening and performance pass | SSRF dialer, header allowlists, body limits, redaction tests; pprof-driven allocation cuts; section 18 targets measured and recorded | Proxy security, profiling, `GOMEMLIMIT` |

**Status, 6 Dec 2026:** M0 to M11 are built in one pass, with these gaps:

- M4/M6: no golden files from recorded provider traffic and no official SDK
  conformance suite yet. Translation is tested with hand-written fixtures
  (`internal/provider/provider_test.go`) and end to end against the mock.
- M11: no `sync.Pool` (not needed at measured load) and no soak test yet.
- `/p/{provider}/*` became `/{provider}/*` (ADR-0018).

**Antigravity worker, 26 Dec 2026:** an outbound `cmd/tiny-ai-worker` speaks
ACP to the signed-in Antigravity CLI and connects to the gateway as an
`agent_worker` provider, with hashed worker tokens and `plan` pricing
(ADR-0054; package count is five).

**Rewrite, 19 Dec 2026:** the packages were folded into four (ADR-0048),
the retry budget was dropped (ADR-0043), the
playground was removed (ADR-0047), and the tailnet node, keyless tailnet
calls and `X-App-Name` were added (ADR-0044 to 0046). The old tests were
kept as acceptance tests.

The first real-traffic step is passthrough: point Claude Code and the OpenAI
SDK at the gateway, then move apps to the unified API.

After v1, in rough order: exact-match cache, an Anthropic-compatible unified
edge (built: ADR-0019), Bedrock, Vertex and Azure adapters, plugin hooks, and
an MCP server like release-hub's.

## 17. Testing

*Learn: [13](../learn/13-testing.md).*

| Test | Proves | Lives in |
| --- | --- | --- |
| Adapter translation | Requests translate to each wire format; streams and responses translate back | `internal/llm/provider_test.go` |
| End to end | The real server, over real HTTP, against the mock provider: every provider, auth, limits, fallback, passthrough, cancel | `internal/gateway/server_test.go` and the other `_test.go` files there |
| Upgrade | A database written by the gateway before the rewrite opens with no manual step: keys, sealed provider keys, config, spend, history and bodies | `internal/gateway/upgrade_test.go`, fixture from `testdata/make-v1-db.sh` |
| Keyless tailnet | Shared-in peers allowed, unknown peers refused, allow and deny lists, valid key kept / invalid or blank key falls back to keyless when enabled, the public port always keyed, the Tailnet caller's limits and budget, WhoIs caching (a fake tailnet) | `internal/gateway/tailnet_test.go`, `internal/tailnet/node_test.go` |
| Antigravity worker | Worker token CRUD and scoping, registry submit/busy/cancel/stale sweep, `agent_worker` snapshot and `plan` pricing, full fake gateway flow (SSE job + NDJSON events), first-event error is retryable; ACP handshake/prompt/cancel/config/usage and workspace confinement against a fake ACP server | `internal/gateway/workers_test.go`, `internal/worker/acp_test.go`, `internal/worker/worker_test.go` |
| Golden files per adapter (not yet) | A request and a recorded provider stream translate to exactly the expected bytes | `internal/llm/testdata/` |
| Fuzzing | The SSE parser never panics or grows without bound; splitting a stream at any byte yields the same events | `internal/llm/sse_test.go` |
| SDK conformance (not yet) | The official OpenAI and Anthropic SDKs work against the gateway, including error classes and mid-stream errors | `test/conformance` |
| Chaos from the mock | Slow first token, stalled stream, truncated stream, 429, 503 and client cancels are each handled as designed | `internal/mockllm` plus `internal/gateway/server_test.go` |
| Load | Overhead, added TTFT and RSS stay inside the targets | `cmd/loadgen` against `cmd/mockllm` |

When golden tests are added, each case will be a folder:

```
internal/llm/testdata/anthropic/tool_call_streaming/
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

Measured on 6 Dec 2026 (4 vCPU container, 500 requests per second of
50-token streams against the mock, 10 s each, `cmd/loadgen`):

| | p50 time to first byte | p99 total | RSS |
| --- | --- | --- | --- |
| Direct to mock | 0.22 ms | 1.28 ms | |
| Through the gateway, unified | 0.53 ms | 1.65 ms | 28 MB |
| Through the gateway, passthrough | 0.55 ms | 2.09 ms | |

So the gateway adds about 0.3 ms at p50 and under 1 ms at p99, inside the
targets. RSS was measured under load, not idle. The 1,000-stream memory test,
5,000 RPS throughput and image size are not measured yet.

How the design aims at them:

- **Memory is concurrency times per-stream cost, plus bodies.** Request bodies
  are the dominant term. A body is kept only while a retry is still possible
  (until the first byte out), then released. Passthrough without retries
  streams the body straight upstream and never holds it.
- **Connection reuse.** One shared `http.Transport` per upstream host with
  `MaxIdleConnsPerHost` raised from the default of 2, HTTP/2 where the
  provider offers it.
- **Reused buffers.** Each stream reuses one read buffer and one encode
  buffer for its whole life. `sync.Pool` was planned but measurements have
  not shown a need for it.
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

See [PRD section 11](PRD.md#11-open-questions) (all decided). The technical
ones are settled:

1. **JSON library.** Standard `encoding/json` with `json.RawMessage`. Hot
   paths avoid decoding: OpenAI stream chunks are scanned for a few byte
   markers and parsed only when they carry usage or a finish reason.
2. **Lazy field reads in passthrough.** `peek` decodes into a two-field
   struct. No new dependency; measured overhead is small.
3. **Noticing changes.** SIGHUP plus polling `config_meta.version` and the
   keys version every second. No dependency. (Before ADR-0021 this polled the
   YAML file's mtime.)
4. **Admin auth.** A static admin token; the page sends it as a bearer token.
   A session login is not needed for one operator.

Still open: golden and SDK conformance tests in CI. (Prices for
`provider/model` names come from models.dev: ADR-0027.) (The Anthropic-compatible unified edge is built:
ADR-0019.)
