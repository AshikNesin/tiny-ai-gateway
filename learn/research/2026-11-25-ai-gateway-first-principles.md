---
title: "AI Gateway: First-Principles Design"
exported_at: "2026-12-06T18:27:57.205Z"
---

# AI Gateway: First-Principles Design

# AI Gateway: First-Principles Design

*Author: Grok Bot for Ashik Nesin · Drafted 25 Nov 2026 (IST) · Status: draft for review*

This document explains how to build a small, fast, low-memory AI gateway (an LLM proxy) yourself. It explains why each piece exists, what goes wrong without it, and what the open-source gateways chose. It is a design you implement by hand, not a codebase. Code snippets are short and only illustrate an idea.

How to read it:

- Sections 1–3 explain the problem and pick the language.
- Sections 4–18 work through the system one concern at a time, in the order a request meets them.
- Section 19 is the project layout and build plan. Each milestone is small enough to build and understand alone.
- Section 20 compares the open-source gateways. Section 21 has open questions and section 22 lists every source.

Labels used throughout:

- **\[measured by X\]** means a number someone published. Who measured it matters: most gateway benchmarks are published by the vendor of the winning gateway.
- **\[our target\]** means a goal set for this project. It is not a measurement.
- **\[estimate\]** means my own reasoning or back-of-envelope math. Check it with a profiler.

---

## Table of contents

1. What an AI gateway is, and what it is not
2. Requirements and targets
3. Go or Rust: the language decision
4. Architecture overview
5. The request lifecycle, end to end
6. The provider landscape: how the APIs differ
7. Provider abstraction: canonical schema, adapters, passthrough
8. Streaming, from first principles
9. Performance and memory
10. Reliability: timeouts, retries, fallbacks, circuit breakers, load balancing
11. Rate limiting and quotas
12. Auth and multi-tenancy
13. Caching
14. Observability
15. Configuration: hot reload, control plane vs data plane
16. Security
17. Extensibility: middleware, hooks, and WASM
18. Testing
19. Project layout and phased build plan
20. Open-source gateway comparison: what to borrow and what to avoid
21. Open questions
22. References

---

## 1. What an AI gateway is, and what it is not

### 1.1 The problem

An application that calls LLMs directly soon runs into the same problems:

1. **Every provider speaks a different dialect.** OpenAI, Anthropic, Google Gemini, and AWS Bedrock differ in request shape, streaming format, tool-calling format, token-usage fields, error shapes, and authentication. Switching models means rewriting code.
2. **Providers fail often, in many ways.** You get 429 rate limits, 500/503 errors, Anthropic's `529 overloaded`, slow first tokens, and streams that stall halfway through.
3. **Keys and spending are scattered.** Every service holds real provider keys, nobody can cap one team's spend, and a leaked key is a crisis.
4. **Nobody can see what's happening.** Which model, how many tokens, what it cost, how long until the first token, which feature caused the bill.

A **gateway** is a reverse proxy (a server that accepts requests for someone else and forwards them) that sits between your apps and the providers and fixes these problems in one place:

```mermaid
flowchart LR
  A[Your apps<br/>OpenAI SDK, any language] -->|one API, virtual key| G[AI Gateway]
  G -->|translated request,<br/>real provider key| O[OpenAI]
  G --> AN[Anthropic]
  G --> GE[Gemini / Vertex]
  G --> B[AWS Bedrock]
  G --> L[vLLM / Ollama<br/>self-hosted]
  G -.async.-> T[(Logs, metrics,<br/>usage store)]
```

Its jobs, in priority order:

1. **One API.** Clients use the OpenAI-compatible API, the industry's de facto wire format, and the gateway translates.
2. **Reliability.** Retries, fallbacks to other providers or models, timeouts, and circuit breakers.
3. **Control.** Virtual keys, budgets, rate limits, and model allowlists.
4. **Visibility.** Usage, cost, latency, TTFT (time to first token), and errors.
5. **Optional extras.** Caching, guardrails, PII redaction.

### 1.2 Why it must be cheap

A gateway sits on the critical path of every LLM call, so everything it does adds latency to every request. The good news: LLM calls are slow. A typical completion takes hundreds of milliseconds to tens of seconds, so a well-built gateway's overhead (microseconds to about one millisecond) is noise. The real risks are not average speed but:

- **Tail latency and stalls.** A GC pause, a lock, or a blocked logger that delays the first token.
- **Memory that grows with concurrency.** LLM streams are long-lived. Two thousand concurrent 30-second streams means two thousand requests in memory at once. Concurrency, not request rate, drives memory.
- **Buffering.** A gateway that waits for the whole response before sending it to the client destroys streaming, which is the whole user experience.

### 1.3 Non-goals (for v1)

- Not a model host. It does not run inference.
- Not an agent framework or prompt manager. No prompt templates, chains, or evaluation (TensorZero does these; we won't).
- Not a UI product. No dashboard in v1; export metrics and logs to existing tools.
- Not a general API gateway. It does only LLM-shaped traffic; put it behind your normal load balancer for TLS and WAF.
- No semantic cache, WASM plugins, or MCP gateway in v1 (sections 13 and 17 explain why).

---

## 2. Requirements and targets

### 2.1 Functional requirements

| # | Requirement | v1? |
| --- | --- | --- |
| F1 | OpenAI-compatible `POST /v1/chat/completions` (streaming and non-streaming) against any supported provider | Yes |
| F2 | `GET /v1/models` listing models the caller's key may use | Yes |
| F3 | `POST /v1/embeddings` | Yes |
| F4 | Native passthrough: `/anthropic/v1/messages`, `/openai/v1/responses`, etc. forwarded with only auth swapped | Yes |
| F5 | Providers: OpenAI, Azure OpenAI, Anthropic, Gemini (AI Studio and Vertex), Bedrock, and any OpenAI-compatible endpoint (Groq, Together, Fireworks, DeepSeek, Mistral, vLLM, Ollama) | Yes |
| F6 | Tool calling, images (vision), JSON mode / structured output, reasoning tokens, normalized across providers where possible | Yes |
| F7 | Model aliases and routing: `model: "smart"` maps to a list of deployments with weights and fallbacks | Yes |
| F8 | Virtual keys with per-key model allowlists, rate limits, and spend budgets | Yes |
| F9 | Usage and cost accounting per request, per key, per model | Yes |
| F10 | Retries, fallbacks, circuit breakers, multi-key load balancing | Yes |
| F11 | Exact-match response cache (opt-in) | Later (M9) |
| F12 | OpenAI Responses API translated to non-OpenAI providers | Later; passthrough first |
| F13 | Guardrail and PII plugins | Later |

### 2.2 Non-functional targets **\[our target\]**

These are goals for this project, not measurements. Every one should be checked with the harness from milestone M0.

| Metric | Target | Why this number |
| --- | --- | --- |
| Idle RSS (resident memory: what the OS charges the process) | ≤ 20 MB | Fits alongside an app on a tiny VM. Go and Rust both start in single-digit MB; the rest is our own data. |
| Memory per in-flight stream, steady state, excluding request body | ≤ 64 KB | 1,000 concurrent streams then cost ≤ 64 MB. See the budget in §9.4. |
| RSS at 1,000 concurrent streams (mock upstream, 4 KB prompts) | ≤ 150 MB | Idle + streams + headroom for GC. |
| Added latency, non-streaming, p50 / p99 | ≤ 0.3 ms / ≤ 2 ms at 1,000 RPS on 2 vCPU | Below the noise of any real provider. In line with the better published results (§20). |
| Added TTFT (first byte out minus first byte in from upstream) | ≤ 1 ms p99 | Streaming UX must not degrade. |
| Throughput | ≥ 5,000 RPS non-streaming on 2 vCPU against a zero-latency mock | The best measured Go gateway in a third-party-run harness reached 5,171 peak req/s on 2 vCPU (§20). |
| Cold start | ≤ 200 ms to first 200 OK | Fast restarts and autoscaling. |
| Binary / image size | ≤ 30 MB image | Static binary on a distroless or scratch image. |
| Hot-path availability | Logging, metrics, or Redis outages never fail or block a request | The gateway must fail open on observability and degrade gracefully on shared state. |

What "low memory" means here: memory is **idle + (per-connection cost × concurrent connections) + (body sizes in flight) + caches**. The runtime floor is small in both Go and Rust. Concurrency and bodies dominate. A single 20 MB base64 image in a vision request outweighs the cost of 300 idle streams. Designing around that (§9) matters more than the language.

---

## 3. Go or Rust: the language decision

### 3.1 What the workload actually is

From first principles, a gateway:

- Spends almost all its wall-clock time **waiting on the network** (I/O-bound), not computing.
- Does small CPU bursts per request: TLS, JSON parse and re-encode, SSE framing, hashing a key.
- Holds **many long-lived concurrent streams**, so per-connection memory and scheduler overhead matter.
- Needs **predictable tail latency**, so stop-the-world pauses and lock contention matter more than raw throughput.

Both Go and Rust handle this well. The difference is in how the floor and the tail behave, and how much effort it takes to get there.

### 3.2 Go: how it fits

- **Concurrency model.** Goroutines are cheap green threads. A new goroutine's stack starts at 2 KiB (`stackMin = 2048` in the runtime) and grows by copying to a larger contiguous stack when needed ([Go runtime stack.go](https://go.dev/src/runtime/stack.go)). One goroutine per connection plus one per upstream body read is normal and cheap. You write straight-line blocking code, and the runtime multiplexes it onto epoll/kqueue.
- **Standard library.** `net/http` has HTTP/1.1 and HTTP/2 client and server, TLS, connection pooling, context cancellation, and response flushing (`http.ResponseController`). You can build the whole gateway with almost no dependencies, which matters for understanding every line.
- **GC.** Go's collector is concurrent with short pauses, but it costs CPU and memory headroom. By default (`GOGC=100`) the heap may grow to about twice the live heap before a collection. `GOMEMLIMIT` (Go 1.19+) sets a soft memory limit that makes the GC work harder as you approach it. The GC guide warns that if live memory nears the limit the GC can run almost continuously ("death spiral"), so use the limit with a sensible `GOGC`, and use `GOGC=off` only when the process owns its whole memory budget ([A Guide to the Go Garbage Collector](https://go.dev/doc/gc-guide)).
- **Known failure mode.** Discord's Read States service (Go) had latency spikes every two minutes because Go forces a GC at least every two minutes, and each GC had to scan a huge long-lived LRU cache. Rewriting in Rust removed the spikes ([Discord: Why Discord is switching from Go to Rust](https://discord.com/blog/why-discord-is-switching-from-go-to-rust)). The lesson for us: **Go's GC hurts when you keep a large, pointer-heavy heap alive**. A gateway's heap should be mostly short-lived request garbage plus small config, so the lesson becomes a design rule: keep any in-process cache small and bounded, or store it as flat byte slices (few pointers to scan), or put it in Redis.
- **`net/http`** **vs** **`fasthttp`****.** fasthttp avoids allocations by reusing request objects, and Bifrost uses it ([Bifrost core docs via DeepWiki](https://deepwiki.com/maximhq/bifrost/2-core-system)). But fasthttp's own README recommends `net/http` for most cases: fasthttp lacks HTTP/2 and is awkward for large streamed bodies ([fasthttp README](https://github.com/valyala/fasthttp/blob/master/README.md)). Streaming and HTTP/2 upstreams are core to us, so **use** **`net/http`** and remove allocations where profiles show them. The fastest gateway in the one third-party-run harness (GoModel, below) is a `net/http`-style Go server, which suggests fasthttp is not required.

### 3.3 Rust: how it fits

- **Concurrency model.** Async tasks on Tokio (an async runtime with a work-stealing scheduler). A task's memory is the size of its compiled state machine (the `Future`), often smaller than a goroutine stack, with no GC at all. Memory is freed the moment the last owner drops it, so there are no GC spikes and no heap headroom.
- **Libraries.** `hyper` (HTTP/1 and HTTP/2), `axum` (routing on top of hyper and `tower`), `reqwest` (client), `rustls` (TLS), `bytes::Bytes` (reference-counted byte buffers that can be sliced without copying), and `serde` / `serde_json` (with borrowed `&str` and `RawValue` to avoid copying fields you don't touch).
- **Pingora.** Cloudflare's Rust proxy framework uses about 70% less CPU and 67% less memory than their previous NGINX/Lua service under the same traffic. They credit avoiding Lua string copies and GC, sharing connection pools across threads, and fewer TLS handshakes ([Cloudflare: How we built Pingora](https://blog.cloudflare.com/how-we-built-pingora-the-proxy-that-connects-cloudflare-to-the-internet/)). Caveat: that compares Rust with NGINX + Lua, not with Go, and much of the win came from the architecture (a shared connection pool), which you can also build in Go.
- **Allocators.** Rust's default system allocator (glibc malloc) can fragment under many threads. Many services switch to `mimalloc` or `jemalloc` with one line (`#[global_allocator]`). Measure before you assume it helps.
- **Costs.** Async Rust has real learning costs for a proxy: pinning, `Send + 'static` bounds on spawned tasks, lifetimes across `.await`, and writing `Stream` adapters that translate SSE. Compile times are longer. These costs are worth paying if you want the lowest possible floor. They slow down learning the domain.

### 3.4 Evidence that design beats language

The one gateway benchmark I found that is run as a reproducible harness, published openly with history, and runs every gateway from its public Docker image against the same mock ([ENTERPILOT/ai-gateway-reproducible-benchmark](https://github.com/ENTERPILOT/ai-gateway-reproducible-benchmark), latest run 11 Nov 2026, AWS c7i.large, 2 vCPU):

| Gateway | Language | p50 ms | p99 ms | Peak req/s | Peak RAM MB |
| --- | --- | --- | --- | --- | --- |
| GoModel 0.2.3 | Go | 1.98 | 5.81 | 5,171 | 76.3 |
| Bifrost 2.5.1 | Go | 4.08 | 19.42 | 2,136 | 374.0 |
| Portkey 1.15.2 | TypeScript | 8.86 | 27.22 | 1,030 | 131.7 |
| TensorZero 2026.6.0 | Rust | 49.99 | 60.07 | 4,878 | 108.7 |
| LiteLLM 1.109.0 | Python | 51.95 | 68.47 | 192 | 1,785 |

**\[measured by ENTERPILOT, the maker of GoModel\]**. Treat it as a vendor benchmark even though it is reproducible. Its README notes that TensorZero's latency row reflects Nagle's algorithm being left on (a TCP setting that delays small writes), not compute. That is itself a lesson: a single socket option can cost you 40 ms.

What this shows: two Go gateways differ by 5× in memory, and a Rust gateway is slower than a Go gateway at low concurrency because of one socket flag. **Architecture, buffering, and pooling choices dominate. Language sets the floor.**

### 3.5 Recommendation: Go

Build v1 in **Go** (current stable release) with `net/http`. Reasons:

1. **The workload is I/O-bound.** Provider latency is seconds. Published Go gateways already add well under 1 ms ([Bifrost benchmarks](https://www.getmaxim.ai/docs/bifrost/overview/benchmarks), [ENTERPILOT harness](https://github.com/ENTERPILOT/ai-gateway-reproducible-benchmark)). Rust's extra headroom is real but buys microseconds nobody can see behind a 2-second LLM call.
2. **You can understand every line.** The standard library covers HTTP/1.1, HTTP/2, TLS, pooling, cancellation, flushing, fuzzing, profiling, and benchmarking. In Rust you would assemble Tokio, hyper, tower, reqwest, rustls, and serde before writing gateway logic, and async-Rust streaming adapters are the hardest part of the language. Your stated goal is to understand from first principles; Go puts the gateway's concepts in front of you instead of the language's.
3. **Memory can be made predictable.** With `GOMEMLIMIT`, bounded buffers, `sync.Pool`, and no large long-lived pointer-heavy heap (the Discord lesson), a Go gateway can meet the §2.2 targets. GoModel's 76 MB peak at its maximum throughput is a data point **\[measured by ENTERPILOT\]**.
4. **The ecosystem is proven.** Envoy AI Gateway's external processor, Bifrost, GoModel, Ferro Labs, and one-api/new-api are all Go.
5. **Simple deployment.** One static binary, cross-compiled with `GOOS/GOARCH`, on a scratch image.

**Choose Rust instead if** you want the absolute lowest RSS and no GC at all, plan to keep a large in-memory cache in-process, intend to embed the gateway into other Rust or edge runtimes, or you already write async Rust comfortably. The design in this document is language-neutral. Where Go and Rust differ, the doc notes both.

---

## 4. Architecture overview

### 4.1 Data plane and control plane

- The **data plane** is the hot path: the process that handles every request. It must be fast, small, and keep working when everything else is down.
- The **control plane** decides what the data plane should do: config, keys, budgets, model catalog, prices. It can be slow, and it can even be absent for a while.

v1 has no separate control plane. Config is a file the gateway reads and hot-reloads (§15). The code still keeps the two apart: the hot path only reads an immutable config snapshot, so later the snapshot can come from an admin API or database instead of a file without touching the hot path.

```mermaid
flowchart TB
  subgraph DP[Data plane: one process]
    direction TB
    L[HTTP listener<br/>net/http server] --> MW[Middleware chain<br/>request id, limits, auth, rate limit]
    MW --> R[Router<br/>alias to deployments, LB, fallback]
    R --> AD[Provider adapter<br/>translate request]
    AD --> UP[Upstream client<br/>pooled HTTP/1.1 + HTTP/2, SSRF-safe dialer]
    UP --> ST[Stream translator<br/>SSE / event-stream to OpenAI chunks]
    ST --> W[Response writer<br/>flush per event]
    ST --> AC[Usage accountant]
    AC -->|non-blocking| Q[(Bounded queue)]
  end
  Q --> SINK[Async sinks<br/>logs, usage DB, OTel exporter]
  CFG[Config file / admin API] -->|validate, then atomic swap| SNAP[Config snapshot]
  SNAP -.read-only.-> MW & R & AD
  RL[(Redis, optional)] <-.-> MW
```

### 4.2 Core design rules

These rules come up again in every section:

1. **Never buffer a whole response.** Bytes flow from upstream to client as they arrive.
2. **Touch only the JSON you need.** In passthrough, read `model` and `stream` and leave the rest as bytes.
3. **Bound everything.** Body sizes, line lengths, queue lengths, cache sizes, concurrency per upstream, and retry counts all have limits.
4. **Nothing on the hot path waits on observability.** Logs and usage go into a bounded queue. If the queue is full, drop and count the drop.
5. **Cancellation flows both ways.** A client hang-up cancels the upstream call; an upstream failure ends the client stream with a clean error event.
6. **The config snapshot is immutable.** Readers never lock; reloads swap a pointer.

---

## 5. The request lifecycle, end to end

Here is a streaming chat request, step by step. Each step names what can go wrong and what to do about it.

```mermaid
sequenceDiagram
  autonumber
  participant C as Client (OpenAI SDK)
  participant G as Gateway
  participant P as Provider (e.g. Anthropic)
  C->>G: TCP + TLS (or plain HTTP behind LB)
  C->>G: POST /v1/chat/completions {model:"smart", stream:true}
  Note over G: limit body size, parse headers, assign request id
  Note over G: auth: hash virtual key, look up in snapshot
  Note over G: rate limit: reserve estimated tokens
  Note over G: route: "smart" -> [anthropic/claude, openai/gpt] pick by weight + health
  Note over G: translate OpenAI request -> Anthropic Messages
  G->>P: POST /v1/messages (pooled conn, real key)
  P-->>G: 200 + SSE: message_start
  G-->>C: 200 + SSE: first chat.completion.chunk (flush)
  loop each upstream event
    P-->>G: content_block_delta
    G-->>C: chunk {delta:{content:"..."}} (flush)
  end
  P-->>G: message_delta (usage) + message_stop
  G-->>C: final chunk with usage, then data: [DONE]
  Note over G: reconcile rate-limit reservation with real usage
  G--)G: enqueue usage + log record (non-blocking)
```

1. **Accept the connection.** The `net/http` server runs one goroutine per connection. Set `ReadHeaderTimeout` (for example 10 s) so a slowloris client (one that sends headers very slowly to hold connections open) can't pin goroutines. Don't set a global `WriteTimeout`, because it would kill long streams. Set write deadlines per request instead (§8.6).
2. **Parse.** Wrap the body in `http.MaxBytesReader` (§16). Read it into a pooled buffer, because we need the bytes for translation or for retries. In passthrough mode, extract `model` and `stream` with a lazy parser (§9.3).
3. **Authenticate.** Take the `Authorization: Bearer gw_...` header (or `x-api-key` for Anthropic-native clients), hash it, and look it up in the snapshot's key map. Map lookup, no I/O.
4. **Authorize and rate-limit.** Check the model allowlist, then reserve estimated tokens against the key's limits (§11). Reject with `429` and a `Retry-After` header if over.
5. **Route.** Resolve the alias to an ordered candidate list. Remove deployments whose circuit is open and pick one by weight or latency (§10).
6. **Transform.** The adapter turns the canonical request into the provider's wire format, sets URL, headers, and auth (§7).
7. **Call upstream.** Use a pooled connection. The context carries the client's cancellation and the deadlines.
8. **Stream back.** Read upstream frames, translate each to an OpenAI chunk, write, and flush. Track TTFT and tokens.
9. **Account.** Take real usage from the final event, compute cost from the price table, and settle the rate-limit reservation.
10. **Log.** Build one compact record and do a non-blocking send to the sink queue.

**Retry window.** Retries and fallbacks are possible only before step 8 sends the first byte to the client. After that, the response is committed (§10.3).

---

## 6. The provider landscape: how the APIs differ

You need to know these differences before designing the abstraction. (Verify details against current docs when you implement each adapter; providers change shapes often.)

### 6.1 Request and response shapes

| Provider | Endpoint | Auth | System prompt | Tool calls | Images | Usage fields |
| --- | --- | --- | --- | --- | --- | --- |
| OpenAI Chat Completions | `POST /v1/chat/completions` | `Authorization: Bearer` | message with `role: system` (or `developer`) | `tools[]` in; `message.tool_calls[]` out, `arguments` is a JSON **string** | `image_url` content part (URL or data URL) | `usage.prompt_tokens`, `completion_tokens`, `*_tokens_details` (cached, reasoning) |
| OpenAI Responses | `POST /v1/responses` | Bearer | `instructions` or input items | typed output items (`function_call`) | `input_image` | `usage.input_tokens`, `output_tokens` |
| Anthropic Messages | `POST /v1/messages` | `x-api-key` + `anthropic-version` header | top-level `system` field | `tool_use` content blocks out; `tool_result` blocks in a **user** message; `input` is a JSON **object** | `image` block with base64 or URL source | `usage.input_tokens`, `output_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens` |
| Gemini (AI Studio) | `POST /v1beta/models/{model}:generateContent` / `:streamGenerateContent?alt=sse` | `x-goog-api-key` header (or `key=` query) | `systemInstruction` | `functionDeclarations` in; `functionCall` parts out, `args` is an object | `inlineData` (base64) or `fileData` (URI) | `usageMetadata.promptTokenCount`, `candidatesTokenCount`, `thoughtsTokenCount` |
| Vertex AI (Gemini) | regional `.../publishers/google/models/{m}:streamGenerateContent` | OAuth2 bearer token from a service account | as Gemini | as Gemini | as Gemini | as Gemini |
| AWS Bedrock Converse | `POST /model/{modelId}/converse` and `/converse-stream` | AWS SigV4 request signing | top-level `system[]` | `toolUse` / `toolResult` blocks | image **bytes** (no URLs) | `usage.inputTokens`, `outputTokens` |
| Azure OpenAI | `https://{resource}.openai.azure.com/openai/v1/...` | `api-key` header or Entra ID bearer | as OpenAI | as OpenAI | as OpenAI | as OpenAI |
| Mistral, Groq, Together, Fireworks, DeepSeek | OpenAI-compatible `/v1/chat/completions` | Bearer | as OpenAI | mostly as OpenAI | varies by model | as OpenAI, plus extras |
| vLLM, Ollama | OpenAI-compatible server (`/v1/...`) | usually none or Bearer | as OpenAI | model-dependent | model-dependent | as OpenAI |

Notable quirks:

- **Anthropic requires** **`max_tokens`**, OpenAI doesn't. The adapter must supply a default.
- **Anthropic alternates roles strictly** (user/assistant), and tool results are user-role blocks. OpenAI uses a separate `role: tool` message. Translation must merge consecutive same-role messages.
- **Gemini uses** **`role: "model"`** instead of `assistant`, and `parts` instead of `content`.
- **Bedrock Converse needs image bytes, not URLs.** If a client sends an image URL, the gateway must download it, which is an SSRF risk (§16.1).
- **Azure** used to require `api-version` and deployment names in the path. The newer v1 API takes `/openai/v1/` with the deployment name in `model` and no `api-version` ([Microsoft Learn: Azure OpenAI v1 API](https://learn.microsoft.com/en-us/azure/foundry/openai/api-version-lifecycle)).
- **DeepSeek reasoning models** stream reasoning text in `delta.reasoning_content`, separate from `delta.content`, and report `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens` and `completion_tokens_details.reasoning_tokens` in the final usage ([DeepSeek API docs](https://api-docs.deepseek.com/api/create-chat-completion/)).
- **The Responses API is stateful.** `previous_response_id` and `store: true` mean OpenAI keeps conversation state server-side. Translating Responses to a provider without that feature means the gateway must store conversation state itself, which is a big design commitment. v1 does passthrough only (§7.6).

### 6.2 Streaming formats

| Provider | Framing | Event shape | Where final usage appears | End marker |
| --- | --- | --- | --- | --- |
| OpenAI Chat | SSE, `data:` lines only | `chat.completion.chunk` with `choices[].delta` | Only if `stream_options.include_usage: true`: an extra last chunk with `choices: []` and `usage` ([OpenAI streaming events](https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events)) | `data: [DONE]` |
| OpenAI Responses | SSE with `event:` names | typed events: `response.output_text.delta`, `response.completed` ... ([Responses streaming events](https://developers.openai.com/api/reference/resources/responses/streaming-events)) | inside `response.completed` | `response.completed` |
| Anthropic | SSE with `event:` names | `message_start`, `content_block_start`, `content_block_delta` (`text_delta`, `input_json_delta`, `thinking_delta`), `content_block_stop`, `message_delta`, `message_stop`, plus `ping` and `error` ([Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)) | input in `message_start`; cumulative output in `message_delta` | `message_stop` |
| Gemini | SSE (`alt=sse`), `data:` lines | each event is a partial `GenerateContentResponse`; function calls arrive as **whole** parts, not fragments | `usageMetadata` (authoritative on the last event) | stream ends |
| Bedrock | **AWS event-stream binary framing** (`application/vnd.amazon.eventstream`), not SSE | headers `:event-type` (`messageStart`, `contentBlockDelta`, `contentBlockStop`, `messageStop`, `metadata`) and `:message-type` (`event` or `exception`); JSON payload | `metadata` event | stream ends |

Two consequences for the design:

1. Tool-call arguments stream **as JSON fragments** in OpenAI (`function.arguments` string pieces) and Anthropic (`partial_json`), but **whole** in Gemini. The translator must handle both: pass fragments through as-is, or emit the whole JSON string as one fragment.
2. **Always ask for usage when streaming.** For OpenAI-compatible upstreams, set `stream_options.include_usage: true` on the upstream request even if the client didn't. Strip that final usage chunk from the client stream if the client didn't ask for it. Envoy AI Gateway does exactly this so token-based rate limits work ([envoyproxy/ai-gateway PR #934](https://github.com/envoyproxy/ai-gateway/pull/934)).

### 6.3 Errors and rate-limit headers

| Provider | Error body | Rate-limit signals |
| --- | --- | --- |
| OpenAI | `{"error":{"message","type","param","code"}}` | `x-ratelimit-limit/remaining/reset-requests` and `-tokens`; `Retry-After` on 429 ([OpenAI rate limits](https://developers.openai.com/api/docs/guides/rate-limits)) |
| Anthropic | `{"type":"error","error":{"type","message"}}`; `overloaded_error` uses HTTP 529; an `error` event can arrive **mid-stream** ([Anthropic errors](https://platform.claude.com/docs/en/api/errors)) | `anthropic-ratelimit-{requests,tokens,input-tokens,output-tokens}-{limit,remaining,reset}`; `retry-after` on some 429s ([Anthropic rate limits](https://platform.claude.com/docs/en/api/rate-limits)) |
| Gemini / Vertex | Google RPC style `{"error":{"code","message","status"}}` (`RESOURCE_EXHAUSTED` for quota) | mostly the status code; no standard remaining-quota headers I could confirm |
| Bedrock | `x-amzn-ErrorType` header + `{"message"}`; mid-stream errors arrive as event-stream messages with `:message-type: exception` | `ThrottlingException` |

**Design consequence:** normalize every upstream error to the OpenAI error shape at the edge (so SDKs raise the right exception type), keep the original provider error in the log, and map status codes carefully: 529 → 503 for the client but "retryable overload" internally; 400 → 400 and never retry.

---

## 7. Provider abstraction: canonical schema, adapters, passthrough

### 7.1 Why a canonical schema

With N client formats and M providers, translating each pair directly takes N×M translators. A **canonical (internal) schema** in the middle takes N + M: each client format converts to canonical, and each provider adapter converts canonical to its wire format.

Use **OpenAI Chat Completions as the canonical shape**, but as your own Go types, not as raw JSON. Reasons:

- Most clients already speak it, so for the most common edge format the edge-to-canonical step is just decoding.
- Most providers (Groq, Together, Fireworks, DeepSeek, Mistral, vLLM, Ollama, Azure) speak it too, so their adapter is nearly identity: change base URL, auth, and a few fields.
- LiteLLM, Portkey, Bifrost, Helicone, and GoModel all expose OpenAI-compatible APIs at the edge (§20).

The canonical types are a **superset** of OpenAI's fields. They add what other providers can express and OpenAI can't, such as Anthropic `cache_control` breakpoints, `thinking` blocks with signatures, and Gemini safety settings, in an explicit `Extensions` field instead of losing them.

```go
// Illustrative only: the shape, not a finished type.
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
    ResponseFmt *ResponseFormat // text | json_object | json_schema
    Reasoning   *Reasoning      // effort / budget tokens, normalized
    User        string
    // Provider-specific knobs the client passed verbatim, e.g. {"anthropic": {...}}.
    Extensions map[string]json.RawMessage
}

type Message struct {
    Role       Role   // system | user | assistant | tool
    Parts      []Part // text, image, tool_call, tool_result, thinking
    ToolCallID string
}

type Part struct {
    Kind      PartKind
    Text      string
    Image     *ImageRef    // URL or (mime, bytes)
    ToolCall  *ToolCall    // ID, Name, ArgsJSON (raw JSON bytes, never re-parsed)
    Thinking  *Thinking    // text + opaque signature (Anthropic requires it echoed back)
}
```

Note `ArgsJSON` stays raw bytes. The gateway never needs to understand tool arguments, only move them between a string (OpenAI) and an object (Anthropic, Gemini). Moving between the two is cheap: OpenAI's string is the JSON text, Anthropic's object is the same text unquoted.

### 7.2 The adapter interface

Each provider is one package that implements a small interface. Keep it small; everything else is helpers.

```go
type Adapter interface {
    // Static facts used by the router and validator.
    Capabilities(model string) Caps

    // Build the upstream HTTP request from the canonical request.
    BuildRequest(ctx context.Context, d *Deployment, req *ChatRequest) (*http.Request, error)

    // Non-streaming: parse the full upstream body into canonical form.
    ParseResponse(resp *http.Response, body []byte) (*ChatResponse, error)

    // Streaming: return a decoder that turns upstream bytes into canonical events.
    NewStreamDecoder(resp *http.Response) StreamDecoder

    // Map an upstream error response to a canonical error (status, type, retryable?).
    ParseError(resp *http.Response, body []byte) *UpstreamError
}

type StreamDecoder interface {
    // Next returns the next canonical event, or io.EOF.
    // It must not buffer more than one upstream frame.
    Next() (StreamEvent, error)
}

type StreamEvent struct {
    Kind      EventKind // Start | TextDelta | ThinkingDelta | ToolCallStart | ToolArgsDelta | Usage | Finish | Error
    Index     int       // choice / content-block index
    Text      []byte    // borrowed from the decoder's buffer; valid until next Next()
    ToolCall  *ToolCallDelta
    Usage     *Usage
    Finish    FinishReason // stop | length | tool_calls | content_filter
}
```

The **edge encoder** (the code that writes OpenAI chunks to the client) is separate. It consumes `StreamEvent`s and writes SSE. An Anthropic-native edge would be another encoder over the same events. This separation is how you get N + M instead of N × M.

`Text []byte` is **borrowed**: valid only until the next call. That avoids allocating a new string per token. In Rust the same idea is `Bytes` or a borrowed `&[u8]` tied to a lifetime. This is the most important allocation saving in the streaming path.

### 7.3 Capabilities and how to handle differences

Each deployment declares capabilities in config (with adapter defaults):

```yaml
models:
  - name: claude-sonnet         # what the client sends
    provider: anthropic
    upstream_model: claude-sonnet-4-5
    caps: { tools: true, vision: true, json_schema: false, reasoning: true, max_output: 64000 }
    price: { input_per_mtok: 3.00, output_per_mtok: 15.00 }   # example values: put real prices from the provider's pricing page
```

When a request needs something a deployment can't do, there are three policies. Pick one per capability and document it:

| Situation | Policy | Example |
| --- | --- | --- |
| Hard capability missing (vision, tools) | **Route around it**: drop that deployment from the candidate list. If none are left, return 400 with a clear message. | An image request never falls back to a text-only model. |
| Soft capability with an emulation | **Emulate** if configured, otherwise 400 | `response_format: json_schema` on Anthropic emulated as a single forced tool whose input schema is the JSON schema. That's a common technique; label it in the response headers (`x-gateway-emulated: json_schema`). |
| Harmless parameter unsupported | **Drop and record** | `logit_bias` or `seed` on a provider that ignores them: drop, add a debug log, and expose `x-gateway-dropped-params`. |

**Reasoning tokens** get their own normalization:

- **In:** accept OpenAI's `reasoning_effort` (low/medium/high) and map it to Anthropic `thinking.budget_tokens` or Gemini thinking budget via a per-model table in config. Don't invent a universal formula.
- **Out (streaming):** emit reasoning as `delta.reasoning_content` (the DeepSeek-style field many clients already read) only if the client opts in. Otherwise drop it from the stream but still count it.
- **Usage:** always report reasoning tokens in `completion_tokens_details.reasoning_tokens`. OpenRouter notes reasoning tokens count as output tokens for billing ([OpenRouter reasoning tokens](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens)). Price them as output unless the price table says otherwise.
- **Anthropic thinking signatures** must be sent back unchanged on the next turn. If the client is OpenAI-shaped and can't hold them, you can't keep multi-turn thinking with tools. Document this as a known limitation instead of storing state.

### 7.4 Adding a new provider in under an hour

The test of a good abstraction is how small a new provider is. Two paths:

**Path A: an OpenAI-compatible provider (most new ones).** No code. Add config:

```yaml
providers:
  - name: newcloud
    kind: openai_compatible
    base_url: https://api.newcloud.example/v1
    auth: { header: Authorization, scheme: Bearer, secret_ref: env:NEWCLOUD_KEY }
    quirks: { supports_stream_usage: true, max_tokens_field: max_tokens }
```

`quirks` is a short, closed list of known differences (field names, whether `stream_options` is accepted, whether `tool_choice: "required"` works). Add a new quirk flag only when a second provider needs it.

**Path B: a new native format.** Follow this checklist:

1. Copy `provider/_template/`, which contains a skeleton adapter, test file, and empty fixture folders.
2. Record real fixtures (§18.2) for: simple text, streaming text, tool call, streaming tool call, image, error 400, error 429, and a mid-stream error if the provider has one.
3. Implement `BuildRequest` until the request golden tests pass.
4. Implement `ParseResponse` and the stream decoder until the response golden tests pass.
5. Implement `ParseError` until the error table test passes.
6. Run the shared **conformance suite** (§18.4) against the new provider through the gateway.

The shared suite does most of the checking; the adapter author only writes mapping code.

### 7.5 Translation pitfalls to design for

- **Message merging.** Anthropic and Gemini require alternating roles. Merge consecutive user messages (including tool results) into one message with multiple parts.
- **Tool-call IDs.** OpenAI IDs (`call_...`) and Anthropic IDs (`toolu_...`) differ, and Gemini historically had no IDs. Keep the original ID when possible. When the provider has none, synthesize a deterministic one (index-based) and map it back on the next turn.
- **Stop reasons.** Map `end_turn`/`stop_sequence` → `stop`, `max_tokens` → `length`, `tool_use` → `tool_calls`, safety blocks → `content_filter`. Keep the raw value in logs.
- **Multiple choices (****`n > 1`****).** Most non-OpenAI providers don't support it. Reject with 400 rather than fan out silently (fanning out multiplies cost).
- **Images by URL.** Providers that need bytes force the gateway to fetch. Make fetching opt-in, size-limited, timeout-limited, and SSRF-guarded (§16.1).

### 7.6 Passthrough mode

Passthrough means: **the client speaks the provider's native API and the gateway forwards it almost untouched.** Path prefixes select it: `/openai/*`, `/anthropic/*`, `/gemini/*`, `/bedrock/*`.

Why it matters:

- **Zero translation risk.** New provider features (a new content block type, a new beta header) work the day they ship.
- **Cheapest path.** No full JSON decode. Read `model` (for routing and authorization) and `stream`, swap auth headers, and copy bytes. In Go, `httputil.ReverseProxy` with `FlushInterval: -1` (flush after every write) does most of the work. For usage, parse only the final usage event.
- **The Responses API and other stateful APIs** can be supported on day one this way.

What still applies in passthrough: authentication, model allowlist, rate limits, usage accounting (parsed from the known usage events), logging, and header allowlisting. What doesn't: fallbacks to a different provider (the format is fixed), caching (v1), and capability emulation.

```mermaid
flowchart LR
  subgraph Unified[Unified mode]
    U1[OpenAI-shaped request] --> U2[decode to canonical] --> U3[adapter encode] --> U4[any provider]
  end
  subgraph Pass[Passthrough mode]
    P1[native request] --> P2[peek model + stream<br/>swap auth] --> P3[same provider]
  end
```

---

## 8. Streaming, from first principles

### 8.1 What SSE actually is

Server-Sent Events (SSE) is a plain-text format sent over a long-lived HTTP response with `Content-Type: text/event-stream`. The rules, from the [WHATWG HTML spec](https://html.spec.whatwg.org/multipage/server-sent-events.html#parsing-an-event-stream):

- The stream is UTF-8 text made of **lines**. A line ends with `\r\n`, `\n`, or `\r`.
- A line `field: value` sets a field. Fields: `data`, `event`, `id`, `retry`. One space after the colon is removed.
- Several `data:` lines in one event are joined with `\n`.
- A line starting with `:` is a **comment**. Servers use comments as keep-alive pings.
- A **blank line dispatches** the event.

Example (Anthropic):

```
event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}

```

The key fact for parsing: **TCP gives you bytes, not events.** One network read can contain half an event, three events, or an event split in the middle of a UTF-8 character. The parser must keep leftover bytes between reads.

### 8.2 An incremental SSE parser

Design:

- Read from the upstream body into a fixed buffer (for example 4 KB, pooled).
- Scan for line endings. For each complete line, update the current event. On a blank line, emit the event.
- Keep any incomplete line at the front of the buffer and read more.
- **Cap the line length** (for example 1 MB). A provider bug or attack that never sends a newline must not grow memory forever. Over the cap, fail the stream with an error.
- Return `data` as a slice into the buffer (borrowed, no copy). Copy only when an event spans several `data:` lines, which is rare.

Go's `bufio.Scanner` with a custom split function does most of this, but it doesn't treat a lone `\r` as a line ending by default. A \~100-line hand-written parser is worth writing yourself because it's the most fuzz-worthy code in the gateway (§18.3).

```go
// Sketch: the core loop of an SSE reader.
func (p *SSEReader) Next() (Event, error) {
    p.ev.reset()
    for {
        line, err := p.readLine() // returns a slice into p.buf, handles \r, \n, \r\n
        if err != nil {
            return Event{}, err // io.EOF mid-event means a truncated stream
        }
        if len(line) == 0 { // blank line: dispatch
            if p.ev.hasData {
                return p.ev.snapshot(), nil
            }
            continue
        }
        if line[0] == ':' { // comment / keep-alive
            p.lastActivity = time.Now() // still counts for the idle timeout
            continue
        }
        field, value := splitField(line) // "data: x" -> ("data", "x")
        p.ev.apply(field, value)
    }
}
```

### 8.3 Re-encoding without buffering

For each canonical `StreamEvent`, the OpenAI edge encoder writes one `data: {...}\n\n` frame and flushes. Rules:

- **Write with a reusable encoder.** Pre-compute the constant prefix for this response, such as `{"id":"chatcmpl-...","object":"chat.completion.chunk","created":...,"model":"...","choices":[{"index":0,"delta":{"content":`, and then append only the JSON-escaped delta text and a suffix. That's how you avoid building a struct and calling a reflection-based marshaller per token. (Make sure the escaping is correct: quotes, backslashes, control characters, and invalid UTF-8.)
- **Flush after every event.** In Go: `http.NewResponseController(w).Flush()`. Without a flush, `net/http` holds output in a few-KB buffer before sending, and the user sees tokens arrive in bursts.
- **Set headers before the first byte**: `Content-Type: text/event-stream`, `Cache-Control: no-cache`, and `X-Accel-Buffering: no` (tells NGINX in front of you not to buffer).
- **Pass through upstream keep-alive comments** as your own `: ping` comments, so client and middlebox idle timers don't fire during long reasoning pauses.

### 8.4 Backpressure

Backpressure means a slow consumer slows the producer instead of making the middle store everything. With a direct loop (read upstream → translate → write client), you get it for free:

- If the client reads slowly, `Write` blocks once the kernel socket buffer is full.
- While blocked, the loop doesn't read from upstream, so the upstream TCP window fills and the provider's server slows down.
- Memory per stream stays at one buffer.

The anti-pattern is a goroutine reading upstream into an **unbounded** channel while another writes to the client. A slow client then makes the channel (and memory) grow without limit. If you need a goroutine split (for example, to run the idle timer), use a channel with capacity 1 to a few events, never unbounded.

### 8.5 Cancellation: client disconnects

When the client goes away (closed tab, SDK timeout), you must **stop the upstream call** immediately. Otherwise you keep paying for tokens nobody reads and keep the connection busy.

- In Go, `r.Context()` is canceled when the client connection closes. Build the upstream request with that context (or a child of it). The transport then aborts the upstream request and closes or resets the stream.
- A write error to the client is also a disconnect signal. On the first write error, cancel the context and stop.
- Record `client_cancelled=true` and the tokens received so far in the usage record. Some providers bill for tokens generated before cancellation. Estimate output tokens from what you streamed, and mark the estimate as such.

In Rust/Tokio, dropping the response future cancels it. Make sure the upstream body stream is owned by the task that drops, not detached in a separate spawned task.

### 8.6 Three different timeouts

A single "timeout" can't describe a stream. You need three, set per deployment:

| Timeout | Measures | Typical setting **\[our target\]** | Implemented with |
| --- | --- | --- | --- |
| **Connect / TTFB** (time to first byte: response headers) | Is the provider alive and accepting work? | 10–30 s (reasoning models may queue) | `Transport.ResponseHeaderTimeout`, dialer timeout, TLS handshake timeout |
| **Idle (inter-chunk)** | Did the stream stall? | 30–120 s (reasoning pauses can be long; pings count as activity) | A timer reset on every upstream read; on fire, cancel the context |
| **Total** | Upper bound on the whole request | 10 min default, per-key override | `context.WithTimeout` |

Don't use `http.Client.Timeout`: it covers reading the whole body, so it would kill every long stream. On the server side, don't set `http.Server.WriteTimeout`. Instead, extend a per-request write deadline after each successful write with `ResponseController.SetWriteDeadline`, so a client that stops reading can't hold the stream forever.

### 8.7 Bedrock's event-stream framing

Bedrock's streaming APIs don't use SSE. They use AWS's binary **event-stream** format ([Smithy: Amazon Event Stream](https://smithy.io/2.0/aws/amazon-eventstream.html)). Each message is:

```
+----------------+----------------+----------------+-------------+---------+----------------+
| total_len (4B) | headers_len(4B)| prelude CRC(4B)| headers ... | payload | message CRC(4B)|
+----------------+----------------+----------------+-------------+---------+----------------+
  big-endian u32   big-endian u32   CRC32 of first 8 bytes         CRC32 of all preceding bytes
```

- Headers are typed key/value pairs. The ones that matter: `:message-type` (`event` or `exception`), `:event-type` (`messageStart`, `contentBlockDelta`, `contentBlockStop`, `messageStop`, `metadata`), and `:content-type`.
- The payload is JSON for that event.
- Decoding is simple and fully incremental: read 12 bytes, check the prelude CRC, read `total_len - 12` more bytes, check the message CRC, parse headers, and emit. Cap `total_len` (for example 16 MB) before allocating, so a corrupt length can't make you allocate gigabytes.
- `:message-type: exception` with `:exception-type: throttlingException` (and others) is a mid-stream error. Map it to the canonical `Error` event.

Writing this decoder yourself (\~150 lines with tests) is a good exercise. It's binary framing with checksums, and it fuzzes well. You need SigV4 signing for the request too. Implement it once from the [AWS SigV4 docs](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv.html), or use the small `aws-sdk-go-v2/aws/signer/v4` package if you'd rather not.

### 8.8 Ending a stream correctly

- **Success:** final chunk with `finish_reason`, then the usage chunk if requested, then `data: [DONE]\n\n`.
- **Upstream error after the first byte:** you can't change the HTTP status (200 is already sent). Send an SSE event with an OpenAI-style `{"error":{...}}` payload, then close. The OpenAI SDKs raise an error when they see an `error` object in a stream chunk. Verify this per SDK in the conformance suite (§18.4).
- **Truncated upstream (EOF without a terminal event):** treat it as an error, not success. Log `stream_truncated=true`.

---

## 9. Performance and memory

### 9.1 Upstream connection pooling and HTTP/2

A new TLS connection to a provider costs a TCP handshake plus a TLS handshake: one to two network round trips and real CPU. Pingora's TTFB gains came mostly from **better connection reuse**, not faster code ([Cloudflare Pingora](https://blog.cloudflare.com/how-we-built-pingora-the-proxy-that-connects-cloudflare-to-the-internet/)). For Go:

- Use **one shared** **`http.Transport`** per upstream host (or one global one), never one per request.
- `http.Transport`'s default `MaxIdleConnsPerHost` is **2** (`DefaultMaxIdleConnsPerHost` in `net/http`). Under concurrency, extra connections are closed after use and rebuilt, so you pay handshakes constantly. Raise it (for example 256) and set `MaxConnsPerHost` as a safety cap.
- **HTTP/2** multiplexes many streams over one TCP+TLS connection. Go's `http.Transport` negotiates HTTP/2 via ALPN automatically if you don't supply a custom `TLSClientConfig`. If you do supply one, set `ForceAttemptHTTP2: true`. Servers limit concurrent streams per connection (`SETTINGS_MAX_CONCURRENT_STREAMS`). Go's transport opens another connection when that limit is reached unless `StrictMaxConcurrentStreams` is set.
- Trade-off: with HTTP/2, one lost packet stalls every stream on that connection (TCP head-of-line blocking). For a gateway with hundreds of concurrent streams to one provider, a small pool of HTTP/2 connections beats both one huge connection and hundreds of HTTP/1.1 connections. Make the pool size configurable and measure.
- Set `TCP_NODELAY` on sockets (Go does by default on TCP connections). The ENTERPILOT benchmark notes that TensorZero's server leaves Nagle on, adding delayed-ACK stalls on keep-alive connections. That's a one-line bug you should test for explicitly (§18.5).

### 9.2 Buffer pools

Every request needs a few buffers: the request body, the upstream read buffer, and the write buffer for re-encoding. Allocating them per request creates garbage the GC must collect. A **pool** reuses them:

- `sync.Pool` of `*bytes.Buffer` or `*[]byte` in size classes (4 KB, 64 KB, 1 MB). Return a buffer to its class on completion.
- **Don't return huge buffers to the pool.** A 20 MB image request would pin 20 MB forever. Drop buffers above the largest class and let the GC take them.
- `sync.Pool` is cleared across GC cycles, so it can't leak, but it also doesn't guarantee reuse. That's fine.
- In Rust, `bytes::BytesMut` with `split()`/`freeze()` gives you the same reuse without a pool in many cases; a per-worker slab or `object-pool` crate covers the rest.

### 9.3 Don't fully decode JSON on the hot path

A full decode allocates a node or struct for every field and string in the request. For a 100 KB prompt that's thousands of allocations you never use. Three levels of laziness:

| Mode | What you need | Technique (Go) | Technique (Rust) |
| --- | --- | --- | --- |
| Passthrough | `model`, `stream`, maybe rewrite `model` | `gjson.GetBytes` to read; `sjson.SetBytes` to replace one value in place | `serde_json` into a struct with only those fields plus `#[serde(flatten)] rest: Box<RawValue>`-style capture, or a byte-level scanner |
| Unified, OpenAI-compatible upstream | Change `model`, add `stream_options`, strip unknown fields | Decode into a struct whose large fields (`messages`, `tools`) are `json.RawMessage`, i.e. left as raw bytes | Same with `&RawValue` borrowed from the input buffer |
| Unified, translated upstream (Anthropic, Gemini, Bedrock) | Full message structure | Full typed decode is unavoidable; decode into reusable structs, keep text as `[]byte` slices of the input where possible | `serde` with `#[serde(borrow)] &str` fields borrowing from the input |

On the response side, the same principle applies: for OpenAI-compatible upstreams in unified mode, most chunks can be forwarded **byte for byte** after checking whether they carry `usage`. A check for the bytes `"usage":{` before parsing anything is enough to skip \~99% of chunks.

About JSON libraries: Go's `encoding/json` (v1) uses reflection and is slower than alternatives. An experimental `encoding/json/v2` shipped in Go 1.25 behind `GOEXPERIMENT=jsonv2`; check its status in your Go version. `bytedance/sonic` is faster on amd64/arm64 but uses JIT and assembly, which adds risk. Start with the standard library plus `json.RawMessage` and `gjson`, profile, and switch only the hot spots.

### 9.4 A per-request memory budget **\[estimate\]**

Back-of-envelope cost of one in-flight streaming request in Go. Measure it with the harness; these figures are my estimates from the default buffer sizes and must be checked:

| Item | Approximate size | Notes |
| --- | --- | --- |
| Server connection goroutine stack | 2–8 KB | starts at 2 KiB, grows as needed |
| Server `bufio` reader and writer | \~8 KB | `net/http` defaults, 4 KB each |
| Upstream read goroutine(s) and transport buffers | 4–16 KB | depends on HTTP/1.1 vs HTTP/2 |
| TLS record buffers (if the gateway terminates TLS, plus the upstream side) | up to \~16 KB per direction per conn | TLS records max out at 16 KB; shared across streams on HTTP/2 |
| SSE parse buffer + encode buffer | 8 KB (pooled) |  |
| Request body kept for retries | = body size | 4 KB to 20+ MB; **dominant term for vision** |
| Per-request structs (context, record, canonical request) | 2–10 KB |  |
| **Total excluding body** | **\~30–60 KB** | consistent with the 64 KB **\[our target\]** |

Design consequences:

- **Bodies dominate.** Keep the body only while retries are possible (until first byte out). Release the pooled buffer when committed.
- **Big images:** set a per-key `max_body_bytes` (for example 25 MB default, stricter for public keys) and count in-flight body bytes globally. When over a global cap (for example 512 MB), reject new large requests with 503 instead of letting RSS climb into the OOM killer.
- For passthrough without retries, stream the request body straight upstream (`req.Body = r.Body`) and never hold it.

### 9.5 Go runtime settings

- Set `GOMEMLIMIT` to about 80–90% of the container memory limit, and keep `GOGC` at the default 100 at first. The soft limit keeps the heap under the container limit during bursts; GOGC keeps GC frequency sane when memory is plentiful ([Go GC guide](https://go.dev/doc/gc-guide)).
- If profiles show GC CPU is high and memory is plentiful, raise GOGC (for example 200) and let the limit protect you. Don't use `GOGC=off` with a shared or unknown memory budget.
- `GOMAXPROCS`: Go 1.25 made the default respect the container's CPU limit (cgroup quota); on older versions use `go.uber.org/automaxprocs`. Check which applies to your Go version.

### 9.6 How to measure

You can't hit memory or latency targets without a harness. Build it first (milestone M0).

**Mock upstream.** A tiny server that implements the OpenAI, Anthropic, Gemini, and Bedrock streaming endpoints with configurable TTFT, tokens per second, token count, chunk size, error rate, and stall injection. Benchmark against the mock, never against a real provider (the cost and variance would swamp the gateway's overhead). Both Helicone and Bifrost benchmarked against mocks ([Helicone benchmarks](https://github.com/Helicone/ai-gateway/blob/main/benchmarks/README.md), [Bifrost benchmarks](https://www.getmaxim.ai/docs/bifrost/overview/benchmarks)).

**Load generators.**

- `oha` (Rust CLI) or `vegeta` (Go): fixed-rate HTTP load with latency histograms. Use a fixed **rate**, not a fixed number of workers, so you see queuing (this avoids "coordinated omission", where a closed-loop load tester hides latency by sending less when the server slows).
- `k6`: scripted scenarios, such as 2,000 virtual users each holding a 30-second stream, to measure memory at concurrency.

**Overhead.** Run the same load directly against the mock and through the gateway; overhead is the difference at each percentile. LiteLLM describes the same delta method ([LiteLLM: sub-millisecond proxy overhead](https://docs.litellm.ai/blog/sub-millisecond-proxy-overhead)). For streaming, measure TTFT and inter-chunk gaps on the client.

**Memory.**

- Idle RSS from `/proc/<pid>/status` (`VmRSS`) after startup.
- RSS at N concurrent streams (N = 100, 1,000, 5,000), plotted as a line: the slope is your real per-stream cost.
- Go: `net/http/pprof` heap and allocation profiles (`go tool pprof -alloc_space`), `runtime/metrics`, and `GODEBUG=gctrace=1` to see GC frequency and pause times.
- Rust: `heaptrack` or `bytehound` for allocations; `dhat` for allocation counts in tests.

**CPU.** Flame graphs (`go tool pprof -http` or `perf` + `inferno`/`cargo flamegraph` for Rust). Expect TLS, JSON, and syscalls on top. If your own code is on top, something is wrong.

**Allocation budgets in tests.** Go: `testing.AllocsPerRun` on the stream translator. Assert, for example, "≤ 2 allocations per text-delta event". This turns performance into a regression test.

---

## 10. Reliability: timeouts, retries, fallbacks, circuit breakers, load balancing

### 10.1 Vocabulary

- A **deployment** is one concrete target: (provider, upstream model, base URL, key). For example, "Azure East US, gpt-4o deployment, key #2".
- A **model group** (alias) is what the client asks for, such as `smart`, and maps to an ordered or weighted list of deployments.
- A **retry** sends the same request to the same or another deployment in the same group.
- A **fallback** moves to the next group, such as `smart` → `fast`, usually a different model.

### 10.2 What to retry

| Failure | Retry? | Why |
| --- | --- | --- |
| Connection refused / DNS / TLS failure | Yes, another deployment | The request never reached the provider: no duplicate cost. |
| Timeout before response headers | Yes, carefully | The provider may be processing and billing it. Count it against the budget. |
| 429 | Yes, **another key or deployment**; same one only after `Retry-After` | Rate limits are per key or org; another key may have room. |
| 500, 502, 503, Anthropic 529 overloaded | Yes | Transient on the provider's side. |
| 400, 404, 422 (bad request, unknown model, context too long) | **No** | The same request fails everywhere. Exception: "context length exceeded" can fall back to a bigger-context group if configured. |
| 401, 403 | No retry on that key; mark the key unhealthy and alert | A broken key isn't transient. |
| Any error **after the first byte went to the client** | **No** | The response is committed (§10.3). |

Use **exponential backoff with jitter** (randomness) between attempts: random in \[0, base × 2^attempt\], capped. Without jitter, every client retries at the same instant and causes another spike (the thundering herd).

### 10.3 Retry budgets and the streaming commit point

Retries amplify load: if every request retries 3 times during an outage, the struggling provider gets 4× traffic. A **retry budget** caps retries to a fraction of normal traffic, for example "retries ≤ 20% of requests over the last 10 seconds, plus a minimum of 10/s". Envoy and Finagle use this pattern. Implement it as a token bucket that requests fill and retries drain.

Streaming adds a **commit point**: once you've written the first byte to the client, you can't retry transparently, because the client has already seen part of an answer and a second answer would duplicate or contradict it. So:

- Retry freely **before** the first byte: connect errors, error statuses, and even a stream that fails before its first content event (you can wait for the first event before writing headers to the client, at the cost of a little TTFT).
- **After** the first byte, a failure becomes an in-stream error event (§8.8).

### 10.4 Idempotency

LLM calls are **not idempotent** in cost: if a request reached the provider and you retry, you may pay twice, even though the client sees one answer. That's acceptable for transient failures but must be **visible**: log every attempt with its status and any usage, and count retried tokens in cost accounting. Accept an optional client `Idempotency-Key` header: if the same key arrives again while the first request is still running or recently finished (non-streaming only), return the stored result instead of calling again. Defer this to post-v1.

### 10.5 Circuit breakers

A **circuit breaker** stops sending traffic to a deployment that keeps failing, so you fail fast instead of waiting for timeouts, and the deployment gets time to recover.

```mermaid
stateDiagram-v2
  [*] --> Closed
  Closed --> Open: error rate > threshold over window<br/>(e.g. ≥50% of ≥20 requests in 30s)
  Open --> HalfOpen: cooldown elapsed (e.g. 30s, then exponential)
  HalfOpen --> Closed: probe requests succeed
  HalfOpen --> Open: a probe fails
```

- Keep one breaker **per deployment** (provider + key + model), not per provider. One bad key shouldn't take out the provider.
- Count only failures that indicate deployment health: 5xx, 529, timeouts, and connect errors. A 400 is the client's fault and must not open the breaker. A 429 should put the deployment in a **cooldown** until its `Retry-After` or reset header, separate from the breaker. LiteLLM calls this cooldown ([LiteLLM: life of a request](https://docs.litellm.ai/docs/proxy/architecture)).
- Implement with atomic counters in a ring of time buckets (for example 10 buckets of 3 s). No locks on the hot path.

### 10.6 Load balancing across keys and deployments

| Strategy | How | When |
| --- | --- | --- |
| Weighted random | pick with probability ∝ weight | Default. Simple, stateless, good enough. |
| Least in-flight | pick the deployment with fewest active requests | Long streams of very different lengths. |
| **P2C + EWMA latency** (power of two choices) | pick two at random, send to the one with the lower exponentially weighted moving average latency (or in-flight × latency) | Best general choice for varied latency. Helicone's gateway uses P2C with PeakEWMA ([Helicone AI Gateway](https://github.com/Helicone/ai-gateway/)). |
| Rate-limit-aware | prefer keys with more `x-ratelimit-remaining-tokens` | Many keys on the same provider. |
| Cost-ordered | cheapest healthy first | When quality is equivalent. |

P2C works well because comparing just two random candidates avoids herding onto the single "best" one while still avoiding bad ones. The math: it gets exponentially better load balance than one random pick, with very little state ([Mitzenmacher, The Power of Two Choices in Randomized Load Balancing](https://www.eecs.harvard.edu/~michaelm/postscripts/mythesis.pdf)).

For streaming, measure **TTFT** for the EWMA, not total latency (total latency mostly reflects output length, which the client chose).

### 10.7 Health checks

- **Passive health** (from real traffic, via breakers and cooldowns) is the main signal. It's free and accurate.
- **Active probes** cost money if they generate tokens. Probe cheap endpoints (`GET /v1/models`) every 30–60 s only for deployments whose breaker is open, as the half-open check, so you don't spend user traffic on recovery tests.

### 10.8 Fallback configuration example

```yaml
routes:
  smart:
    strategy: p2c_ewma
    deployments:
      - { model: anthropic/claude-sonnet, weight: 3 }
      - { model: bedrock/claude-sonnet,   weight: 1 }
    retry: { max_attempts: 3, budget_ratio: 0.2, backoff: { base: 200ms, max: 2s } }
    fallback: [ openai/gpt-4o ]               # different model family, last resort
    fallback_on: [ rate_limited, unavailable, context_length_exceeded ]
```

OpenRouter exposes similar controls to its clients (`provider.order`, `allow_fallbacks`, a `models` list for model fallbacks) ([OpenRouter provider routing](https://openrouter.ai/docs/guides/routing/provider-selection), [model fallbacks](https://openrouter.ai/docs/guides/routing/model-fallbacks)). Accept those request fields as optional per-request overrides, within what the key is allowed to use.

---

## 11. Rate limiting and quotas

### 11.1 What you're limiting

Four different things that are easy to mix up:

1. **Requests per minute (RPM)** per virtual key. Protects the gateway and providers from floods.
2. **Tokens per minute (TPM)** per key. Matches how providers limit you, so one tenant can't use up the shared provider quota.
3. **Spend budgets** ($ per day or month) per key, team, or user. Limits cost.
4. **Concurrency** (in-flight streams) per key. Protects memory, because long streams consume memory for their whole duration (§9.4).

### 11.2 Algorithms

| Algorithm | Idea | Pros | Cons |
| --- | --- | --- | --- |
| Fixed window | count per minute bucket, reset at :00 | Trivial | Allows 2× burst across the boundary |
| Sliding window log | store every timestamp | Exact | Memory grows with traffic |
| Sliding window counter | weighted mix of current and previous window counts | Cheap, smooth | Approximate |
| **Token bucket** | bucket refills at rate r up to capacity b; a request takes n tokens | Allows bursts up to b, then steady r; amounts can vary (good for LLM tokens) | Two numbers of state |
| **GCRA** (generic cell rate algorithm) | token bucket expressed as one "theoretical arrival time" timestamp | One number of state, one atomic compare-and-swap; easy in Redis | Slightly harder to reason about |

**Choose the token bucket (implemented as GCRA)** because LLM requests have variable cost: a request costs its token count, not 1. GCRA stores a single timestamp per key, so the in-memory version is an `atomic.Int64` and the Redis version is a short Lua script.

### 11.3 Counting tokens: estimate first, settle later

You don't know a request's token cost until it finishes, but you have to decide whether to admit it when it starts. Use a **reservation**:

1. **Estimate** at admission: input tokens ≈ prompt bytes ÷ 4 (OpenAI's rough English rule of thumb is about 4 characters per token; it's inaccurate for code, CJK text, and images), plus output reservation = `max_tokens` (or a per-model default).
2. **Reserve** the estimate from the bucket. If it doesn't fit, return 429 with `Retry-After` computed from the bucket.
3. **Settle** when usage arrives: refund (estimate − actual), or take the overshoot (allowing the bucket to go negative, so the next request waits).

Real tokenizers per provider (tiktoken for OpenAI; Anthropic offers a count-tokens endpoint) improve the estimate, but they cost CPU or a network call. The reservation-and-settle approach makes accuracy less important, because errors are corrected right after. Start with the byte heuristic.

### 11.4 Budgets (spend)

- Cost = input tokens × input price + cached input × cached price + output tokens (including reasoning) × output price. Prices come from a **price table** in config, versioned. Portkey publishes open-source pricing data for many models you can seed it from ([Portkey gateway README](https://github.com/Portkey-AI/gateway/)).
- Budgets are checked at admission (is the key already over?) and charged at settlement. A request in progress can overshoot by its own size; that's accepted, and it's how hosted products work too.
- Persist spend asynchronously (batched every few seconds) to SQLite or Postgres. On restart, reload from the store. A crash loses at most one batch window of spend; document that.

### 11.5 In-memory first, Redis optional

- **One instance:** in-memory buckets in a sharded map (for example 64 shards each with its own mutex, or `sync.Map` for read-mostly). Zero network cost.
- **Several instances:** limits must be shared or each instance enforces 1/N of the limit.
  - Option A, **local 1/N split**: each of N instances enforces limit/N. No shared state, but unfair when traffic is uneven. Fine for 2–3 instances.
  - Option B, **Redis GCRA**: one round trip per admission, about 0.2–1 ms in the same zone **\[estimate\]**. Use a script so check-and-update is atomic.
  - Option C, **local buckets with periodic sync**: each instance consumes locally and pushes deltas to Redis every 100 ms. Very cheap, small overshoot. LiteLLM uses a similar buffered approach for spend updates ([LiteLLM production best practices](https://docs.litellm.ai/docs/proxy/prod)).
- **If Redis is down:** fail open to local limits (with a warning metric). Never fail every request because the limiter's store is unreachable, unless a key's config explicitly requires a hard limit.

Kong's AI rate-limiting plugin offers local, cluster, and Redis strategies and can limit by tokens or cost ([Kong AI Rate Limiting Advanced](https://developer.konghq.com/plugins/ai-rate-limiting-advanced/)). Envoy AI Gateway sends token usage to Envoy's global rate-limit service, which is backed by Redis ([Envoy AI Gateway data plane](https://github.com/envoyproxy/ai-gateway/blob/53e58b4e/site/docs/concepts/architecture/data-plane.md)).

---

## 12. Auth and multi-tenancy

### 12.1 Virtual keys

A **virtual key** is a gateway-issued key that clients use instead of real provider keys. The gateway maps it to a tenant, its permissions, and its limits, then injects the real provider key upstream.

Format: `gw_<env>_<keyid>_<secret>`, for example `gw_live_7Hk2_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx`.

- `keyid` is a short public identifier for logs and lookups. It's safe to show.
- `secret` is 32 random bytes (256 bits), base62-encoded.
- **Store only** **`SHA-256(secret)`**, never the secret. Because the secret is 256 bits of randomness, a fast hash is enough. Slow password hashes (bcrypt, Argon2) exist to protect low-entropy human passwords from guessing, which doesn't apply here, and they would add milliseconds to every request.
- Look up by `keyid`, compare hashes with `subtle.ConstantTimeCompare` so response timing doesn't leak how many bytes matched.
- The prefix makes leaked keys easy to find with secret scanners (GitHub secret scanning uses prefixes like this).

Key record (in the config snapshot or the store):

```yaml
keys:
  - id: 7Hk2
    hash: sha256:9f2c...                      # of the secret part
    tenant: team-mobile
    models: [smart, fast, text-embedding-3-small]
    limits: { rpm: 600, tpm: 200000, concurrency: 50, max_body_bytes: 10MB }
    budget: { usd_per_month: 200 }
    expires: 2027-06-30
    metadata: { owner: "ashik", env: "prod" }
```

Tenancy hierarchy: **org → team → key**, with limits checked at every level that has one (a team budget caps all its keys together).

### 12.2 Provider key storage

- Provider keys never live in the config file in plain text. Config holds a **reference**: `secret_ref: env:OPENAI_KEY_1`, `file:/run/secrets/openai`, or later `vault://...`, `awssm://...`.
- Resolve references at load and reload. Keep resolved keys in memory only.
- Support **multiple keys per provider** (for rate-limit headroom and rotation) with weights. Rotation: add the new key, shift weight, remove the old one, all via hot reload with no restart.
- For Vertex (OAuth service accounts) and Bedrock (AWS credentials, possibly IAM roles), the "key" is a **credential provider** that refreshes tokens in the background before they expire. Never refresh on the request path.

### 12.3 Never log keys: redaction

Build redaction into the logging layer so nobody can forget it:

- Header **allowlist** for logs (only `content-type`, `user-agent`, and the request id are logged), instead of a denylist.
- Always strip `Authorization`, `x-api-key`, `api-key`, `x-goog-api-key`, `Proxy-Authorization`, cookies, and AWS signature headers. Remove the `key=` query parameter Gemini allows.
- Make keys an opaque type (`type Secret struct{ v string }`) whose `String()` and `MarshalJSON()` return `"***"` (masked), so a stray `log.Printf("%v", cfg)` can't leak them.
- Prompt and response bodies: **off by default** in logs. Opt in per key, with size caps and optional PII redaction (§16.4).

---

## 13. Caching

### 13.1 Exact-match cache

If the same request arrives again, return the stored response without calling the provider.

- **When it helps:** repeated identical prompts (tests, evals, retries from flaky clients, popular fixed queries), temperature 0 or deterministic tasks.
- **When it's wrong:** when the client wants a fresh sample (temperature \> 0, creative tasks). So caching must be **opt-in**, per key or per request. Cloudflare AI Gateway also disables caching by default and controls it with headers (`cf-aig-cache-ttl`, `cf-aig-skip-cache`, `cf-aig-cache-key`) ([Cloudflare AI Gateway caching](https://developers.cloudflare.com/ai-gateway/features/caching/)). Copy that model: `x-gateway-cache: ttl=3600` / `skip`.

**Cache key** = SHA-256 of a **canonical serialization** of only the fields that affect output:

- Include: resolved upstream model (not the alias, because aliases change), messages, tools, tool_choice, response_format, temperature, top_p, max_tokens, stop, seed, reasoning settings.
- Exclude: `user`, metadata, `stream` (serve streaming and non-streaming from the same entry), request ids.
- Include the **tenant id**, so one tenant can never read another's cached answer. Sharing a cache across tenants leaks prompts.
- Canonicalize: sorted object keys, normalized numbers, no whitespace. Otherwise `{"a":1,"b":2}` and `{"b":2,"a":1}` miss each other.

**Storage:** an in-memory LRU with a byte-size cap (for example 64 MB), holding values as flat compressed byte slices (few pointers for the GC to scan: the Discord lesson), plus optional Redis for shared caching.

### 13.2 Streaming replay

Store the **final assembled response** (content, tool calls, usage, finish reason), not the raw upstream chunks. On a hit:

- Non-streaming client: return it as JSON.
- Streaming client: **synthesize** a stream by cutting the content into chunks (for example 20–50 characters each) and sending them without delay, ending with usage and `[DONE]`.
- Report usage as the original token counts but **cost as zero**, with `x-gateway-cache: hit`, so dashboards can separate savings from spend.

Only store successful, complete responses (`finish_reason` stop or tool_calls, never truncated streams or errors).

### 13.3 Semantic cache: optional, and why it's tricky

A semantic cache embeds the prompt as a vector and returns a cached answer if a stored prompt is "similar enough". Portkey and Kong both offer one ([Kong AI Semantic Cache](https://developer.konghq.com/plugins/ai-semantic-cache/)). Problems from first principles:

- **Similar isn't the same.** "What's the capital of Australia?" and "What's the capital of Austria?" can be very close in embedding space. A threshold that catches paraphrases also returns wrong answers, and no threshold is safe for every domain.
- **Conversation context.** In multi-turn chats the last message ("and what about tomorrow?") means nothing without history. Embedding the whole history makes hits rare.
- **Cost and latency on every miss.** An embedding call (network round trip, cost) plus a vector search on every request, most of which miss.
- **Tenant isolation and privacy.** It needs a vector store holding prompts.
- **Memory.** An in-process vector index is a large long-lived heap: exactly what to avoid in Go.

Verdict: **not in v1**. If added later, make it a plugin (§17) using an external vector store, scoped per tenant and per route, with conservative thresholds and a header showing the similarity score.

---

## 14. Observability

### 14.1 Three signals

- **Logs:** one structured record per request (JSON lines), so you can search for any single request.
- **Metrics:** aggregated numbers (counters and histograms) for dashboards and alerts. Cheap and always on.
- **Traces:** a timeline of one request across services (gateway span → upstream call span), so you can see where time went.

### 14.2 The per-request record

```json
{
  "ts": "2026-11-25T08:07:00.123+05:30",
  "request_id": "req_01J...",
  "key_id": "7Hk2", "tenant": "team-mobile",
  "route": "smart", "provider": "anthropic", "upstream_model": "claude-sonnet-4-5",
  "mode": "unified", "stream": true,
  "status": 200, "attempts": 2, "fallback_used": false,
  "ttfb_ms": 412, "ttft_ms": 455, "total_ms": 8120,
  "tokens": { "input": 1834, "output": 612, "reasoning": 0, "cached_input": 1024 },
  "cost_usd": 0.01468,
  "cache": "miss", "client_cancelled": false, "stream_truncated": false,
  "error_type": null
}
```

No prompts, no responses, no keys by default (§12.3).

### 14.3 Metrics

Prometheus-style metrics on `/metrics` (a separate admin port, not the public one):

| Metric | Type | Labels |
| --- | --- | --- |
| `gateway_requests_total` | counter | route, provider, model, status_class, stream |
| `gateway_request_duration_seconds` | histogram | route, provider, model |
| `gateway_ttft_seconds` | histogram | provider, model |
| `gateway_output_tokens_per_second` | histogram | provider, model |
| `gateway_tokens_total` | counter | provider, model, type (input/output/reasoning/cached) |
| `gateway_cost_usd_total` | counter | provider, model, tenant |
| `gateway_upstream_errors_total` | counter | provider, deployment, error_type |
| `gateway_circuit_state` | gauge | deployment |
| `gateway_inflight_requests`, `gateway_inflight_body_bytes` | gauge |  |
| `gateway_log_dropped_total` | counter | sink |

**Label cardinality:** labels like `tenant` or `key_id` create one time series per value. With thousands of keys, that explodes metric memory in the gateway and the metrics backend. Put per-key detail in logs and keep metric labels to bounded sets (providers, models, routes), or cap and bucket tenants.

### 14.4 OpenTelemetry and the GenAI semantic conventions

OpenTelemetry (OTel) is the vendor-neutral standard for traces and metrics. Its **GenAI semantic conventions** define standard attribute names for LLM calls, so any OTel backend (Langfuse, Grafana, Datadog, Honeycomb) understands your spans:

- Span name: `{gen_ai.operation.name} {gen_ai.request.model}`, for example `chat claude-sonnet-4-5`.
- Attributes: `gen_ai.operation.name`, `gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.request.max_tokens`, `gen_ai.request.temperature`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.response.finish_reasons`.
- Metrics: `gen_ai.client.operation.duration`, `gen_ai.server.time_to_first_token`, and token usage.

**Caution:** the GenAI conventions are still in development and change. For example, the token usage histogram `gen_ai.client.token.usage` was recently replaced by separate input and output token counters in the GenAI conventions repo ([semantic-conventions-genai: token metrics](https://github.com/open-telemetry/semantic-conventions-genai/blob/main/docs/gen-ai/gen-ai-token-metrics.md)). Keep the attribute names in one file so you can follow the spec as it changes. Don't put prompt content in span attributes by default.

### 14.5 Async shipping that never blocks

```mermaid
flowchart LR
  H[Request handler] -->|select with default: non-blocking send| Q[(Bounded channel<br/>e.g. 10,000 records)]
  Q --> B[Batcher goroutine<br/>flush every 1s or 500 records]
  B --> S1[stdout JSON lines]
  B --> S2[SQLite/Postgres usage table]
  B --> S3[OTel exporter / HTTP sink]
  H -.queue full.-> D[drop + increment gateway_log_dropped_total]
```

- The handler sends with `select { case q <- rec: default: dropped.Add(1) }`, which never waits.
- **Usage for budgets is more important than logs.** Give it its own queue that is larger, and on overflow, fold records into in-memory per-key aggregates instead of dropping (aggregates are tiny and can't be lost the way records can).
- On shutdown, drain queues with a deadline.
- Records are pooled structs. The batcher returns them to the pool after writing.

LiteLLM and TensorZero both write observability out of band (LiteLLM batches spend writes; TensorZero writes to ClickHouse asynchronously) ([LiteLLM DB info](https://docs.litellm.ai/docs/proxy/db_info), [TensorZero benchmark notes](https://github.com/tensorzero/tensorzero/blob/main/docs/gateway/benchmarks.mdx)).

---

## 15. Configuration: hot reload, control plane vs data plane

### 15.1 One file, validated, then swapped atomically

- One YAML (or TOML) file: `listen`, `providers`, `models`, `routes`, `keys`, `limits`, `prices`, `telemetry`.
- Loading has three phases: **parse → validate → compile**. Compile turns config into lookup-friendly structures: maps by key id, routes with resolved deployment pointers, pre-built `http.Transport`s, precomputed header sets.
- The compiled result is an **immutable snapshot** behind `atomic.Pointer[Snapshot]`. Each request does `snap := current.Load()` once and uses only that snapshot, so a reload in the middle of a request can't give it half-old, half-new config.
- **Reload** on `SIGHUP` or file change (`fsnotify`): build a new snapshot, and only if it validates, swap the pointer. If validation fails, keep the old one and log the error. A bad edit must never take the gateway down.
- **State that must survive reloads** (rate-limit buckets, breaker state, EWMA latencies, pooled connections) lives **outside** the snapshot, in registries keyed by stable ids (key id, deployment id). The new snapshot looks them up. Otherwise every reload would reset limits, which is a bypass.
- Changed upstream transports: build the new one, swap it in, and close the old one's idle connections after in-flight requests finish.

### 15.2 Where a control plane comes in later

When keys are created by people through an API or UI rather than by editing a file, add a **control plane**:

- An admin API (on a separate port, with its own auth) writes keys, budgets, and routes to a database (SQLite for one node, Postgres for many).
- The data plane **pulls** a full snapshot periodically or on a change notification, and builds a snapshot the same way as from a file. The hot path is unchanged.
- **The data plane must keep serving with its last good snapshot if the control plane is down.** That's the main reason to split them.

How others do it: Envoy AI Gateway uses Kubernetes custom resources that a controller translates into Envoy config plus the external processor's config ([Envoy AI Gateway data plane docs](https://github.com/envoyproxy/ai-gateway/blob/53e58b4e/site/docs/concepts/architecture/data-plane.md)). LiteLLM keeps keys, teams, and budgets in Postgres and needs Redis for multi-instance state ([LiteLLM: what needs Redis](https://docs.litellm.ai/docs/proxy/redis_requirements)). TensorZero is configured with a TOML file (`tensorzero.toml`) ([TensorZero docs](https://github.com/tensorzero/tensorzero/blob/main/docs/gateway/configure-functions-and-variants.mdx)). File first, then database, is the right order for a solo builder.

---

## 16. Security

### 16.1 SSRF (server-side request forgery)

SSRF is when an attacker gets your server to make requests to places they can't reach themselves, such as `http://169.254.169.254/` (the cloud metadata service, which hands out credentials) or internal admin services. A gateway is an SSRF machine by nature, so restrict every outbound request:

- **Base URLs come only from operator config**, never from a request. If tenants can register custom endpoints, validate them: `https` only, no IP literals unless allowlisted, no userinfo in the URL.
- **Check the resolved IP at connect time**, not just the hostname. Use a custom `net.Dialer` with a `Control` function that rejects loopback, link-local (including `169.254.0.0/16`), private (RFC 1918), CGNAT, multicast, and IPv6 equivalents. Checking at connect time defeats **DNS rebinding** (a hostname that resolves to a public IP when you validate and to a private IP when you connect).
- **Image URLs in requests** (§6.1, Bedrock) are the sneakiest path. When the gateway fetches them: same dialer, `https` only by default, size cap, timeout, content-type check, and no redirects to private addresses.
- **Self-hosted upstreams** (vLLM, Ollama on a private network) need private IPs. Allow them by **explicit per-provider allowlist**, not a global switch.

### 16.2 Header handling

- **Allowlist** client headers forwarded upstream (`content-type`, `accept`, and provider-specific ones like `anthropic-beta` in passthrough). Never forward the client's `Authorization`, cookies, or `Host`, and drop hop-by-hop headers (`Connection`, `Keep-Alive`, `Transfer-Encoding`, `Upgrade`, `TE`, `Trailer`, `Proxy-*`).
- **Header injection:** values taken from config or requests and put into headers must not contain `\r` or `\n`. Go's `net/http` rejects invalid header values on send, but validate config-provided values at load anyway.
- **Response headers:** forward provider rate-limit headers only if configured (they reveal your org's provider limits). Add your own `x-ratelimit-*` headers for the virtual key.

### 16.3 Limits

- Request body: `http.MaxBytesReader` with a per-key cap. Return 413 when exceeded.
- JSON: reject nesting deeper than, say, 64 levels, and more than N messages or tools.
- Server timeouts: `ReadHeaderTimeout`, `IdleTimeout`, and header size (`MaxHeaderBytes`).
- Concurrency: global and per-key in-flight caps (§11), plus the in-flight body-bytes cap (§9.4).
- Never echo upstream error bodies verbatim without checking them; some include request details. Normalize them (§6.3).

### 16.4 Guardrails and PII as optional plugins

Guardrails (prompt-injection detection, PII redaction, content moderation, schema checks on output) sit on the request and response path. They're **plugins, off by default** (§17), because:

- They add latency (often a model call), which hurts TTFT.
- Output guardrails conflict with streaming: to block a bad response you must buffer it, or accept that you can only cut a stream partway. Offer both modes and make the user choose.
- PII redaction with regexes (emails, phone numbers, card numbers with a Luhn check) is cheap and can run in-process. NER-based (named-entity recognition) redaction needs a model and belongs in an external service.

Portkey's gateway built its guardrails as plugins with manifests ([Portkey gateway CLAUDE.md](https://github.com/Portkey-AI/gateway/blob/main/CLAUDE.md)). That's a good model.

---

## 17. Extensibility: middleware, hooks, and WASM

### 17.1 Two extension points

1. **HTTP middleware** (`func(http.Handler) http.Handler`) for edge concerns: request id, recovery from panics, auth, limits, CORS. Standard Go, no framework needed.
2. **LLM hooks** around the provider call, operating on canonical types:

```go
type Plugin interface {
    Name() string
    // Before the upstream call. Can modify the request, or short-circuit with a response
    // (cache hit, guardrail block).
    PreRequest(ctx *ReqCtx, req *ChatRequest) (*ChatResponse, error)
    // Per stream event. Must be cheap; called once per token chunk.
    OnStreamEvent(ctx *ReqCtx, ev *StreamEvent) error
    // After completion (or failure). Gets the response and/or error.
    PostResponse(ctx *ReqCtx, resp *ChatResponse, err error)
}
```

Pre-hooks run in registration order and post-hooks in reverse, like nested middleware. Bifrost uses the same ordering, and pre-hooks can short-circuit ([Bifrost core via DeepWiki](https://deepwiki.com/maximhq/bifrost/2-core-system)). Pingora uses a similar "life of a request" phase model ([Cloudflare Pingora](https://blog.cloudflare.com/how-we-built-pingora-the-proxy-that-connects-cloudflare-to-the-internet/)).

Caching, guardrails, PII redaction, and custom routing are all plugins on these hooks, compiled into the binary and enabled by config.

### 17.2 Out-of-process plugins

For logic in another language or with heavy dependencies (an ML-based PII detector), call an **external processor** over HTTP or gRPC with a strict timeout and a fail-open or fail-closed setting per plugin. This is Envoy's `ext_proc` model, which Envoy AI Gateway itself is built on ([Envoy AI Gateway external processor](https://deepwiki.com/envoyproxy/ai-gateway/4-external-processor)).

### 17.3 Should you use WASM plugins?

WebAssembly plugins (Envoy's proxy-wasm, or `wazero` as a pure-Go runtime) let users load sandboxed code without recompiling. Weigh it:

| For | Against |
| --- | --- |
| Sandboxed: a buggy plugin can't crash the gateway or read its memory | Every call copies bodies across the host/guest boundary; per-token stream hooks multiply that cost |
| Any language that compiles to WASM | You must design and version a stable host ABI, which is a big long-term commitment |
| Load without recompiling | Debugging and profiling inside WASM is much harder |
|  | A solo builder rarely has untrusted third parties writing plugins |

Verdict: **no WASM in v1.** Compiled-in Go plugins plus an external-processor hook cover the real needs. Revisit only if other people need to ship plugins without rebuilding.

---

## 18. Testing

### 18.1 Golden-file tests per provider

For each adapter, a table of cases, each a folder:

```
provider/anthropic/testdata/
  tool_call_streaming/
    in.openai.json          # canonical-edge request from the client
    want.upstream.json      # exact request we must send to Anthropic
    upstream.sse            # recorded Anthropic stream
    want.client.sse         # exact OpenAI-format stream we must emit
    want.usage.json         # usage we must extract
```

The test runs translation both ways and compares byte for byte (JSON compared after canonicalizing). Run with `-update` to regenerate the "want" files when a change is intentional, then **review the diff**. This is how you see exactly what a refactor changed.

### 18.2 Recorded fixtures

A small `record` tool sends real requests to each provider once, saves the raw HTTP exchange with keys scrubbed, and commits it. Tests replay those recordings through a fake transport, so they're fast, free, and deterministic. Re-record periodically (for example monthly, or in a scheduled CI job with real keys) to catch provider changes, and diff them.

### 18.3 Fuzzing the parsers

The SSE parser and the event-stream decoder take untrusted bytes, so they must never panic, hang, or grow memory without limit. Go has built-in fuzzing (`go test -fuzz=FuzzSSE`):

- Seed the corpus with the recorded streams.
- **Property: chunking doesn't matter.** Feed the same stream split at random byte positions (including in the middle of `\r\n` and inside multi-byte UTF-8 characters), and assert the parsed events are identical to parsing it whole. This one property catches most streaming bugs.
- Property: no panic, and memory stays bounded for any input (enforced by the line cap).
- For event-stream: corrupt lengths and CRCs must give errors, never huge allocations.

In Rust, use `cargo fuzz` (libFuzzer) or `proptest`.

### 18.4 Conformance against the official SDKs

The gateway's claim is "any OpenAI SDK works". Test that claim directly:

- A small suite in Python (`openai` package) and Node (`openai` package) pointed at the gateway's base URL: chat, stream, tools, streaming tools, JSON mode, images, embeddings, errors (assert the SDK raises the right exception class for 400/401/429/500), and an error mid-stream.
- Run it for **every provider** through the gateway against fixtures (and periodically against real providers).
- Also run the Anthropic SDK against the Anthropic passthrough route.

### 18.5 Load and soak tests

- Benchmarks in CI with the mock upstream: overhead p50/p99, TTFT added, RSS at 1,000 streams. Fail the build if they regress more than an agreed threshold (for example 20%).
- A **keep-alive latency test** at low concurrency (c=1 and c=10), so a Nagle-style stall (§9.1) shows up.
- A **soak test**: hours at moderate load with random client cancellations, stalls, and upstream errors. Watch for goroutine leaks (`runtime.NumGoroutine` returning to baseline) and RSS creep.
- **Chaos cases** from the mock: slow TTFT, mid-stream stall (idle timeout must fire), truncated stream, 429 with `Retry-After`, 529, connection reset.

---

## 19. Project layout and phased build plan

### 19.1 Layout (Go)

```
aigw/
  cmd/
    aigw/main.go              # flags, config load, start server, signal handling
    mockllm/main.go           # mock upstream for tests and benchmarks (M0)
    record/main.go            # fixture recorder (M3+)
  internal/
    server/                   # http.Server setup, routes, middleware (request id, recover, limits)
    config/                   # parse, validate, compile -> Snapshot; reload watcher
    auth/                     # virtual key parsing, hashing, lookup
    router/                   # alias -> deployments, LB strategies, fallback chain
    reliability/              # retry budget, backoff, circuit breaker, cooldowns
    ratelimit/                # GCRA buckets (memory + redis), reservations
    schema/                   # canonical types: ChatRequest, StreamEvent, Usage, errors
    edge/openai/              # decode OpenAI requests, encode OpenAI responses and SSE chunks
    provider/
      provider.go             # Adapter interface, registry
      openaicompat/           # OpenAI + every OpenAI-compatible provider (quirks)
      anthropic/
      gemini/                 # AI Studio + Vertex (auth differs)
      bedrock/                # SigV4 + Converse
      _template/              # copy to start a new provider
    sse/                      # incremental SSE reader + writer (fuzzed)
    eventstream/              # AWS event-stream decoder (fuzzed)
    upstream/                 # shared transports, SSRF-safe dialer, timeouts
    passthrough/              # native-route reverse proxy with peek + auth swap
    usage/                    # token accounting, price table, cost
    cache/                    # exact-match cache (M9)
    telemetry/                # logs, metrics, OTel, async sink queues
    plugin/                   # hook interfaces + built-in plugins
    secret/                   # Secret type, secret_ref resolvers
  test/
    conformance/              # python + node SDK suites
    load/                     # k6 scripts, oha/vegeta configs
  docs/
    DESIGN.md                 # this document
    adr/                      # one short file per decision you make (architecture decision records)
  config.example.yaml
  Dockerfile                  # static build, distroless/scratch
```

`internal/` means nothing outside the module can import these packages, so you're free to change them. Keep `schema/` free of dependencies on anything else; everything depends on it.

### 19.2 Milestones

Each milestone ends with something runnable and a test that proves it. Don't start the next until the current one's numbers are measured.

| # | Milestone | Done when | What you will learn |
| --- | --- | --- | --- |
| **M0** | Mock LLM server + benchmark harness | Mock streams OpenAI-style SSE with configurable TTFT, tokens/sec, errors; `oha`/k6 scripts produce p50/p99 and an RSS chart against the mock directly | SSE on the wire; how to measure latency honestly (fixed rate, percentiles); your baseline |
| **M1** | Transparent proxy for one OpenAI-compatible upstream | `/v1/chat/completions` forwarded with real key injected; streaming flushes per event; client disconnect cancels upstream; overhead measured | `net/http` server and client, connection pooling (`MaxIdleConnsPerHost`), flushing, context cancellation, timeouts |
| **M2** | Config, virtual keys, model aliases | YAML config with keys (hashed), routes, providers; hot reload via atomic swap; unknown key → 401, disallowed model → 403 | Immutable snapshots, `atomic.Pointer`, hashing and constant-time compare, secret handling |
| **M3** | Canonical schema + Anthropic, non-streaming | OpenAI request in, Anthropic call, OpenAI response out; golden tests with recorded fixtures; errors normalized | Schema design, message merging, tool-call mapping, error normalization, golden testing |
| **M4** | Streaming translation | Own SSE parser (fuzzed, chunking property holds); Anthropic stream → OpenAI chunks, including tool-call deltas and usage; idle and total timeouts | Incremental parsing, borrowed buffers, backpressure, stream termination and in-stream errors, fuzzing |
| **M5** | Gemini (AI Studio + Vertex) and Bedrock | Both pass the same golden + conformance suites; SigV4 signing; event-stream decoder fuzzed | Binary framing with CRCs, request signing, OAuth token refresh in the background, how much the abstraction holds up |
| **M6** | Reliability | Retries with budget and jitter, fallbacks, per-deployment breakers, 429 cooldowns, P2C-EWMA LB; chaos tests from the mock pass | Failure taxonomy, commit point for streams, breaker state machines, load-balancing math |
| **M7** | Rate limits and budgets | GCRA per key (RPM, TPM, concurrency) with reserve-then-settle; spend budgets persisted async to SQLite; optional Redis backend; Redis-down fails open | Rate-limit algorithms, distributed state trade-offs, eventual consistency in accounting |
| **M8** | Observability | JSON request log, Prometheus metrics, OTel traces with GenAI attributes, bounded async queues with drop counters; nothing blocks under a stalled sink | Non-blocking pipelines, cardinality, OTel, how to prove the hot path never waits |
| **M9** | Exact-match cache | Opt-in per key/request; canonical cache key; byte-capped LRU; streaming replay; tenant-isolated | Canonicalization, cache key design, GC-friendly storage |
| **M10** | Hardening + performance pass | SSRF dialer, header allowlists, body/JSON limits, redaction tests; pprof-driven allocation cuts; targets in §2.2 met and recorded | Security for proxies, profiling, allocation budgets, `GOMEMLIMIT` tuning |
| **M11** | Passthrough routes + plugins | `/anthropic/*`, `/openai/*` (incl. Responses API), `/gemini/*` with auth swap and usage extraction; plugin hooks with one PII-regex plugin | Reverse-proxy internals, designing a hook API |
| **M12** (later) | Control plane | Admin API + SQLite/Postgres for keys and budgets; data plane pulls snapshots; survives control-plane outage | Control/data plane split, config distribution |

A rough sense of size **\[estimate\]**: M0–M4 is the core and the biggest learning jump; M5–M8 make it production-worthy; M9–M12 are optional depending on your use.

### 19.3 Building with AI assistance without it becoming AI-generated

Suggested working rules, since you want to understand everything:

- Write the interfaces (`Adapter`, `StreamDecoder`, `Plugin`, snapshot types) yourself first. Use AI to explain, review, and generate **test cases and fixtures**, not the core logic.
- For each milestone, write a one-page ADR (architecture decision record) in your own words: what you chose, what you rejected, and why. If you can't write it, you don't understand it yet.
- Ask the AI to **review** your SSE parser and breaker against the spec and the fuzz results, instead of asking it to write them.
- Read one comparable file from an open-source gateway after you've written your own version (for example Envoy AI Gateway's translators, Helicone's mappers, Bifrost's provider queues), not before.

---

## 20. Open-source gateway comparison: what to borrow and what to avoid

### 20.1 Comparison

| Gateway | Language / base | Architecture | Provider abstraction | Streaming | Caching | Rate limiting | Observability | Published performance (who measured) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **LiteLLM proxy** ([docs](https://docs.litellm.ai/docs/proxy/architecture)) | Python, FastAPI | Proxy over the `litellm` SDK; Router does LB, retries, fallbacks, cooldowns; Postgres for keys/spend; Redis needed for multi-instance | Huge provider list, OpenAI format | Yes | Exact + semantic (Redis etc.) | Per key/team/user; Redis for shared state | Many logging integrations, spend logs | Sub-ms overhead is a stated 2026 goal; claims 1,000 QPS with no failures and up to 5,000 QPS on 4 CPU \[measured by LiteLLM\] ([blog](https://docs.litellm.ai/blog/sub-millisecond-proxy-overhead)). Third-party harness: p50 51.95 ms, 192 peak req/s, 1,785 MB peak RAM on 2 vCPU \[measured by ENTERPILOT\] |
| **Portkey gateway** ([repo](https://github.com/Portkey-AI/gateway/)) | TypeScript, Hono; Node, Workers, Docker | Middleware pipeline; provider folders with request/response transforms; JSON "configs" for routing | 1,600+ models claimed; OpenAI format | Yes, plus WebSocket realtime | Simple + semantic | Via configs | Logger middleware; console | "\<1 ms latency, 122 KB footprint" \[claimed by Portkey\]. Third-party harness: p50 8.86 ms, 131.7 MB peak \[ENTERPILOT\] |
| **Helicone AI Gateway** ([repo](https://github.com/Helicone/ai-gateway/)) | Rust, Tower | Tower middleware stack: global → router → provider mappers/balancers → dispatcher ([CLAUDE.md](https://github.com/Helicone/ai-gateway/blob/main/CLAUDE.md)) | OpenAI-compatible; mappings per provider | Yes | Redis, S3 | Per user/team/global by requests, tokens, dollars | OpenTelemetry + Helicone | \<1 ms overhead at 3,000 RPS vs 60 ms mock; "\~64 MB memory" claimed \[measured by Helicone\] ([benchmarks](https://github.com/Helicone/ai-gateway/blob/main/benchmarks/README.md)) |
| **Bifrost** ([repo](https://github.com/maximhq/bifrost/)) | Go, fasthttp | Per-provider buffered queues with worker goroutines; `sync.Pool` for messages and channels; pre/post plugin hooks | OpenAI-compatible; also usable as a Go library | Yes | Semantic cache plugin | Virtual keys, budgets | Prometheus, plugins | 11 µs (t3.xlarge) / 59 µs (t3.medium) internal overhead at 5,000 RPS, **excluding JSON marshalling and HTTP**; peak memory 3.3 GB / 1.3 GB with large preallocated pools \[measured by Maxim\] ([benchmarks](https://www.getmaxim.ai/docs/bifrost/overview/benchmarks)). Third-party harness: p50 4.08 ms, 374 MB peak \[ENTERPILOT\] |
| **TensorZero** ([repo](https://github.com/tensorzero/tensorzero)) | Rust, Axum | Gateway + "functions and variants" (prompt/model experiments); ClickHouse for observability; TOML config | Native `/inference` API plus OpenAI-compatible endpoint | Yes | Yes | Yes | ClickHouse, OTel | P99 0.94 ms at 10,000 QPS vs LiteLLM failing at 1,000 QPS (July 2025) \[measured by TensorZero\] ([benchmarks](https://github.com/tensorzero/tensorzero/blob/main/docs/gateway/benchmarks.mdx)). Third-party harness: p50 49.99 ms at c=10, attributed to Nagle on keep-alive \[ENTERPILOT\] |
| **Envoy AI Gateway** ([repo](https://github.com/envoyproxy/ai-gateway)) | Go external processor + Envoy (C++) | Envoy handles HTTP, retries, LB; a Go `ext_proc` service extracts the model, translates bodies, injects credentials, extracts usage; two-phase (router-level and upstream-level) so fallbacks can switch provider formats | OpenAI schema in; translators for Bedrock, Anthropic, etc. | Yes; forces `include_usage` for token limits | Not core | Token-based via Envoy global rate limit service + Redis | OTel metrics/traces, GenAI conventions | No headline numbers found |
| **Kong AI Gateway** ([plugins](https://developer.konghq.com/plugins/ai-proxy-advanced/)) | Lua on NGINX/OpenResty (Kong) | Plugins on Kong: `ai-proxy(-advanced)`, `ai-semantic-cache`, `ai-rate-limiting-advanced`, prompt guards | OpenAI-style format translated per provider | Yes | Semantic cache (vector DB + Redis) | Tokens or cost; local, cluster, or Redis strategies | Kong analytics, OTel | Vendor claims exist; none verified here |
| **Cloudflare AI Gateway** ([docs](https://developers.cloudflare.com/ai-gateway/)) | Managed service on Cloudflare's network | Hosted proxy; OpenAI-compatible endpoint; dynamic routes (JSON) for fallbacks and per-metadata limits; the older Universal Endpoint is deprecated | Many providers | Yes | Exact match, opt-in via `cf-aig-*` headers | Gateway-level, 429 on exceed | Dashboard, logs | n/a (closed source) |
| **OpenRouter** ([docs](https://openrouter.ai/docs/guides/routing/provider-selection)) | Hosted, closed source | Marketplace router across providers for the same model; routes on price, throughput, latency, uptime; retries other providers on failure | OpenAI-compatible; normalizes usage incl. reasoning and cached tokens and returns cost | Yes | Provider prompt caching passthrough | Per account | Usage accounting in responses | n/a |
| **one-api / new-api** ([one-api](https://github.com/songquanpeng/one-api), [new-api](https://github.com/QuantumNous/new-api/)) | Go + web UI | Key distribution and billing system; "channels" (upstream keys) with weights; new-api is an extended fork with Anthropic/Gemini format conversion | OpenAI format | Yes | Limited | Quotas and billing per user | Built-in dashboard | No benchmark found |
| **GoModel** ([repo](https://github.com/ENTERPILOT/GoModel)) | Go | OpenAI- and Anthropic-compatible API, failover, sticky sessions, usage tracking | Many providers | Yes | — | — | Audit log, usage | Best in its own harness: p50 1.98 ms, p99 5.81 ms, 5,171 req/s, 76.3 MB peak on 2 vCPU \[measured by ENTERPILOT, the maker of GoModel\] |
| **Ferro Labs AI Gateway** ([repo](https://github.com/ferro-labs/ai-gateway)) | Go | OpenAI-compatible gateway, 30 providers, embeddable as a library (`Route`/`RouteStream`) | OpenAI format | Yes | Yes | Yes | Dashboard | No benchmark found |

Notes on the numbers: almost every figure above is published by the gateway's own vendor, against a mock upstream, with different hardware, payloads, concurrency, and definitions of "overhead". Bifrost's 11 µs excludes JSON and HTTP time; Helicone's \<1 ms is from two sampled traces; TensorZero's LiteLLM comparison predates LiteLLM's later performance work. **Don't compare them with each other; use them as order-of-magnitude evidence that sub-millisecond overhead is achievable in Go and Rust, and verify your own with M0.**

### 20.2 What to borrow

- **From Envoy AI Gateway:** the two-phase split (choose the route first, then translate per upstream attempt, so a fallback can change provider format); forcing `include_usage` for accurate token accounting; separating usage extraction from rate-limit enforcement.
- **From Helicone:** a layered middleware stack (global → route → provider → dispatcher); P2C + PeakEWMA balancing; rate limits by requests, tokens, and dollars.
- **From Bifrost:** pooled request objects and channels; pre-hooks in order and post-hooks in reverse with short-circuit; a gateway core usable as a library (`core` package) and as a server.
- **From TensorZero:** async observability that never sits on the path; reproducible benchmarks published in the repo.
- **From Portkey:** one folder per provider with explicit request and response transforms; guardrails as plugins with manifests; an open pricing dataset.
- **From LiteLLM:** the cooldown concept for rate-limited deployments; retries within a model group before falling back to another group; buffered spend writes.
- **From Cloudflare AI Gateway:** cache off by default, controlled per request with headers.
- **From OpenRouter:** per-request routing controls (`order`, `allow_fallbacks`, model lists) and normalized usage with cost in every response.
- **From the ENTERPILOT harness:** benchmark every change against a mock, at both low and high concurrency, and include a keep-alive test.

### 20.3 What to avoid

- **Large preallocated pools as the default** (Bifrost's published runs show GB-level peak memory with large pool settings). Size pools by measured need; start small.
- **A required database and Redis for a single instance** (LiteLLM). Make them optional.
- **Python-style per-request overhead on the hot path:** full JSON decode and many dict copies per request.
- **Socket defaults you didn't check** (Nagle). Test keep-alive latency explicitly.
- **Unbounded label cardinality** in metrics (per-key labels).
- **Translating stateful APIs (Responses) before you need to.** Passthrough first.
- **Semantic caching and WASM** before the core is solid.

---

## 21. Open questions

1. **Go version and JSON library.** Is `encoding/json/v2` stable in the Go version you'll use? If not: standard library + `gjson`/`sjson`, or `sonic`?
2. **Edge formats.** OpenAI Chat only for v1, or also an Anthropic-compatible edge (`/v1/messages`) so Claude-native tools such as Claude Code can use any provider? (GoModel and new-api do this.) Recommendation: add it after M5, as a second edge encoder over the same events.
3. **Responses API.** Passthrough-only, or eventually translate (which means storing conversation state)?
4. **Persistence.** SQLite (single node, zero ops) vs Postgres from day one for usage and keys?
5. **Deployment target.** Single VM, Fly.io, Kubernetes? This decides whether you need shared rate limits (Redis) early.
6. **Billing accuracy.** Is ±1 batch window of spend loss on crash acceptable, or do budgets need synchronous writes for some keys?
7. **Prompt logging.** Will you ever store prompts and responses (debugging, evals)? If yes, where, how long, and with what redaction?
8. **Image URL fetching** for providers that need bytes: support it (with SSRF guard) or reject URLs for those providers?
9. **Rust later?** If M10 shows the memory targets are tight in Go, which component would be rewritten first (likely the stream translator as a library), or is the line "Go is final for v1"?

---

## 22. References

**Open-source gateways**

- LiteLLM, Life of a Request: https://docs.litellm.ai/docs/proxy/architecture
- LiteLLM, What needs Redis: https://docs.litellm.ai/docs/proxy/redis_requirements
- LiteLLM, Production best practices: https://docs.litellm.ai/docs/proxy/prod
- LiteLLM, What is stored in the DB: https://docs.litellm.ai/docs/proxy/db_info
- LiteLLM, Achieving sub-millisecond proxy overhead (Feb 2026): https://docs.litellm.ai/blog/sub-millisecond-proxy-overhead
- Portkey gateway: https://github.com/Portkey-AI/gateway/ and architecture notes https://github.com/Portkey-AI/gateway/blob/main/CLAUDE.md
- Helicone AI Gateway: https://github.com/Helicone/ai-gateway/ ; architecture https://github.com/Helicone/ai-gateway/blob/main/CLAUDE.md ; benchmarks https://github.com/Helicone/ai-gateway/blob/main/benchmarks/README.md
- Bifrost: https://github.com/maximhq/bifrost/ ; benchmarks https://www.getmaxim.ai/docs/bifrost/overview/benchmarks ; core architecture (DeepWiki) https://deepwiki.com/maximhq/bifrost/2-core-system
- TensorZero benchmarks: https://github.com/tensorzero/tensorzero/blob/main/docs/gateway/benchmarks.mdx ; functions and variants https://github.com/tensorzero/tensorzero/blob/main/docs/gateway/configure-functions-and-variants.mdx
- Envoy AI Gateway data plane: https://github.com/envoyproxy/ai-gateway/blob/53e58b4e/site/docs/concepts/architecture/data-plane.md ; external processor (DeepWiki) https://deepwiki.com/envoyproxy/ai-gateway/4-external-processor ; force include_usage PR https://github.com/envoyproxy/ai-gateway/pull/934
- Kong AI plugins: https://developer.konghq.com/plugins/ai-proxy-advanced/ , https://developer.konghq.com/plugins/ai-semantic-cache/ , https://developer.konghq.com/plugins/ai-rate-limiting-advanced/
- Cloudflare AI Gateway: caching https://developers.cloudflare.com/ai-gateway/features/caching/ ; rate limiting https://developers.cloudflare.com/ai-gateway/features/rate-limiting/ ; dynamic routes https://developers.cloudflare.com/ai-gateway/features/routing/dynamic-routing/
- OpenRouter: provider routing https://openrouter.ai/docs/guides/routing/provider-selection ; model fallbacks https://openrouter.ai/docs/guides/routing/model-fallbacks ; usage accounting https://openrouter.ai/docs/cookbook/administration/usage-accounting ; reasoning tokens https://openrouter.ai/docs/guides/best-practices/reasoning-tokens
- one-api: https://github.com/songquanpeng/one-api ; new-api: https://github.com/QuantumNous/new-api/
- GoModel: https://github.com/ENTERPILOT/GoModel ; reproducible benchmark: https://github.com/ENTERPILOT/ai-gateway-reproducible-benchmark
- Ferro Labs AI Gateway: https://github.com/ferro-labs/ai-gateway

**Provider APIs**

- OpenAI Chat Completions streaming events: https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events
- OpenAI Responses streaming events: https://developers.openai.com/api/reference/resources/responses/streaming-events
- OpenAI rate limits: https://developers.openai.com/api/docs/guides/rate-limits
- Anthropic streaming: https://platform.claude.com/docs/en/build-with-claude/streaming
- Anthropic errors: https://platform.claude.com/docs/en/api/errors ; rate limits: https://platform.claude.com/docs/en/api/rate-limits
- Gemini streaming: https://aistudio.google.com/api-reference/generate-content/stream-generate-content
- Azure OpenAI v1 API: https://learn.microsoft.com/en-us/azure/foundry/openai/api-version-lifecycle
- DeepSeek Chat Completions: https://api-docs.deepseek.com/api/create-chat-completion/
- Amazon event-stream specification: https://smithy.io/2.0/aws/amazon-eventstream.html
- AWS SigV4: https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv.html
- SSE parsing (WHATWG HTML spec): https://html.spec.whatwg.org/multipage/server-sent-events.html#parsing-an-event-stream

**Runtime, language, and systems**

- A Guide to the Go Garbage Collector: https://go.dev/doc/gc-guide
- Go runtime stack source: https://go.dev/src/runtime/stack.go
- fasthttp README: https://github.com/valyala/fasthttp/blob/master/README.md
- Cloudflare, How we built Pingora: https://blog.cloudflare.com/how-we-built-pingora-the-proxy-that-connects-cloudflare-to-the-internet/
- Discord, Why Discord is switching from Go to Rust: https://discord.com/blog/why-discord-is-switching-from-go-to-rust
- Mitzenmacher, The Power of Two Choices in Randomized Load Balancing: https://www.eecs.harvard.edu/\~michaelm/postscripts/mythesis.pdf
- OpenTelemetry GenAI token metrics: https://github.com/open-telemetry/semantic-conventions-genai/blob/main/docs/gen-ai/gen-ai-token-metrics.md
