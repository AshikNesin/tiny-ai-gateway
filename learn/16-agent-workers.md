# 16. Agent workers: bridging a signed-in CLI

*Built: 2026-12-26. ADR: [0054](../docs/adr/0054-agent-worker-bridge.md).*

## The problem

Most providers sell an API key: you send an HTTP request with a bearer token
and pay per token. Some models are reachable another way: through a
subscription plan and a desktop CLI that is already signed in on your
machine (here the Antigravity CLI, `agy`, with a Google AI Pro plan).

The gateway runs on a server or a tailnet node; the CLI login lives on your
laptop or Mac. The gateway cannot call the CLI's private endpoints, read its
credential files, or embed its OAuth client secret (ADR-0054). Those are
undocumented, leak secrets onto the server and break on any CLI update.

So how can a client ask the gateway for a model that only exists behind a
signed-in CLI on another machine, while keeping the gateway's routing,
retries, streaming and request log working unchanged?

## The idea

### A worker that dials out

Split the job into two processes:

- **The gateway** keeps doing what it always does: accepts OpenAI/Anthropic
  requests, picks a provider, streams the answer, logs usage and cost.
- **A worker**, `tiny-ai-worker`, runs on the machine that owns the CLI login.
  It starts the CLI in its public **ACP** (Agent Client Protocol) mode as a
  child process (`agy acp --stdio`) and speaks JSON-RPC to it over stdin and
  stdout. The worker **dials out** to the gateway over HTTPS. No inbound port,
  NAT rule or tailnet route is needed on the worker machine.

```
client ──HTTP──▶ gateway ──SSE + NDJSON──▶ tiny-ai-worker ──JSON-RPC/stdio──▶ agy acp --stdio
                   ▲                              │
                   └── POST /backstage/workers/...┘ (worker initiates every connection)
```

Auth stays with `agy login`. The gateway never sees the CLI's tokens. ACP is
the public editor-integration protocol: the same interface an editor uses to
start a session, send a prompt and receive streaming updates.

### One listener, a separate credential

The worker talks to the gateway's existing HTTPS listener under
`/backstage/workers/...` (ADR-0026). It does **not** use the admin token or a
virtual key. It uses a dedicated **worker token**, `tgww_<id>_<secret>`:

- stored in SQLite (`worker_tokens`, migration `007-worker-tokens.sql`) as a
  SHA-256 hash, never plaintext;
- scoped to worker endpoints only: the admin API rejects it, and the worker
  endpoints reject the admin token;
- revocable; revoking disconnects the worker and fails its jobs.

### The wire: SSE down, NDJSON up

The worker protocol v1 needs only the standard library, so it uses two
ordinary HTTP requests per worker:

1. **Downlink:** `GET /backstage/workers/{id}/control` is a long-lived
   Server-Sent Events stream. The gateway sends a `: connected` comment,
   heartbeats, `{"type":"job", ...}` commands and `{"type":"cancel", ...}`
   commands. SSE is chapter 03's line format for server-to-client events.
2. **Uplink:** for each job, the worker makes one streaming
   `POST /backstage/workers/{id}/jobs/{job_id}/events` whose body is NDJSON,
   one JSON event per line: `start`, `delta`, `reasoning_delta`, `usage`,
   `finish` or `error`. The gateway reads until the stream ends and answers
   with a status code.

The worker also calls `POST /backstage/workers/{id}/heartbeat` every few
seconds with its active job count; a worker that misses heartbeats for 45
seconds is marked offline and its jobs are failed with a clear message.
The worker reconnects with exponential backoff (1 s to 30 s) and
re-registers when the stream drops.

Buffering proxies are the one transport caveat: a proxy that buffers SSE
will hold the control stream open and deliver nothing. The gateway and worker
use chunked streaming; if a deployment's proxy buffers, exclude
`/backstage/workers/` or wait for the documented WebSocket fallback (which
would need an ADR for the dependency).

### The worker is just another provider

On the gateway, worker-backed models use the provider kind `agent_worker`.
The client-facing side is untouched: `Server.send`, snapshots, routes,
retries, fallbacks and the first-byte commit point all stay as they are
(ADR-0037).

The bridge is an `http.RoundTripper`, `workerTransport`, installed in the
client pool for worker providers:

- `RoundTrip` registers the job with the worker registry, pushes a `job`
  command down the SSE stream, and waits for the worker's first upload event
  (`start`) before returning HTTP headers.
- Before `start`, a worker error (no worker online, busy, model not offered,
  agent failed to open a session) becomes an ordinary HTTP error response, so
  the gateway's normal retry and fallback rules apply.
- After `start`, the response is committed; later events stream as the
  provider's OpenAI/Anthropic SSE chunks and failures become a mid-stream
  error.

The `Worker` adapter in `internal/llm` maps a chat request to a `WorkerJob`
(text messages + system text + optional reasoning effort) and maps worker
events back to the gateway's canonical stream events. Worker models take text
only; images and client-side tools are rejected with a clear `bad_request`.

### Sessions, models and config

On the worker, one ACP session handles one prompt. The session is opened with
the configured workspace (`-workspace`), the system text goes through ACP's
`systemPrompt.append` when the agent advertises it, and model selection uses
ACP's `session/set_config_option` for `model`, `thought_level` and `mode`.
An advertised model id like `gemini-4-neon-high` becomes base model
`gemini-4-neon` plus thought level `high`; `reasoning_effort` overrides the
suffix. Earlier turns are flattened into a transcript by `buildPrompt`
because ACP sessions take one prompt.

### Plan pricing

A worker model runs on your subscription plan, not a metered API key. There is
no honest per-token dollar price, so the request log records
`price_source = "plan"` and `cost_usd = 0`. The admin's unpriced warning treats
`plan` as priced (because it is covered by the plan), and budgets still count
only priced models. Token counts from ACP's `turnUsage` are recorded when the
agent reports them.

### Safe defaults

The worker is conservative unless you ask for more:

- `-mode` defaults to ACP `default` mode, so prompts get normal answers.
  `plan` is opt-in: in `plan` mode the CLI acts as a planning agent and
  returns an `implementation_plan.md` artifact instead of answering;
- every `session/request_permission` is answered `cancelled` unless
  `-allow-tools` is set (then it prefers `allow_always`, else `allow_once`);
- client capabilities advertise only `fs.readTextFile` — no file writes and no
  terminal — and reads are confined to `-workspace` (resolved path prefix,
  1 MiB limit);
- concurrency (default 1) and job timeout (default 10m) are bounded; the
  gateway bounds each worker's command queue and upload size.

## A worked example

The gateway has a provider `antigravity` of kind `agent_worker` and a model
`neon` routed to worker model `gemini-4-neon-high`. A worker on the Mac is
started with:

```
tiny-ai-worker -gateway https://gw.example.com -token tgww_... -workspace ~/work
```

1. The worker runs `agy acp --stdio`, sends ACP `initialize`, opens and closes
   a probe session to read the agent's models, modes and tier, then calls
   `POST /backstage/workers/register`. The gateway answers
   `{"worker_id":"w_ab12","heartbeat_seconds":10}`.
2. The worker opens `GET /backstage/workers/w_ab12/control`. It sees
   `: connected` and then job commands when a request arrives.
3. A client sends `POST /v1/chat/completions` with `"model":"neon"` and
   `"stream":true`. The gateway finds the worker deployment and
   `workerTransport.RoundTrip` pushes:

   ```
   data: {"type":"job","job_id":"j_9","model":"gemini-4-neon-high","stream":true,...}
   ```

4. The worker opens an ACP session in `~/work`, sets `model=gemini-4-neon`,
   `thought_level=high`, `mode=default`, and calls `session/prompt`. It uploads:

   ```
   {"type":"start"}
   {"type":"delta","text":"Hi"}
   {"type":"delta","text":" there"}
   {"type":"usage","usage":{"input":4,"output":2}}
   {"type":"finish","reason":"stop"}
   ```

5. The gateway streams OpenAI chunks `Hi` and ` there` to the client, then
   writes a request row with 4 input / 2 output tokens, cost 0 and
   `price_source` `"plan"`.
6. The client disconnects mid-answer: the gateway pushes
   `{"type":"cancel","job_id":"j_9"}` down the SSE stream; the worker sends
   ACP `session/cancel` and stops its upload.

## In this codebase

- `internal/worker/acp.go`: ACP JSON-RPC client over stdio (`StartProcess`,
  `Initialize`, `NewSession`, `SetConfigOption`, `Prompt`, `CancelSession`),
  permission handling, workspace-confined file reads, update parsing and
  usage normalization.
- `internal/worker/worker.go`: `Runner` — probe, register, control stream,
  heartbeats, per-job upload, model/mode resolution, error classification,
  `buildPrompt`. Tests use a fake ACP server over `net.Pipe` and an httptest
  gateway; no real `agy` or quota is needed.
- `cmd/tiny-ai-worker/main.go`: flags and `TINY_AIGW_WORKER_*` env
  (`TINY_AIGW_WORKER_GATEWAY`, `_TOKEN`, `_NAME`, `_AGY`, `_WORKSPACE`,
  `_MODE`, `_ALLOW_TOOLS`, `_CONCURRENCY`, `_TIMEOUT`, `_MODELS`).
- `internal/gateway/workers.go`: in-memory registry, protocol endpoints, SSE
  control, NDJSON upload handling, sweeps for stale workers, and the
  `workerTransport` RoundTripper.
- `internal/gateway/worker_tokens.go`: token format, hashing, auth middleware
  and admin CRUD endpoints.
- `internal/store/migrations/007-worker-tokens.sql` and
  `internal/store/worker_tokens.go`: hashed worker tokens.
- `internal/llm/worker.go` and `internal/llm/provider.go`: kind
  `agent_worker`, job/event types, request mapping and error mapping.
- `internal/gateway/{snapshot,pool,call,adminconfig}.go`: provider kind
  validation (no URL/key), worker client pool, `PricePlan`, and model
  suggestions from online workers.
- `web/src/pages/Providers.tsx`: "Antigravity workers" card (online workers,
  token create/revoke) and the worker provider form (no URL or key fields).
- CLI: `tiny-ai-gateway workers create|list|revoke`.
- ADR-0054 (architecture); ADR-0048 and ADR-0027 amended.

## Try it

1. Run the worker package tests (no `agy` needed):

   ```
   go test ./internal/worker -v
   ```

   They drive a fake ACP server and a fake gateway, asserting the handshake,
   model/thought/mode config, streaming deltas, usage, cancel, workspace
   confinement and error classification.

2. Run the gateway worker tests:

   ```
   go test ./internal/gateway -run 'TestWorker' -v
   ```

   `TestWorkerGatewayFullFlow` registers a fake worker, opens its SSE control
   stream, uploads NDJSON events and checks the chat answer and the stored
   `plan` price source.

3. On a machine with the Antigravity CLI signed in (`agy login`), create a
   token and start a real worker:

   ```
   tiny-ai-gateway workers create -name mac
   tiny-ai-worker -gateway http://localhost:8080 -token tgww_... -workspace ~/work
   ```

   Add an `agent_worker` provider on the admin Providers page (the model
   picker suggests the worker's live models), route a model to it, and send a
   chat request. Watch the Providers page show the worker online and the
   Requests page show `plan` as the price source. A keyless tailnet call runs
   as the Tailnet caller, so add the provider pattern (for example
   `antigravity/*`) under **Settings → Tailnet → Models** or the gateway
   rejects it with `permission_error`.

4. Stop the worker while a request is running to see the gateway fail the
   job with a clear message and retry/fallback according to its rules.

## Check yourself

1. Why does the worker dial out to the gateway instead of the gateway
   connecting to the worker?
2. Why is a worker token separate from the admin token, and why is only its
   hash stored?
3. Why does `workerTransport.RoundTrip` wait for `start` before returning
   headers?
4. What happens to a client's request if the worker dies before `start`?
   After `start`?
5. Why is a worker model's price source `plan` instead of a dollar price?
6. What does the worker do by default when the agent asks permission to run a
   command? How do you allow it?
7. How does a streamed ACP `agent_thought_chunk` reach an OpenAI client?
