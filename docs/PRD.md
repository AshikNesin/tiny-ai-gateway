# PRD: tiny-ai-gateway

| | |
| --- | --- |
| Owner | Ashik Nesin |
| Status | Draft for review |
| Date | 6 Dec 2026 |
| Related | [DESIGN.md](DESIGN.md), [ADRs](adr/README.md), [learn/](../learn/README.md) |

## 1. Summary

tiny-ai-gateway is one self-hosted Go binary through which all of my AI
inference flows. My apps and tools talk to it with a virtual key. It holds the
real provider keys, forwards or translates each request, streams the answer
back, and records what happened.

It is a product for one operator (me) running many apps on one small server.
That constraint drives most of the scope decisions below.

## 2. Problem

Today each app and tool I run calls LLM providers directly. That causes four
problems.

1. **Keys are scattered.** Every app, script and coding tool holds a real
   provider key. Rotating one means touching every place it lives. A leak
   exposes my whole provider account, with no spending limit.
2. **I cannot see my usage.** I learn what I spent from each provider's
   dashboard, per provider, days later. I cannot answer "which app spent that?"
   or "how slow was the first token yesterday?".
3. **Every provider speaks a different dialect.** Moving an app from one model
   family to another means changing request shapes, streaming parsers, tool
   call formats and error handling.
4. **Providers fail and my apps each handle it differently, or not at all.**
   Rate limits (429), overloads (Anthropic's 529), stalled streams and timeouts
   are handled per app.

Existing gateways solve this but do not fit: LiteLLM needs Python, Postgres and
Redis and uses over 1 GB of memory under load; hosted gateways put a third
party on the path of every prompt; and none of them teach me how a gateway
works. A second goal of this project is that I understand every part of it.

## 3. Users

| User | What they are | What they need |
| --- | --- | --- |
| The operator | Me, deploying and configuring the gateway | Simple deploy, setup on one admin page (config lives in SQLite; a YAML file is for import and export), clear usage and cost, safe key handling |
| My apps | Services and scripts that call LLMs with an OpenAI or provider SDK | A stable base URL, a key, streaming that feels identical to calling the provider |
| My AI tools | Claude Code and similar tools that speak a provider-native API | To work by changing only the base URL and the key |
| Me as learner | The person who has to maintain this in a year | Every decision explained from first principles |

## 4. Goals and success measures

| # | Goal | Measured by |
| --- | --- | --- |
| G1 | All my AI inference goes through the gateway | 100% of my apps and tools use a `tgw_` key; no provider key exists outside the gateway's environment |
| G2 | I can see usage and cost | For any request in the last 30 days I can find model, tokens, cost, time to first token and outcome; monthly spend per key is one query |
| G3 | I control spend and access per app | Each key has a model allowlist, rate limits and a monthly budget; exceeding one returns 429, not a bill |
| G4 | The gateway is invisible in normal use | Added latency p99 2 ms or less; added time to first token p99 1 ms or less; streams flush per event |
| G5 | The gateway hides transient provider failures | A 429, 5xx or 529 before the first byte is retried or falls back without the client seeing an error |
| G6 | It runs on a tiny server | Idle memory 20 MB or less; 150 MB or less at 1,000 concurrent streams; one binary, one SQLite file |
| G7 | I understand all of it | Each milestone ships a `learn/` chapter and ADRs; I can explain each chapter's "check yourself" questions |

The numeric targets are goals, not measurements. Milestone M0 builds the
harness that measures them.

## 5. Non-goals for v1

- **Hosting models.** The gateway forwards to providers and to local servers
  such as Ollama. It does not run inference.
- **Prompt management, agents, evaluation.** No templates, chains or evals.
- **Teams and organizations.** One operator, many keys. No user accounts
  beyond the operator's admin login.
- **Running more than one instance.** No shared rate-limit state, no Redis.
- **Semantic caching.** Wrong answers from "similar enough" prompts are worse
  than no cache.
- **Translating the OpenAI Responses API to other providers.** It is stateful.
  It is supported through passthrough only.
- **Bedrock, Vertex AI and Azure OpenAI adapters.** After v1.
- **A plugin system, WASM, guardrails, PII redaction.** After v1, if ever.

## 6. User stories

**Operator**

- As the operator, I deploy one Docker image with one volume, and the
  gateway is serving within a second.
- As the operator, I create a key for a new app with one command, and the
  secret is shown once and never stored.
- As the operator, I revoke a key and it stops working within a second,
  without a restart.
- As the operator, I change a route on the admin page and the gateway picks it
  up without dropping in-flight streams. A broken edit is rejected before it is
  saved and the old config keeps serving.
- As the operator, I see this month's spend per key and per model.
- As the operator, I find one request by its id and see what happened to it:
  which provider, how many attempts, how long, how many tokens, what error.

**Apps and tools**

- As an app using the OpenAI SDK, I set `base_url` and `api_key` and
  everything works: chat, streaming, tools, images, JSON mode, embeddings.
- As an app, I ask for `model: "smart"` and the gateway decides which provider
  and model that means today.
- As Claude Code, I set `ANTHROPIC_BASE_URL` to the gateway's `/anthropic`
  route and a `tgw_` key, and every feature works, including ones the gateway
  has never heard of.
- As an app, when a provider is overloaded I get an answer from a fallback
  instead of an error.
- As an app, when I exceed my limit I get a normal 429 with `Retry-After`, in
  the error shape my SDK already understands.

## 7. Functional requirements

Priority: **P0** must ship in v1. **P1** should ship in v1. **P2** is after v1.

### Proxying

| ID | Requirement | Priority |
| --- | --- | --- |
| F1 | Passthrough routes `/openai/*`, `/anthropic/*`, `/gemini/*` forward native requests with only the auth swapped | P0 |
| F2 | `/{provider}/*` passthrough for any configured provider (OpenRouter, Ollama and so on); built-in providers enabled by their API key variable (ADR-0018) | P0 |
| F3 | Unified `POST /v1/chat/completions`, streaming and non-streaming, to OpenAI-compatible, Anthropic and Gemini upstreams | P0 |
| F4 | Unified mode supports tool calling, images, JSON mode and reasoning tokens, normalized where providers allow | P0 |
| F5 | `GET /v1/models` lists the models and aliases the calling key may use | P0 |
| F6 | `POST /v1/embeddings` for OpenAI-compatible upstreams | P1 |
| F7 | Streams are flushed per event and a client disconnect cancels the upstream call | P0 |
| F8 | Unified-route errors use the OpenAI error shape; mid-stream failures arrive as an in-stream error event | P0 |
| F9 | Anthropic-compatible unified edge (`/v1/messages` to any provider) | P2, built (ADR-0019) |
| F10 | Bedrock, Vertex AI and Azure OpenAI adapters | P2 |

### Routing and reliability

| ID | Requirement | Priority |
| --- | --- | --- |
| F11 | Model aliases: a name maps to one or more deployments with weights | P0 |
| F12 | Three timeouts per deployment: response headers, idle gap, total | P0 |
| F13 | Retries with exponential backoff and jitter, only before the first byte reaches the client | P0 |
| F14 | Fallback to another route when a route's deployments are exhausted | P0 |
| F15 | Circuit breaker per deployment; cooldown per provider key on 429 until `Retry-After` (at most 2 minutes) and on 401/403 | P0 |
| F16 | Several keys per provider with weights, for headroom and rotation | P1 |
| F17 | Latency-aware load balancing | P2 |

### Keys, limits, budgets

| ID | Requirement | Priority |
| --- | --- | --- |
| F18 | Virtual keys: create, list, revoke by CLI; secret shown once; only a hash stored | P0 |
| F19 | Per-key model allowlist and expiry | P0 |
| F20 | Per-key requests-per-minute, tokens-per-minute and concurrency limits | P0 |
| F21 | Per-key monthly dollar budget | P0 |
| F22 | Provider keys read from environment variables or files, never from the config file in plain text | P0 |

### Usage and visibility

| ID | Requirement | Priority |
| --- | --- | --- |
| F23 | One usage record per request: key, route, provider, model, tokens (input, output, cached, reasoning), cost, time to first token, total time, attempts, outcome | P0 |
| F24 | Cost from the first price source that has one: the cost the provider reports, then the configured model price, then the built-in models.dev list price (ADR-0027) | P0 |
| F25 | Request log and monthly spend stored in SQLite, with retention pruning | P0 |
| F26 | One structured log line per request on stdout | P0 |
| F27 | Prometheus metrics at `/backstage/metrics`, behind the admin token | P1 |
| F28 | Admin API and embedded web UI: keys, usage, spend | P1 |
| F29 | Opt-in per-key storage of prompt and response bodies, size-capped, short retention (built 2026-12-12, ADR-0028) | P2 |
| F30 | OpenTelemetry traces with GenAI attributes | P2 |
| F31 | Exact-match response cache, opt-in per request | P2 |

### Operations

| ID | Requirement | Priority |
| --- | --- | --- |
| F32 | Providers, models, routes and settings are edited on the admin page and take effect without a restart; an invalid change is refused before it is saved, and a concurrent change is refused with a conflict (ADR-0021) | P0 |
| F33 | Single static binary and a small Docker image; `/health` endpoint | P0 |
| F34 | Graceful shutdown: stop accepting, let streams finish up to a deadline, flush the usage queue | P0 |
| F35 | Optional: join a Tailscale tailnet as its own machine and serve there over HTTP, and HTTPS when the tailnet has certificates (added 2026-12-19, ADR-0044) | P2 |
| F36 | Optional: calls from the tailnet's own machines may run without a key, as a "Tailnet" caller with its own allowlist, limits and budget; the public port always needs a key (added 2026-12-19, ADR-0045) | P2 |
| F37 | An `X-App-Name` header labels a request; usage and the request log group and filter by it (added 2026-12-19, ADR-0046) | P1 |

## 8. Non-functional requirements

| Area | Requirement |
| --- | --- |
| Latency | Added p50 0.3 ms or less and p99 2 ms or less at 1,000 requests per second on 2 vCPU; added time to first token p99 1 ms or less |
| Memory | Idle 20 MB or less; 64 KB or less per in-flight stream excluding the request body; 150 MB or less at 1,000 concurrent streams |
| Startup | First 200 within 200 ms |
| Size | Docker image 30 MB or less (missed since 2026-12-19: the embedded Tailscale node takes the image to about 51 MB; ADR-0044 accepts the cost) |
| Failure isolation | A stalled log sink, a full queue or a slow SQLite write never fails or delays a request |
| Bounded resources | Every body, line, queue, cache and retry count has a limit |
| Security | Provider keys never leave the process except to their provider; outbound requests cannot reach private addresses unless a provider is explicitly allowed to; secrets never appear in logs |
| Privacy | Prompts and responses are not stored unless a key opts in |
| Dependencies | Standard library on the request path; SQLite driver, YAML parser and Prometheus client are the only third-party modules on it. Tailscale's `tsnet` is linked for the optional tailnet node (ADR-0044) and is off the request path |
| Understandability | Every package has a matching `learn/` chapter; every non-obvious decision has an ADR |

## 9. Release plan

| Release | Milestones | What I can do when it ships |
| --- | --- | --- |
| v0.1 "Dogfood" | M0 to M3 | Point every app and tool at the gateway through passthrough. Keys live only in the gateway. Usage and cost are recorded. |
| v0.2 "Unified" | M4 to M6 | Call Anthropic and Gemini models through the OpenAI SDK, including streaming and tools. |
| v0.3 "Dependable" | M7 to M9 | Retries, fallbacks and breakers hide provider failures. Keys have rate limits and budgets. Metrics are exported. |
| v1.0 | M10 to M11 | Admin UI for keys and usage. Security hardening done. All targets measured and recorded. |

Milestone details are in [DESIGN.md](DESIGN.md#16-build-plan).

## 10. Risks

| Risk | Effect | Response |
| --- | --- | --- |
| Providers change wire formats | Translation breaks | Passthrough always works; golden tests from recorded fixtures show exactly what changed |
| The gateway becomes a single point of failure for all my AI use | Everything stops when it is down | Keep it small and boring; health check and auto-restart; keep provider keys available for a manual bypass |
| Translation loses provider-specific features | Subtle wrong behavior | Capabilities declared per model; unsupported features are rejected or listed in a response header, never dropped silently |
| Scope grows toward a general product | The project never finishes | The non-goals above; ADR-0012 records the cuts |
| AI-written code I do not understand | The learning goal fails | ADR-0015: no milestone is done without its `learn/` chapter and journal entry |
| A leaked virtual key | Someone spends my money | Budgets and rate limits per key; instant revocation; key prefix is detectable by secret scanners |

## 11. Open questions

Each has a default that the design assumes until decided otherwise.

**Decided 2026-12-06:** the owner accepted every default below, asked Claude
to write the code, and asked that the gateway be as simple to point at as a
hosted gateway without copying one (ADR-0018).

1. Which providers and tools matter on day one? *Assumed: Anthropic, OpenAI,
   Gemini and OpenRouter, with Claude Code and the OpenAI SDK as clients.*
2. Is the gateway reachable from the public internet? *Assumed: yes, behind a
   TLS reverse proxy, with the admin side under `/backstage/` behind an admin
   token (ADR-0026; until 2026-12-11 it was a private second port).*
3. Should prompts and responses ever be stored? *Decided: off by default,
   with a per-key opt-in (ADR-0028, built 2026-12-12).*
4. Is the YAML-plus-SQLite split right, or should providers and routes also
   live in SQLite and be edited in the UI, as release-hub does? *Decided: all
   of it lives in SQLite and is edited on the admin page; YAML is for import
   and export (ADR-0021, superseding that part of ADR-0006).*
5. Should Claude-native tools reach non-Anthropic models? *Assumed: not in v1;
   it needs an Anthropic-compatible unified edge (F9). Built after v1 at the
   owner's request (ADR-0019).*
6. Who writes the core code? *The research suggests writing interfaces and
   parsers by hand and using AI for review, tests and fixtures. The docs work
   either way.*
