# ADR-0054: Antigravity workers (ACP bridge)

## Context

Some models are hard to reach through an API key. A subscription plan such as
Google AI Pro exposes its models through a signed-in desktop CLI (the
Antigravity CLI, `agy`), not through a per-token HTTPS API the gateway can
call with a provider key. The owner's machine holds that login already; the
gateway usually runs somewhere else (a server or a tailnet node).

There are three tempting shortcuts, and all three are wrong:

1. read the CLI's credential files and call the provider's private endpoints
   from the gateway;
2. embed the CLI's OAuth client secret in the gateway;
3. route prompts through an undocumented endpoint.

They break whenever the CLI changes, they leak credentials onto a server,
and they are not a stable interface. The owner wants a bridge built only on
the public ACP protocol the CLI speaks to its own editor integrations.

The gateway also needs to keep its existing request path intact: snapshots,
routing, retries and fallbacks, usage and cost rows, admin UI. Worker models
must look like any other provider kind to the rest of the gateway.

## Decision

### Architecture

A companion binary, `cmd/tiny-ai-worker`, runs on the machine that owns the
signed-in Antigravity CLI. It spawns `agy acp --stdio` and speaks ACP (the
Agent Client Protocol, JSON-RPC over stdin/stdout). It dials **out** to the
gateway over the gateway's existing HTTPS listener; no inbound port, NAT rule
or tailnet route is needed on the worker machine. The gateway never starts,
inspects or authenticates `agy`; auth belongs to `agy login`.

The bridge is one new package, `internal/worker`, containing the ACP client
(`acp.go`) and the runner that talks to the gateway (`worker.go`). The binary
is a flag/env shell around `worker.NewRunner`. This amends ADR-0048 (four
packages): the five packages are now `internal/llm`, `internal/store`,
`internal/gateway`, `internal/tailnet` and `internal/worker`. `internal/worker`
imports only `internal/llm` (for the job and event types) and the standard
library; it does not import `gateway`, `store` or `tailnet`, and the gateway
never imports it.

### Worker transport, protocol v1

All worker endpoints live under `/backstage/workers/...` on the one listener
(ADR-0026), outside `adminAuth` and outside virtual keys:

- `POST /backstage/workers/register` with the worker token registers a worker
  (name, version, workspace, agent name/version, tier, models, limits,
  capabilities). The gateway answers `{worker_id, heartbeat_seconds}`.
- `GET /backstage/workers/{id}/control` is a long-lived Server-Sent Events
  stream. The gateway sends a `: connected` comment, heartbeats, job commands
  (`{"type":"job","job_id":...,"model":...}` plus the normalized job) and
  cancel commands (`{"type":"cancel","job_id":...}`).
- `POST /backstage/workers/{id}/heartbeat` refreshes liveness and records the
  worker's active job count. A missed heartbeat for `workerStaleAfter` (45 s)
  marks it offline and fails its jobs with a clear reason.
- `POST /backstage/workers/{id}/jobs/{job_id}/events` is a streaming NDJSON
  request body: the worker uploads one job's events (`start`, `delta`,
  `reasoning_delta`, `usage`, `finish`, `error`) as they happen and the
  gateway replies once when the prompt is done. Starting a job only succeeds
  after this upload connects.

SSE downlink plus NDJSON upload needs no WebSocket dependency, works through
ordinary HTTPS proxies that do not buffer streaming responses, and keeps the
worker and gateway standard-library only (ADR-0013). A WebSocket transport
remains a documented fallback if a deployment's proxy buffers SSE; adding it
would need its own ADR because it introduces a dependency (already indirect
in `go.mod`, `github.com/coder/websocket`).

The transport is implemented on the gateway as an `http.RoundTripper`
(`workerTransport`) installed in the client pool for worker providers, so
the worker path reuses `Server.send`, the snapshot, retry/fallback and the
first-byte commit point unchanged (ADR-0037). `workerTransport.RoundTrip`
waits for the worker's first event before returning headers: a failure before
`start` becomes an ordinary retryable/fallbackable HTTP error; after `start`
the response is committed and later failures become a mid-stream error.

### Worker tokens

Workers authenticate with a dedicated, revocable bearer token
`tgww_<id8>_<secret>` stored as a SHA-256 hash in `worker_tokens`
(migration `007-worker-tokens.sql`). It is separate from the admin token and
from virtual keys (`tgw_...`), and is accepted only by `/backstage/workers/...`;
the admin token is not accepted there, and the worker token is rejected by
admin APIs and model endpoints. Tokens are created/listed/revoked on the admin
Providers page or with `tiny-ai-gateway workers create|list|revoke`.
Revocation disconnects that worker's control streams and fails its jobs.

### Registry and routing

The gateway keeps workers in an in-memory registry (`workerRegistry`), lost
on restart; workers reconnect with backoff and re-register. A worker supports
the models it advertised (optionally filtered by `-models` on the worker).
A provider of kind `agent_worker` (the `Worker` adapter in `internal/llm`)
needs no base URL and no API key; a compiled snapshot treats each online
worker that offers a model as its deployment and takes the worker out of
service when it disconnects or goes stale. Requests while no worker is online
answer 503 with the next step (start `tiny-ai-worker` with `-gateway` and
`-token`); when all workers for a model are busy the answer is 503 with the
busy reason. Routing, retries and fallbacks happen before the first streamed
byte, as for any provider.

### Request and event mapping

The OpenAI/Anthropic unified path maps a chat request to `WorkerJob`:
messages, system text, optional reasoning effort, max tokens. Worker models
take text only: images and client-side tools are rejected with a clear
`bad_request`, and unknown parameters are dropped and reported like other
adapters. On the worker, one ACP session handles one prompt. Earlier turns
are flattened into a transcript (`Conversation so far: ... Current user
message: ...`), and system text is passed through ACP's documented
`systemPrompt.append` capability when the agent offers it, otherwise
prepended. `reasoning_effort` maps to the agent's `thought_level` config
option; model ids advertised as `gemini-4-neon-high` select model
`gemini-4-neon` at thought level `high`.

ACP `session/update` chunks become `delta` (message text) or
`reasoning_delta` (thought chunks). Usage from ACP's `turnUsage` metadata is
normalized into `input`, `output`, `cached_input`, `cache_write`, `reasoning`
and recorded on the request row when present. Errors are mapped to the
gateway's error classes (`bad_request`, `context_length_exceeded`,
`rate_limited`, `upstream_auth`, `timeout`, `client_canceled`,
`unavailable`) so retries, health pauses and client-visible status codes
behave like any provider. Cancellation from the client sends ACP
`session/cancel`; a worker whose upload is rejected stops its agent promptly.

### Pricing: plan, not per token

A worker model runs on the owner's agent subscription, not on a metered API
key. Its cost is not a per-token dollar price. The request log therefore
records `price_source = "plan"` and `cost_usd = 0`, and the admin unpriced
warning treats worker models as priced (under a plan). This extends the
price-source list in ADR-0027 (`config`, `provider`, `models.dev`, `none`).
Budgets still count only priced models; documentation and UI state that a
worker model is billed by the agent plan.

### Safe defaults

The worker runs ACP in `default` mode by default (see the later note) and
answers every `session/request_permission` with `cancelled` unless
`-allow-tools` is set
(then it prefers `allow_always`, else `allow_once`). It advertises only
`fs.readTextFile` in ACP client capabilities (no file writes, no terminal),
confines `fs/read_text_file` to the configured `-workspace` (resolved path
prefix check, 1 MiB cap) and refuses paths outside it. Concurrency (`-concurrency`,
default 1) and job timeout (`-timeout`, default 10m) are bounded; the gateway
buffers at most 64 commands per worker and caps job uploads at 16 MiB.

### Admin surface

`GET /backstage/api/workers` reports online/offline workers and their models,
tier and load for the Providers page. `GET|POST /backstage/api/workers/tokens`
and `DELETE /backstage/api/workers/tokens/{id}` manage tokens without showing
the secret again after creation. For an `agent_worker` provider the admin
config page hides URL/key fields and offers model names from the connected
workers.

## Alternatives considered

- **Read the CLI's credentials and call Google directly.** Rejected: extracts
  secrets, depends on private endpoints, and breaks on CLI updates.
- **Run the gateway on the Mac next to `agy`.** Rejected as the only design:
  the gateway's job is to sit on a server or tailnet, and the owner may have
  several machines. An outbound worker works from any of them.
- **Gateway spawns `agy` as a subprocess and serves its own stdio ACP.** The
  simplest version, but only works when gateway and CLI are on the same
  machine and puts a subscription login on the server. Kept as a possible
  local mode, not the primary architecture.
- **WebSocket transport.** Natural for bidirectional streaming, but adds a
  dependency and framing code (ADR-0013). SSE downlink + NDJSON upload covers
  v1 with the standard library; WebSocket remains a fallback behind an ADR.
- **Per-token pricing for worker models.** Would invent dollar numbers for a
  subscription and make budgets misleading. `plan` is honest: tokens are
  recorded for visibility, cost is not a metered API charge.
- **Long-lived ACP session per worker with replayed history.** ACP sessions
  are stateful and single-prompt semantics are simpler to reason about;
  history is flattened so no synthetic multi-turn replay is required and each
  job is isolated.

## Consequences

- The worker machine needs the official Antigravity CLI installed and signed
  in (`agy login`); the gateway never holds those credentials.
- The gateway's worker registry is in memory. A gateway restart drops online
  workers and jobs; workers reconnect, clients retry failed jobs.
- Streaming over SSE requires a proxy that does not buffer responses. The
  gateway and worker use chunked HTTP; deployments behind a buffering proxy
  should exclude `/backstage/workers/` or wait for a WebSocket transport.
- Tool use is off by default (cancelled permissions, read-only workspace
  reads). Enabling `-allow-tools` gives the agent the same reach as an
  interactive CLI session in that workspace; the worker documents this.
- One prompt per ACP session means multi-turn history is text, not native
  turns; models cannot use provider-native prompt caching across turns.
- Worker models reject images and client-side tools with `bad_request`.
- A new package (`internal/worker`) joins the module; a new provider kind
  (`agent_worker`) touches `internal/llm`, snapshot validation, admin config,
  and the admin UI's provider kind list.
- Worker tokens are hashed at rest and revocable; the create response shows
  the secret once.

## Revisit when

- ACP adds a stable multi-turn or server-initiated streaming model that makes
  one session per conversation practical.
- A deployment needs WebSocket because its proxy buffers SSE (write the ADR
  for `github.com/coder/websocket`).
- The gateway itself runs on the same machine as `agy` and a local subprocess
  mode is simpler than a worker process.
- Agent billing changes to expose per-call costs that can be recorded instead
  of `plan`.

## Learn

[learn/16-agent-workers.md](../../learn/16-agent-workers.md)

## Later note (2026-12-26)

The worker's default ACP mode changed from `plan` to `default`. In `plan` mode
the CLI treated a plain chat prompt as a coding task and returned an
`implementation_plan.md` artifact instead of an answer, which made ordinary
`/v1/chat/completions` calls look broken. `plan`, `auto` and `accept-edits`
remain selectable with `-mode` (`TINY_AIGW_WORKER_MODE`). The safety
properties are unchanged: tool permission requests are cancelled unless
`-allow-tools` is set, ACP client capabilities advertise only read-only file
access, and file reads stay confined to `-workspace`.
