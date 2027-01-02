# Journal

A dated log of every working session: what was done, why, what was learned,
and what comes next. Newest entry first. If you want to know where the project
stands, read the top entry.

Entry shape:

```
## YYYY-MM-DD: short title
**Asked:** what the owner asked for.
**Done:** what changed, with file paths.
**Decisions:** ADRs written or changed, with one line of reasoning each.
**Learned:** anything surprising.
**Not done / open:** what was left, and why.
**Next:** the next concrete step.
```

---

## 2027-01-02: Quickfix feedback widget (ADR-0058)

**Asked:** Add the Quickfix feedback widget script to the admin UI and push it.

**Done:**
- Added the widget's async `<script>` tag (app id
  `01a2d5ce-fd63-73e7-8caf-7d1fb2f35623`) to `web/index.html`, so it is in
  both the dev page and `web/dist/index.html` embedded in the binary.
- Widened the CSP in `internal/gateway/spa.go` by only what the widget uses:
  `script-src` and `connect-src` allow `https://rocket.ashiknesin.com`, and
  `img-src` gains `blob:` for the widget's local image previews. Updated the
  CSP comment and the assertion in `internal/gateway/spa_test.go`.
- Updated `learn/14-the-admin-ui.md` and `docs/DESIGN.md` to describe the one
  external origin, and wrote ADR-0058.
- Documented how forks and self-hosters remove the widget in
  `docs/operations.md`.

**Decisions:** ADR-0058: keep the strict policy and name only
`https://rocket.ashiknesin.com` rather than loosening it to `https:`. The
widget is a third-party script in a page that holds the admin token; the owner
accepted that to collect feedback.

**Learned:** The widget fetches its API on its own origin with
`credentials: "omit"`, sets `Authorization` from its own pairing token, and
previews picked images with `URL.createObjectURL`, which needs `blob:` in
`img-src`.

**Next:** None for this change.

## 2026-12-31: Claude models on an OpenAI-compatible provider (exe-dev)

**Asked:** Make `exe-dev/claude-sonnet-5-6` work on `/v1/messages` and
`/v1/chat/completions` and appear in `GET /v1/models`, like
`exe-dev/gpt-6.1-terra` does, preferably for the provider's other Claude
models too.

**Done:**

- Found the cause by probing the running gateway. `exe-dev` is
  `openai_compatible`, so the unified routes sent Claude to its
  `/chat/completions`. The upstream serves Claude only on `/v1/messages`
  and answered 400 in plain text ("Model ... is not in this exe.dev
  integration's model list"). The gateway read only JSON error bodies, so
  the client saw a bare "Bad Request". The provider's own model list is
  its OpenAI-format one, so no `exe-dev/claude-*` name was listed.
- `internal/gateway/config.go`, `snapshot.go`: new provider quirk
  `quirks.messages_models` (names, or a prefix ending in `*`), validated
  for `openai_compatible` providers only. `Provider.kindFor` and
  `Model.kind` give the format a model is called in; `Model.target` drops
  the base URL's trailing `/v1`; `Model.chat` builds the request with the
  Anthropic adapter and keeps the provider's bearer credential.
- `internal/gateway/unified.go`, `adminconfig.go` (the model test),
  `models.go`: use the model's format, and list the named entries in
  `GET /v1/models` with `format: anthropic`.
- `internal/llm/provider.go`: a plain-text upstream error body becomes the
  error message (`plainText`); HTML and message-less JSON do not.
- `web/src/pages/Providers.tsx`: an "Anthropic-format models" field on an
  OpenAI-compatible provider.
- Tests: `internal/gateway/messages_models_test.go` (both routes, a PDF
  `document` block forwarded intact, the bearer header, the listing,
  validation, the URL), `TestPlainTextError` in
  `internal/llm/provider_test.go`.
- Docs: ADR-0055, `learn/04-translation.md` ("One provider, two formats"),
  glossary ("Quirk"), `docs/DESIGN.md` 6.3.

**Decisions:** ADR-0055: the format is a per-model exception named on the
provider, not a second provider (two keys, two health records, other
names) and not a guess from the name (OpenRouter serves Claude on
`/chat/completions`). ADR-0057: a provider the price catalog does not
know is priced by the model's maker, not left at $0 (budgets would not
see it) and not by a per-provider setting (a reseller sells several
makers' models).

**Learned:** One upstream can have a different model list per endpoint.
The 400 was the upstream's, but the missing reason was the gateway's
fault: `ParseError` dropped any body that was not JSON. Unit tests against
the mock passed while five real failures waited: the mock accepts every
parameter and never drops a connection on passthrough. A Go binary on this
Mac could not dial a tailnet address that `curl` and `nc` reached, hence
the relay.

**End-to-end test (same day).** Ran this branch locally with `exe-dev`
pointed, through a small relay, at the live gateway's `/exe-dev`
passthrough, so every request reached the real exe.dev upstream. Both
routes answered, streaming and not; a PDF `document` block was read
correctly; images and a tool round trip worked. It also found five more
problems, all fixed here:

- A passthrough request that failed upstream with anything but a 400 (a
  connection error, 5xx, 429), or arrived while the key was paused,
  crashed the handler: `run` read the provider's name through the
  deployment's model, and a passthrough target has none. The client got
  an empty reply and the request was never logged. Present since
  2026-12-14. Fix: `Deployment.provider()` in `snapshot.go`; test
  `TestPassthroughUpstreamFailure`.
- `/v1/chat/completions` to a current Claude model failed for any request
  with `temperature` or `top_p`, with `reasoning_effort`, or with a forced
  `tool_choice`; `/v1/messages` to `exe-dev/gpt-6.1-terra` failed on
  `max_tokens`. Fix: ADR-0056, `internal/llm/anthropic.go` and
  `openai.go`.
- The startup log printed the admin page as `/admin/`; it is
  `/backstage/` (`cmd/tiny-ai-gateway/main.go`).

**Done, third round (the open points of the second):**

- Cost. Every `exe-dev` request was logged with cost 0
  (`price_source: none`), since models.dev has no provider of that name.
  A provider the catalog does not know is now priced by the model's maker,
  guessed from the model name (`internal/pricing/pricing.go`: `Table.key`,
  `find`, `maker`; ADR-0057). Checked against the real upstream:
  `claude-sonnet-5-6`, `gpt-6.1-terra`, `gpt-4o-mini`, `xai/grok-4.5`,
  `fireworks/glm-5p3-flash` and passthrough `claude-haiku-5-5` all get a
  `models.dev` cost. `GET /v1/models` now shows their prices too.
- `internal/pricing/models.json` rebuilt (`cmd/pricegen -in` on a fresh
  download): the built-in copy did not know `claude-sonnet-5-6` or
  `claude-opus-5-6`.
- `count_tokens` for a `messages_models` model is forwarded to the
  provider (exe.dev answers it: 11, where the estimate said 21); a 404
  from the provider falls back to the estimate
  (`internal/gateway/unified.go`).
- `exe-dev/anthropic/claude-sonnet-5-6` answered 404. Cause: exe.dev takes
  that name on `/v1/messages` too, and the pattern `claude-*` does not
  match it, so the request went to `/chat/completions`. No code change:
  the pattern `anthropic/*` covers it. The form's hint and placeholder now
  say so (`web/src/pages/Providers.tsx`).
- The admin form was tried in a browser: it loads the saved value, saves a
  changed one, and shows the server's message for a bad one.

- The docs still gave the admin page as `/admin/` in many places, though
  ADR-0052 renamed it to `/backstage/`. Corrected in the course chapters,
  the glossary, `docs/PRD.md`, `CONTRIBUTING.md`, `Dockerfile` and
  `gateway.example.yaml`. Older journal entries and ADRs keep `/admin/`:
  they record what was true then.

**Learned:** exe.dev picks the upstream from a vendor prefix
(`anthropic/`, `xai/`, `fireworks/`) or from the bare name. Go programs on
this Mac cannot reach models.dev either (`make prices` timed out);
`curl` plus `pricegen -in` works.

**Not done / open:** Not deployed, and the quirk is not set on the running
gateway, so `exe-dev/claude-*` still fails there until both happen. The
provider's bearer key on `/v1/messages` is covered by mock tests only: the
local relay path needs no key. The maker's list price is an estimate of
what exe.dev charges.

**Next:** Deploy, then on Providers edit `exe-dev` and set
"Anthropic-format models" to `claude-sonnet-5-6, claude-opus-5-6,
claude-*, anthropic/*`.
Send `exe-dev/claude-sonnet-5-6` to both routes and check the request log.

## 2026-12-26: Outbound Tailscale exit node with automatic direct fallback

**Asked:** Add outbound Tailscale exit-node support (with automatic fallback to
direct outbound) so operators can route all upstream LLM HTTP traffic through a
Tailscale exit node via the embedded `tsnet` node, configurable via env/CLI and
live in Settings → Tailnet.

**Done:**

- `internal/llm/client.go`: added `DialContextFunc`, `DialWrapper`, and
  `NewClientWithDialer` while preserving `NewClient` and SSRF guards.
- `internal/gateway/exitnode.go`, `internal/gateway/tailnet.go`,
  `internal/gateway/pool.go`, `internal/gateway/config.go`,
  `internal/gateway/server.go`: added `tailnet.exit_node` persistence,
  `TailnetExitNodeForced` override, `outboundRouter` dynamic `DialContext`
  wrapper (prefer exit node when healthy, fall back to direct when tailnet/exit
  node is unavailable or `tsnet` dial fails while `ctx.Err() == nil`, 30s
  degraded cooldown with automatic recovery probe, loopback bypass, literal
  non-public IP SSRF check, idle connection closing on route changes), and live
  exit-node status / active outbound path in `GET /backstage/api/tailnet`.
- `internal/tailnet/exitnode.go`, `internal/tailnet/node.go`: added advertised
  exit-node discovery (`ExitNodeOption == true`), deterministic selection
  (`""`, `auto`/`auto:any`/`true`, hostname, MagicDNS name, IP, `StableNodeID`),
  `LocalClient.EditPrefs` reconciliation loop, route-change callback, and
  guarded `DialContext`.
- `cmd/tiny-ai-gateway/main.go`: added `--tailscale-exit-node` /
  `TINY_AIGW_TAILSCALE_EXIT_NODE`.
- `web/src/lib/types.ts`, `web/src/pages/settings/GatewaySettings.tsx`: added
  Outbound exit node card and live Active path badge/details on Settings →
  Tailnet.
- `docs/adr/0053-tailscale-exit-node.md`, `docs/adr/README.md`,
  `docs/operations.md`, `docs/DESIGN.md`, `README.md`, `gateway.example.yaml`,
  `learn/12-security.md`, `learn/glossary.md`, and unit tests.

**Decisions:** ADR-0053 — prefer exit node when healthy, fail open to direct
outbound with clear visibility in API/UI rather than Tailscale's default
fail-closed blackhole behavior.

**Learned:** `tsnet.Server.Dial` implicitly starts a stopped `tsnet.Server` and
`ExitNodeID` installs a blackhole route if the selected peer disappears. Guarding
`Node.DialContext` behind running+active state and clearing `ExitNodeID` when a
peer goes offline avoids both traps cleanly.

**Not done / open:** Strict fail-closed mode and per-provider exit-node overrides
are intentionally deferred until needed.

**Next:** Review and merge the PR for `feat/tailscale-exit-node`.

---

## 2026-12-06: Design phase. PRD, design doc, ADRs, learn/ course

**Asked:** Design an AI gateway to be built from scratch in Go, self-hosted,
to power all of the owner's AI inference. Use release-hub as the reference for
codebase style. Use the owner's earlier research document as input. Produce a
design doc (shown as an artifact) and a PRD. Keep a `learn/` directory with
full context, plus ADRs, so that everything can be understood from first
principles.

**Inputs read:**

- The owner's research, "AI Gateway: First-Principles Design" (25 Nov 2026),
  now stored at `learn/research/2026-11-25-ai-gateway-first-principles.md`.
- release-hub: `AGENTS.md`, `go.mod`, `Makefile`, `Dockerfile`,
  `cmd/srv/main.go`, `srv/server.go`, `srv/routes.go`, `db/db.go`,
  `db/sqlc.yaml`, `web/embed.go`.

**What release-hub contributes:** standard-library `http.ServeMux` with method
patterns and one route table; an `Options` struct passed to `New`; flags with
environment overrides; `modernc.org/sqlite` in WAL mode with pragmas on the
DSN; numbered SQL migrations embedded in the binary; sqlc; a React UI embedded
with `go:embed`; a multi-stage Dockerfile with `CGO_ENABLED=0`; `/health`.

**Done:**

- `docs/PRD.md`: problem, users, goals with measures, non-goals, user stories,
  34 prioritised requirements, release plan, risks, open questions.
- `docs/DESIGN.md`: architecture, request lifecycle, API surface, provider
  abstraction, streaming, config and state, data model, auth, reliability,
  rate limits, usage and observability, security, code layout, a 12-milestone
  build plan, testing, performance targets.
- `docs/adr/0001` to `0015`, with an index and a template.
- `learn/`: an index, 14 chapters (00 to 13), a glossary, this journal.
- `README.md`, `AGENTS.md`, `.gitignore`.
- A shareable design-doc artifact with an architecture diagram and a request
  sequence diagram.

No code was written. That was deliberate: the ask was for the design.

**Decisions:** all fifteen ADRs. The ones that shape the most:

- ADR-0002, Go and `net/http`: provider latency is seconds, so Go's overhead
  is invisible, and the standard library keeps the concepts in view.
- ADR-0003, one binary and SQLite: one operator, one server; this removes
  Redis and Postgres.
- ADR-0005, passthrough first: all real traffic can use the gateway at M2,
  months before translation is finished.
- ADR-0006, YAML for topology and SQLite for keys, compiled into one immutable
  snapshot. Marked Proposed: release-hub keeps everything in SQLite, and the
  owner may prefer that.

**Where this departs from the research** (full table in DESIGN.md section 19):
passthrough moved from milestone 11 to M2; usage moved up to M3; Bedrock,
Vertex and Azure moved after v1; org/team/key collapsed to keys only; keys
moved from YAML to SQLite; Redis dropped; a small admin UI added at M10.

**Learned:**

- The research is written for a general-purpose gateway. Most of the
  simplification came from taking "one operator, one server" seriously.
- Passthrough needs usage extraction before the full adapters exist, so the
  SSE reader is built in M3, earlier than the research planned, and reused in
  M5.

**Not done / open:** the six open questions in PRD section 11 and four
technical ones in DESIGN section 20. Chief among them: which providers and
tools matter on day one; whether topology should live in YAML or in SQLite;
and who writes the core code (the research recommends the owner writes the
interfaces and parsers by hand).

**Next:** the owner reviews the PRD and design and answers the open questions.
Then M0: `cmd/mockllm` and the benchmark harness, with learn chapter 11
updated from *planned* to *built* and the first measured baseline recorded
here.

## 2026-12-06: the whole gateway, built

**Asked:** "Go with your recommendation. Start building this entire app." Then,
midway: make it as simple to use as Cloudflare's AI Gateway, but "don't copy
all of it" and "don't over-engineer it".

**Done:** every milestone M0 to M11.

- `cmd/mockllm` speaks OpenAI, Anthropic and Gemini and can fail on cue;
  `cmd/loadgen` sends open-loop load.
- SQLite with numbered migrations; keys, request log and monthly spend in
  hand-written SQL (ADR-0016).
- Config as an immutable snapshot behind `atomic.Pointer`, reloaded on file
  change, SIGHUP, or a change to the keys table.
- Passthrough `/{provider}/*` with a usage tap; unified
  `/v1/chat/completions` and `/v1/embeddings` with OpenAI, Anthropic and
  Gemini adapters.
- Retries with a commit point, retry budget, jittered backoff, a circuit
  breaker, 429 and auth cooldowns, weighted picking and fallbacks.
- Per-key limits: GCRA for RPM and TPM, a concurrency counter, monthly
  budgets in nano-dollars.
- Watchdog timeouts, an SSRF guard on the dialer, body size limits.
- Usage recorder off the request path: bounded queues, one writer goroutine
  for SQLite and one for the stdout log. Prometheus metrics and a one-file
  admin page (ADR-0017) on the private admin port.

**The Cloudflare-style change (ADR-0018):** a built-in catalog of four
providers (OpenAI, Anthropic, Gemini, OpenRouter), each turned on by its usual
environment variable, so the gateway runs with no config file. URLs are
`/{provider}/...` and unified requests can say `provider/model`. Left out on
purpose: caching, bring-your-own-key, dashboards, a long provider list.
Virtual keys stay required.

**Bugs found by tests and by running the learn/ experiments:**

- The mock wrote SSE bytes before its headers, so bodies came back as
  text/plain.
- A stalled stream returned 502; it is a timeout, so now 504.
- A client cancelling a passthrough stream was logged as truncated; now 499.
- Raw OpenAI streams got a second finish chunk from the encoder.
- Output tokens were over-estimated when a provider sent no usage.
- Writing the request log line could block the request path, against
  ADR-0011; it now has its own queue and goroutine.
- A request that needed images or tools on a route with no capable model
  failed late; it is now a clear 400.

**Measured** (mock upstream, same machine, open-loop): about 0.3 ms added at
p50; p99 total 1.65 ms through the unified route against 1.28 ms direct; 28 MB
RSS at 500 requests per second.

**Learned:**

- Running the experiments in each chapter found more real bugs than the unit
  tests did. Docs that tell the reader to run something are tests too.
- "Simple to point at" was mostly about defaults, not features: env vars that
  already exist, URLs that mirror the provider's own.

**Next:**

- Golden-file tests against recorded real provider traffic, and a check that
  the official SDKs work unchanged.
- An Anthropic-shaped unified edge, so Claude Code can use `provider/model`
  for non-Anthropic models.
- A maintained price table, so cost works without prices in the config.

## 2026-12-06 (later): the Anthropic-format endpoint

**Asked:** "Add the Anthropic-compatible endpoint for provider/model", so that
Claude Code can use models from any provider.

**Done:** `POST /v1/messages` (ADR-0019), with these behaviours:

- Anthropic Messages in and out, any provider behind it.
- The same model names as the OpenAI route. A bare name (Claude Code's
  defaults) means `anthropic/<name>`.
- Behind an Anthropic model, the body is forwarded untouched apart from the
  model name, and `anthropic-beta` is passed on, so prompt caching and
  thinking keep working.
- Behind other providers it is translated through the canonical schema, and
  a new encoder writes Messages events back.
- Errors come back in Anthropic's error shape.

To support this:

- The OpenAI adapter gained a translating mode: it builds a body from the
  canonical request and decodes every chunk.
- The canonical schema gained `Format`, `Beta` and an SSE event `Name` for
  forwarded events.

**Checked against real clients, not only unit tests:**

- The official Anthropic Python SDK's stream accumulator: text, tool calls,
  forwarded and translated, streaming and not.
- Claude Code itself (`claude -p`), pointed at the gateway with the mock
  behind it: a plain answer through translation, a plain answer forwarded
  to Anthropic under a bare name, and a tool call whose error result went
  back through translation.

**Found by doing that:**

- Claude Code sends a `system`-role message inside `messages`, which the
  Messages API allows. The parser rejected it with a 400; it now accepts it.
  No unit test would have caught this, because I would have written the
  test from my own idea of the format.
- The mock streamed OpenAI tool arguments as `0`, `1`, `2`, which is not
  JSON. The SDK parses arguments as they arrive and refused it. The mock now
  streams `{"n":` ... `}` like a real provider.
- The mock's Anthropic `message_start` left out `"content": []`, which real
  Anthropic always sends and the SDK relies on. Fixed in the mock.
- In this cloud container, a child `claude` inherits the session's own
  sign-in variables and ignores `ANTHROPIC_API_KEY`. That is a test-setup
  matter (run it with `env -i`), not a gateway bug, and does not happen on a
  normal machine.

**Learned:**

- "Translate only when the formats differ" is the rule that keeps a
  gateway honest. Forwarding is cheaper, and it loses nothing.
- Anthropic's stream is a little state machine (open, fill, close a block).
  Holding the stop reason and usage until the very end is what makes it
  work for providers that send them in a different order.

**Next:**

- `count_tokens` is not served: clients that call it get a 404 and carry on.
- Reasoning from non-Anthropic models is dropped on this route, on purpose
  (no valid signature).
- The golden-file and SDK conformance tests from the previous entry are
  still to do. The SDK checks above were run by hand and are not in CI.

## 2026-12-07: a website for the project

**Asked:** "create a slick and interactive website for this AI gateway in
astro", one that makes the advantages of the gateway clear.

**Done:** a one-page static site in `website/` (ADR-0020). Astro builds it
into plain HTML, CSS and a little JavaScript. Its sections, in order:

- **Hero:** the pitch, and a terminal that types the quick start.
- **Why:** four apps and four providers drawn two ways, with a switch:
  sixteen direct lines, or eight through the gateway.
- **Playground:** pick a client and a model, send, and watch the request
  pass each stage. It shows whether the body is forwarded or translated,
  the `X-Gateway-*` headers, and a usage log that adds up cost.
- **Failover:** break Anthropic (503 or 429) and keep sending to the
  `smart` route. Retries, the fallback and the circuit breaker are shown
  step by step, next to what the app saw: always 200.
- **Keys and limits:** two sliders set a key's requests per minute and
  monthly budget; buttons send requests until the key is refused.
- **Features, quick start, docs, and what the gateway is not.**

**Why simulations:** a live demo would need a public gateway holding real
provider keys. The demos instead follow the rules in the code (ADR-0009,
0010, 0019) and say on the page that they are simulated.

**Checked:** built the site and drove it in a headless browser at desktop
and phone widths: no console errors, no sideways scrolling, and each demo
reaches the states it should (breaker opens after five failures, a key at
6 per minute serves 6 of 20, a spent budget refuses with
`insufficient_quota`).

**Learned:**

- A component's scoped styles in Astro do not reach elements a script
  creates later. The demos build rows and chips at run time, so their
  styles are global, with a prefix per demo (`pg-`, `fo-`, `kl-`).
- "Start when it scrolls into view" needs a target that fits on a phone
  screen. Watching the whole panel for 60% visibility never fired on a
  phone, because the panel is taller than the screen.

**Not done:** the site is not deployed. The numbers on it (prices, flags,
status codes) are copied by hand from the README, the example config and the
code, so they need a look whenever those change.

**Next:** pick a host for the site and point the GitHub repository's
website field at it.

**Later the same day:** the owner asked for light mode only. The colours
all live in CSS variables in `website/src/styles/global.css`, so the switch
was mostly new values there, plus a few hard-coded colours (provider dots,
the favicon, shadows tuned for a dark page). `color-scheme: light` is set,
so the page stays light even when the visitor's system prefers dark.

## 2026-12-07 (later): providers, models and routes move into the app

**Asked:** a control plane, then "move everything inside the app, not YAML",
the way hosted gateways do it. Provider keys: references by default, an
optional pasted key stored encrypted.

**First attempt, replaced:** an admin-page editor that rewrote
`gateway.yaml` in place, splicing changed lines so comments and blank lines
survived, with a diff to review before saving. It worked, but it kept two
writers on one file (the person with an editor, the page) and a lot of code
to keep YAML formatting intact. When the owner chose "everything in the
app", it was deleted.

**Done:**

- `config` and `config_meta` tables (migration 002). Each provider, model,
  route and the settings are one JSON row; every save rewrites all rows and
  bumps a version, in one transaction (ADR-0021, superseding the YAML half
  of ADR-0006).
- `State.Change`: load, check version, apply, build the snapshot, save,
  swap. A config that cannot be built is never saved (422); a save based on
  an old version is refused (409).
- The admin page has Providers, Models, Routes and Settings tabs with
  forms, a Test button per model, a list of models that served traffic
  without a price, and Export. Deleting something still in use is refused
  and names who uses it.
- An existing `gateway.yaml` is imported once into an empty database.
  `config export` and `config import [-replace]` move a config in and out.
- Pasted provider keys are sealed with AES-256-GCM under
  `TINY_AIGW_SECRET_KEY` and stored as `enc:...`; the page never shows them
  again (ADR-0022). Without the master key, pasting is refused.
- The admin API now refuses non-JSON writes (CSRF) and, without a token,
  non-loopback `Host` headers (DNS rebinding).
- Docs: chapters 05 and 12, glossary, DESIGN sections 8, 9, 14 and 15, PRD,
  README, the example config, the website text.

**Checked:** `make test` (and `-race`). In a headless browser from an empty
start: add a provider with a pasted key, a model, a route, press Test, save
settings; no console errors. The pasted key appears in neither the database
file nor the log. `config import -replace` into a running gateway is served
within a second.

**Learned:**

- Validating by building the real snapshot before saving means there is one
  definition of "valid", shared by reload, import and the page.
- Optimistic concurrency is one `WHERE version = ?` on the update. The
  affected-row count is the whole check.
- A localhost-only admin port is still reachable from any web page the
  operator opens. The two cheap defences are a JSON content type and a
  `Host` check.
- The OpenAI adapter forwards the client's raw body when formats match, so
  a request built in code for the Test button needs one: build it by parsing
  JSON, the same way a real request arrives.

**Not done:** no key rotation for `TINY_AIGW_SECRET_KEY` (changing it means
pasting keys again); no history of config versions, only the current one.

**Next:** the owner reviews the branch; a PR when asked. Possibly keep the
last few config versions so a bad change can be rolled back from the page.

**Later:** the master key variable was renamed `TINYGW_SECRET_KEY` →
`TINY_AIGW_SECRET_KEY` at the owner's request, before any release, so no
compatibility alias was kept. It is read only from the environment, never a
flag, so it does not show in `ps`.
Then every other environment variable followed: the prefix is now
`TINY_AIGW_` (`TINY_AIGW_DB`, `TINY_AIGW_CONFIG`, `TINY_AIGW_ADMIN_TOKEN`,
`TINY_AIGW_KEY` for the lab and `loadgen`, ...). The old `TINYGW_` names are
no longer read. Metric names keep their `tinygw_` prefix; renaming them
would break dashboards for no gain.

## 2026-12-07 (evening): an end-to-end run as a new user, and the friction it found

**Asked:** test the whole app end to end, find friction, fix it, and make the
admin page as frictionless as possible.

**How:** a fresh gateway with no config and no keys, the mock provider as an
OpenAI-compatible server, and a headless browser driving the admin page at
desktop and phone sizes. Every step was screenshotted: start, add a provider,
add a model and a route, create a key, send requests (both formats,
streaming, errors), read usage, sign in with a token.

**Friction found, and what changed:**

- The startup log did not say where the admin page is, or that nothing was
  configured. It now prints the admin URL and, with no providers, what to do.
  It also said "started" before binding the ports, so a port in use printed
  success and then failure; it now binds first.
- The Requests tab crashed on a new gateway ("rows is not iterable"): the
  API returned `null` for an empty list. Empty lists are now `[]`.
- A blank page on first visit. The Overview tab now has a three-step
  checklist (provider, key, first request) until each is done.
- A new key was shown with no hint of how to use it. It now comes with Copy
  buttons and ready snippets (curl with a model that exists, OpenAI and
  Anthropic environment variables) built from the data port's real URL. The
  copied curl worked first time in the test.
- "Add provider" needed knowing the API format and URL. It now has presets:
  a built-in provider needs only its key; Ollama and LM Studio fill in their
  local URL; any `http://localhost` or private address ticks "Private
  network" by itself.
- The admin token box was always in the header, even when not needed. The
  page now asks for the token only when the API says 401.
- Key IDs in tables, raw JSON on the Status tab, timestamps in UTC, weight
  boxes next to a single key, a dialog wider than a phone, tabs not kept in
  the URL. All fixed: names, readable tables, local times, weights only with
  two or more entries, a narrow layout, `#tab` links that survive reloads.
- Error messages that were right but unhelpful (ADR-0023): an unknown model
  now lists what works; a provider key sent as the gateway key says so; a
  provider refusing the gateway's own key is a 502 naming the provider, not
  a 401 that blames the client; a paused route says why and where to look.

**Checked:** `make test` (new `errors_test.go`), the full flow again in the
browser from an empty database, no console errors, the pasted provider key
absent from the database file and the logs.

**Learned:**

- A test of the empty state catches what every other test misses: all the
  existing tests started with traffic.
- Two keys on one request means two kinds of 401, and only one of them is
  the client's to fix.
- Asking "what does the person do next?" for each message found more than
  reading the code did.

**Not done:** pasting a provider key still needs `TINY_AIGW_SECRET_KEY` set
before start. A generated key file next to the database would remove that
step but weaken ADR-0022 (a copy of the data folder would hold both). That
is the owner's call.

**Next:** decide on the master-key question above; maybe a "Test" button per
provider that lists its models.

## 2026-12-07 (night): the admin page becomes a React app, as in release-hub

**Asked:** make the UI like release-hub's. The owner chose the same stack
over a look-alike in plain JavaScript.

**Done:**

- `web/` copies release-hub's setup: React 19, Vite, Tailwind 4, React
  Router, React Query, react-hook-form and zod, and the groot UI kit and
  shell vendored under `web/vendor/groot/`. pnpm builds it into `web/dist`;
  `web/embed.go` embeds that into the binary.
- Every screen of the old page was rebuilt: Overview (checklist, stats, usage
  by model, key, provider, route or day), Keys (create dialog that shows the
  key once with snippets), Requests, Providers (presets, key lines), Models
  (Test, prices, unpriced models), Routes (weights, fallbacks, the "Tries"
  preview), Status, Settings (limits, backup, theme) and a sign-in page.
  Old links such as `/#providers` land on the new page.
- `internal/server/spa.go` serves the app: files as they are, any other path
  `index.html`, a missing `assets/` file 404. The admin token now guards only
  `/api/`, `/metrics` and `/debug/`. The page has a strict
  Content-Security-Policy. `admin.html` is gone.
- The groot shell's auth store is overridden (as release-hub overrides it)
  with a token store: it checks `GET /api/keys`, and knows when no token is
  needed at all.
- `make build` = `make web` + `make go`; `make web-dev` for live editing; the
  Dockerfile has a `ui` stage.
- ADR-0024 supersedes ADR-0017. New chapter: [14 The admin UI](14-the-admin-ui.md).

**Checked:** `make test` (new `spa_test.go`); a headless browser from an
empty database: add a provider ("Other OpenAI-compatible", private network
ticked by itself), add and test a model, add a route, create a key and run
its copied curl, see it in Requests and Overview, Status, save a setting and
reload, revoke the key, an old `#tab` link, phone layout without sideways
scrolling. Then with an admin token: wrong token refused, right token kept
across reloads, log out. No console errors; the new key is not in the log.

**Learned:**

- The strict CSP caught a library (zod) probing for `eval`. Harmless, but it
  showed as an error in the console; one line of configuration, loaded
  before any schema, removes it.
- A browser test that clicks "the last button named X" races the dialog
  opening. Scope the search to the dialog.
- Most of the old page's 700 lines were building table rows by hand; with a
  shared `TableCard` each page is mostly its column list.

**Next:** the master-key question from the previous entry is still open.

## 2026-12-08: `TINY_AIGW_SECRET_KEY` is required

**Asked:** settle the open question from the end-to-end run. First answer:
generate the key if it is not set on the first run. After seeing it built,
the owner changed course: no generated key; the variable is mandatory and
the server does not start without it.

**Done:**

- `serve` calls `secret.RequireMasterKey` before opening the database or a
  port. Without the variable it exits with what the key is for and how to
  make one (`openssl rand -base64 32`).
- The admin page lost its "cannot store keys" mode and the API its
  `can_store_keys` field: a pasted key is always encrypted.
- ADR-0025 amends ADR-0022 and records the generated key file as tried and
  rejected (it would put the locked keys and their key in one folder).
- The quick start (README, website), the labs in chapters 00 and 14, the
  Dockerfile, DESIGN and chapter 12 set the variable.

**Checked:** `make test`; by hand, `serve` without the variable prints the
message and exits 1 before binding a port; with it, the gateway starts and a
pasted key is stored as `enc:...`.

**Learned:** building the convenient option first made its cost concrete:
the key file sat in the same folder as the database it protects.

**Next:** a key rotation command, so changing the master key does not mean
pasting every provider key again.


## 2026-12-11: one port, the admin side under `/admin/`

**Asked:** drop the second listener; serve the admin API and UI on the main
port under `/admin`.

**Done:**

- `Server.Handler` is the one route table. `/admin/` goes to the admin
  table through `http.StripPrefix`, so the admin routes read as before
  (`/api/keys`, `/metrics`, `/debug/pprof/`). `/admin` and `/` redirect to
  `/admin/`. `admin` is now a reserved provider name.
- `serve` opens one listener; `--admin-addr` / `TINY_AIGW_ADMIN_ADDR` are
  gone, and the Dockerfile exposes only 8080.
- Without an admin token the admin API also refuses requests that carry a
  forwarding header: a reverse proxy on the same machine connects from
  loopback and would otherwise pass the loopback check for everyone.
- The UI: Vite `base: "/admin/"`, React Router `basename="/admin"`, API
  calls at `/admin/api/...` (one `ADMIN` constant, plus the auth-store
  override). Setup snippets use the page's own origin, so
  `Options.PublicURL` and the `public_url` field are gone.
- ADR-0026 supersedes ADR-0014. Chapter 14 explains base paths, chapter 12
  "who is this machine"; README, DESIGN, PRD and the labs use the new URLs.

**Checked:** `make test`, `pnpm --dir web typecheck`, `make web`; by hand,
the built binary on one port: `/` and `/admin` redirect, `/admin/keys`
reloads into the UI in a real browser with no console errors,
`/admin/api/keys` answers locally, 403 with `X-Forwarded-For`, `/api/keys`
is not the admin API.

**Learned:** a prefix has to be taught to three programs that build URLs
(server, bundler, router); `StripPrefix` keeps the Go side from repeating
it. Moving the admin side onto the public port moved its safety onto the
admin token, and exposed the reverse-proxy-on-loopback case.

**Next:** consider requiring `TINY_AIGW_ADMIN_TOKEN` whenever the listen
address is not loopback, as ADR-0025 did for the master key.


## 2026-12-12: prices from the provider, then config, then models.dev

**Asked:** how is cost tracked, and do we keep the provider's response? Then:
use models.dev as a fallback for prices; refresh off by default; the
provider's own cost is the source of truth.

**Found:** responses are never stored (only token counts are read from
them). Cost came only from a configured price, so every `provider/model`
request and every passthrough call to an unconfigured model was recorded at
$0 and never counted against a budget. OpenRouter's `usage.cost` was
ignored.

**Done:**

- `internal/pricing`: reads models.dev's catalog shape, looks a price up by
  provider and upstream model (`gemini` -> `google`, a trailing date retried
  without it). A trimmed copy, 9,667 prices, is built into the binary
  (`models.json`, one model per line); `make prices` (`cmd/pricegen`)
  rebuilds it. `-pricing-refresh` / `TINY_AIGW_PRICING_REFRESH` re-downloads
  it in the background (off by default, at least hourly, 64 MB limit,
  atomic swap, failures keep the old table).
- The provider's reported cost is parsed (`reportedCost`: OpenRouter's
  `cost`, plus `upstream_inference_cost` with BYOK) in unified mode and by
  the passthrough tap, into `schema.Usage.CostUSD`.
- `Server.cost` picks the price when a request finishes: provider, then
  config, then models.dev, then none. Migration 003 adds
  `requests.price_source`.
- The Models page lists as unpriced only models that none of the three
  sources price; the Requests page shows the source on hover and "no price"
  for `none`.
- ADR-0027; chapter 09 gained "Where the price comes from"; glossary,
  DESIGN, README, example config updated. The ADR index also gained the
  missing row for 0026.

**Checked:** `make test` (new: `TestPriceSources` for every source in
unified and passthrough mode, `TestReportedCost`, `internal/pricing`
tests), `pnpm --dir web typecheck`, `make web`; by hand, the built gateway
in front of the mock: a dated Anthropic name and an OpenRouter model priced
from models.dev, a reported cost recorded as `provider`, an unknown model as
`none`.

**Learned:** the order is a statement about trust: what the provider billed,
then what the owner typed, then a public list. A list price ignores
long-context tiers, so `price_source` matters for reading the numbers.

**Next:** long-context tiered prices (models.dev's `context_over_200k`), and
a way to point a custom provider name at a models.dev id.


## 2026-12-12: opt-in storage of request and response bodies

**Asked:** are requests and responses logged? Then: build it, with a
per-key opt-in.

**Found:** only metadata was recorded (the `requests` row and its stdout
line). Bodies were left out on purpose (PRD privacy row, F29 planned for
after v1). DESIGN.md's schema sketch already listed `log_bodies`, but no
migration had it.

**Done:**

- Migration 004: `api_keys.log_bodies` (default off) and the
  `request_bodies` table. `db`: `SetLogBodies`, `RequestBody`,
  `PruneBodies`; `WriteBatch` takes bodies; `RecentRequests` sets
  `has_body`.
- `internal/server/bodies.go`: `bodyCapture` wraps the `ResponseWriter`
  right after authentication and keeps up to 256 KiB of what the client
  receives; the request is kept as the client sent it. Covers unified,
  passthrough, streams and gateway-written errors with one wrapper.
- `internal/usage`: rows and bodies share the queue; queued body bytes are
  capped at 32 MiB, over which the body (not the row) is dropped and
  counted (`tinygw_body_dropped_total`). Bodies never reach stdout.
- Retention: `defaults.body_retention_days` (default 7, never more than the
  request log); the prune job now runs hourly.
- Admin API: `PATCH /api/keys/{id}` (`log_bodies`),
  `GET /api/requests/{id}/body`. CLI: `keys create -log-bodies`,
  `keys bodies <id> on|off`.
- UI: a "Bodies" checkbox per key (turning on asks first), the option in
  Create key, a "Body" button on the Requests page that shows both sides,
  and the retention box in Settings.
- ADR-0028; chapter 10 gained "Storing bodies, opt in"; glossary (body,
  opt-in, truncate, wrapper); DESIGN, PRD (F29, open question 3),
  chapter 12, AGENTS.md's logging rule and the example config updated.

**Checked:** `make test`, `go test -race` on db, usage and server (new:
`TestBodiesOptIn`, `TestBodyCapture`, `TestBodies` in db and usage),
`pnpm --dir web typecheck`, `make web`. By hand against the mock: a stored
stream is byte for byte what curl received, `has_body` is set, the prompt
is not in the stdout log, and after `keys bodies <id> off` a new request
has no body.

**Learned:** capturing a stream means copying what passes, because the
gateway never holds the whole stream. Wrapping the `ResponseWriter` does
that in one place, and `Unwrap` keeps `http.ResponseController` flushes
working through the wrapper. A queue counted in rows does not bound memory
once rows carry large bodies, so it needs a byte limit too.

**Next:** see whether 256 KiB cuts most real agent prompts; if so, make the
cap a setting. Perhaps store the provider-side request on unified routes.

## 2026-12-12: a Requests page you can read

**Done:** went through the admin UI in a browser as a user would and fixed
what got in the way.

- Requests: the table no longer runs off the side. A row opens a detail
  dialog: timings, tokens, cost and where the price came from, provider,
  endpoint, request id, the error, and, for keys that store bodies, the
  conversation (Conversation, Request and Response tabs). `j`/`k` step
  through requests. Filters by key and outcome live in the URL; a Live
  button pauses refreshing, and refreshing also stops while a detail is
  open. Empty states say why the list is empty and how to change that.
- `web/src/lib/conversation.ts` reads OpenAI, Anthropic, Gemini and
  Responses bodies, plain or streamed, into one list of turns.
- Keys: the name links to that key's requests; limits, a spend bar against
  the budget, and the Bodies switch fit on one row; Revoke moved into a
  "…" menu. A request with no body offers to turn storage on for its key,
  with the same confirmation as the Keys page (`useLogBodies`).
- Numbers: `$0`, `<$0.0001`, `1.2 s`, `12.3K` instead of long decimals.

**Checked:** `pnpm --dir web typecheck`, `make web`, `make test`; by hand
in the browser against the mock provider: OpenAI and Anthropic streams, a
404, a 503 with a retry, a 300 KB prompt cut at 256 KB, the no-body offer
and its confirmation, the menu, the filters, and a 768 px wide window
(the table scrolls inside its card there).

**Learned:** a stored stream has to be replayed, not parsed as one JSON
document. A body cut at its size limit is not JSON any more, so the page
must say so rather than show nothing.

**Next:** a search box over the requests (model, error text); maybe hide
the token column on narrow screens.

## 2026-12-12: a Connect page for coding agents

**Why:** the owner wanted to point other apps (Pi, Claude Code, OpenCode...)
at the gateway quickly. The only help was three generic snippets shown
once after creating a key, so every agent meant a trip to its docs.

**Done:**

- `web/src/lib/agents.ts`: one object per agent (Claude Code, Pi,
  OpenCode, Kilo Code, Hermes, GitHub Copilot, Cline, Roo Code, Aider,
  Codex CLI, Other), each a function from `{base, key, model}` to numbered
  steps with snippets and a docs link. Formats checked against each
  agent's docs on this date.
- `web/src/components/ConnectAgents.tsx`: search, a tile grid folded after
  six, and the picked agent's steps. `Snippet` folds long text ("Show N
  more lines"); copy still takes all of it.
- `web/src/pages/Connect.tsx` at `/connect`, in the sidebar: paste a key
  (page memory only) and pick a model; the "Key created" dialog uses the
  same picker with the new secret. The Overview checklist's last step links
  to it. `howToUse` in `lib/snippets.ts` is gone.
- ADR-0029; chapter 14 gained "Connecting an app", two Try-it items and a
  Check-yourself question; glossary: base URL; DESIGN and README updated.

**Checked:** `pnpm --dir web typecheck`, `make web`, `make test`. By hand in
a browser: the page renders, a pasted key and the model fill every
snippet, switching agents works.

**Learned:** every agent wants the same three facts (base URL, key,
model), only in a different file shape, so a template per agent is enough.
Codex CLI dropped Chat Completions and now speaks only the Responses API,
so it cannot use the gateway today; its entry says so instead of showing a
config that would fail. Claude Code's `/model` picker only lists gateway
models whose name contains "claude" or "anthropic".

**Next:** try each snippet against a real install (OpenCode's new
`providers` format and Hermes were taken from docs, not run). Consider
`/v1/responses` so Codex can connect.

## 2026-12-12: Connect asks for nothing

**Why:** using the Connect page, the owner found its two fields were the
slow part: pasting a key only to copy it out again, and a model box that
said `zai-coding-plan/<model>` on an install with no models configured.
They also wanted the agents' own logos.

**Done:**

- No key field: snippets always say `<your-gateway-key>`; the "Key
  created" dialog still fills in the real secret.
- `/api/config/all` gains `used_models` (what apps sent in 30 days, as a
  name they can send again) and `provider_models` (per enabled provider,
  the models the pricing catalog knows; `pricing.Table.Models`). The model
  box defaults to the first route, model, used model or catalog model, and
  suggests all of them.
- Official logos in `web/public/agents/` (Claude, OpenCode and Codex as
  executor.sh draws them; the rest from each project's repo), shown by
  `web/src/components/agent-logos.tsx`: a CSS mask filled with the text
  colour for one-colour marks, a plain image for Claude's orange.
- ADR-0030 (amends 0029); chapter 14 updated.

**Checked:** `make test` (new: `TestModels`, `TestAdminUsedModels`),
`pnpm --dir web typecheck`, `make build`. In a browser with only
`ANTHROPIC_API_KEY` set: the model box shows a real `anthropic/...` name
and every logo draws in the theme colour.

**Learned:** a CSS mask turns any one-colour SVG file into something that
behaves like an icon font (it takes `currentColor`), without putting the
file in the JavaScript bundle. The mask image is fetched like any image,
so `img-src 'self'` already allows it.

**Next:** catalog models are sorted by name, so the default can be an old
model on a provider nobody has used yet; a release date from models.dev
would allow "newest first".


## 2026-12-12: the Requests page becomes a log explorer

**Asked:** make the admin UI, the request log above all, as slick as
Cloudflare's AI Gateway logs. Study the Cloudflare dashboard in the browser
(through Aside) and bring the good parts over.

**Done:**

- `GET /api/requests` takes `since` (`15m`, `24h`, `7d`); `db.RecentRequests`
  gained a `since` argument (`WHERE ts >= ?`). Test in `db/db_test.go`.
- `web/src/pages/Requests.tsx`: one toolbar (search, key, time window, Live,
  a "…" menu to refresh, copy or download the rows as JSON or CSV); totals
  over the rows on screen (requests, errors, tokens, cost, median and p95
  duration); a full-width table in Cloudflare's shape (`466 in`,
  `1,042 ms`, a round status icon, the time with its UTC offset). Hovering
  a value offers greater than / less than / filter / copy.
- `web/src/lib/logQuery.ts`: the query language (`glm`, `model:glm`,
  `status:error`, `in>30000`, `-provider:zai`), with suggestions as you
  type and quick queries when the box is empty. `/` focuses it.
- `web/src/components/RequestDetail.tsx`: a row opens in place (several
  at once): cost, duration, first token, tokens, reasoning, cache; Details
  (request and response side by side), Conversation, Raw JSON (the log
  record with both bodies); Expand for full screen with `j`/`k`; Share
  copies `?id=…`; a strip with endpoint, streaming, provider, upstream
  model, key.
- `web/src/components/JsonView.tsx`: a foldable JSON tree with a filter
  that prunes to matching branches; streams appear as `streamed_data`.
- Old `?show=errors` links still work (they become `status:error`).
- ADR-0031; chapter 14 "Reading a request" rewritten, two experiments and
  two questions added; six glossary terms; DESIGN.md's API row.

**Decisions:** ADR-0031. The window and key are filtered by SQLite, the
search by the browser over at most 1,000 rows, so no query parser in Go
yet. The JSON viewer is hand-written rather than a dependency (ADR-0013).

**Checked:** `make test`, `pnpm --dir web typecheck`, `make web`. In the
browser against `mockllm` (streamed, plain, a 503 with a retry, a cut
stream, a tool call): search and suggestions, hover filters, opening
rows, the three views, the JSON filter, Expand, light and dark, and a
390 px wide window (the table scrolls inside its card).

**Learned:** Cloudflare's search "help" is not a page but the
autocomplete list itself: every field with its type and one line. That is
cheaper to build than docs and teaches the language as you type. A
floating toolbar that is merely `invisible` still takes up room for
scrolling, so the last column's toolbar opens to the left.

**Not done / open:** Cloudflare's saved queries, the "group by" builder and
the location and user-agent columns (the gateway stores neither). A shared
link opens only inside the loaded time window.

**Next:** store the client's `User-Agent` per request (a migration) so the
log can show which app made each call; maybe a small requests-over-time
bar chart above the table.

## 2026-12-12: whole bodies, and a request panel that slides in

**Asked:** open a request in a panel on the right instead of under its row;
stop cutting stored bodies at 256 KB, and explain what the cap was for.

**Done:**

- `RequestSheet` (`web/src/components/RequestDetail.tsx`) replaces the
  inline detail and the full-screen dialog: a non-modal panel that slides
  in from the right. Clicking another row switches to it, the open row is
  marked, `j`/`k` step, Esc closes, Expand widens it to the whole window.
  Request and response stack when narrow and sit side by side when wide,
  by a container query on the panel.
- `internal/server/bodies.go`: the request is stored whole; the response
  up to 32 MiB (`maxStoredResponse`). `usage.Options.BodyQueueBytes`
  default 32 MiB to 256 MiB. New check in `TestBodiesOptIn`: a 600 KB
  prompt is stored whole.
- UI wording no longer says 256 KB; the "store bodies?" confirmation says
  bodies are saved whole.
- ADR-0032 (amends 0028), ADR-0033 (amends 0031); chapters 10 and 14,
  DESIGN.md, three glossary terms.

**Decisions:** the cap had three jobs: bound in-flight memory, bound the
write queue, limit disk. The request was already bounded by
`max_body_bytes`, so its own cap only threw data away; the response keeps
a ceiling no real reply reaches. Disk is the real cost, and
`body_retention_days` is its lever (ADR-0032).

**Checked:** `make test`, `pnpm --dir web typecheck`, `make web`. In the
browser against `mockllm`: a 450 KB prompt (112K tokens) stored and shown
whole, the panel opening, switching rows, Expand, Esc.

**Learned:** the 256 KiB cap's own "revisit when" fired within a day: real
agent prompts are 100K tokens. A side panel over the app needs to sit
above the shell's sidebar, or Expand slides under it.

**Next:** compress stored bodies (agent prompts repeat and shrink 5-10x).

## 2026-12-12: compress stored bodies

**Asked:** keep whole bodies, but take less disk.

**Done:** `db/bodies.go` (`compress`, `decompress`); `db.WriteBatch`
gzip-compresses each stored request and response and marks the row
`encoding = 'gzip'` (migration `005-compress-bodies.sql`);
`db.RequestBody` decompresses, bounded at 64 MiB. Older rows stay plain
and still read. Tests in `db/db_test.go`. ADR-0034; chapter 10 section,
experiment and two questions; DESIGN.md; two glossary terms.

**Decisions:** ADR-0034. gzip from the standard library rather than zstd
(a dependency, ADR-0013); compression on the writer, not the request path
(ADR-0011).

**Checked:** `make test`, `make web`. End to end on a fresh database: a
453 KB agent-style prompt stored as 122 KB (3.7x), its 76 KB streamed
reply as 1.4 KB (53x), both read back byte for byte through the admin API.

**Learned:** the stream is where most of the space went: every few
characters of text come wrapped in the same 150 bytes of JSON, which is
exactly what compression removes.

**Next:** if disk is still the limit, store each agent conversation once
and each request as its new turns; agent prompts are the previous prompt
plus a few messages.

## 2026-12-12: the "Key created" dialog scrolls

**Asked:** After creating a key and picking OpenCode, the long config ran off
the bottom of the dialog and could not be reached.

**Done:** `web/src/pages/Keys.tsx` wraps the key-created content in groot's
`DialogBody` instead of a plain `div`.

**Decisions:** none.

**Learned:** groot's `DialogContent` caps its height at the viewport and
hides overflow; only `DialogBody` scrolls (`min-h-0 flex-1 overflow-y-auto`).
Any dialog whose content can grow should put that content in `DialogBody`,
as `ConfigDialog` already does. Header and footer stay put while it scrolls.

**Not done / open:** nothing.

**Next:** none from this fix.

## 2026-12-13: a playground for trying models

**Asked:** A playground like the provider consoles: a system message, a
conversation, a model picker, settings, the answer streaming in, and the
request as code.

**Done:** `POST /admin/api/playground/chat` (`internal/server/playground.go`)
runs an OpenAI-format chat through `unifiedChat` as the built-in identity
`playground`; `unifiedChat` takes an optional key and `call.useKey` sets it.
Rows have mode `playground` and the full `/admin/...` path. A Playground
page (`web/src/pages/Playground.tsx`, `web/src/lib/playground.ts`): system
message, user/assistant turns (click the role to switch it), ⌘↵ to send,
Stop, a Reasoning fold, timing and tokens with a link to the request,
Parameters (temperature, max completion tokens, top P, reasoning effort,
stop sequences, stream) and a Code tab (Python, TypeScript, curl). Test in
`internal/server/playground_test.go`. ADR-0035; chapter 14 section,
experiment and question; DESIGN.md; glossary.

**Decisions:** ADR-0035: run as a built-in identity behind the admin token
rather than ask for a virtual key or create a hidden one.

**Checked:** `make test`, `pnpm --dir web typecheck`, `make web`. Against
`mockllm`, a streamed call through the route returned 40 tokens and logged
a row with key `playground`, mode `playground`.

**Learned:** the admin side strips `/admin` before its handlers run, so a
row logged from there would say `/api/...`; the playground puts the prefix
back.

**Not done / open:** the screenshot's "Studio" tab; tools, images and the
Anthropic format in the playground; comparing two models side by side.

**Next:** the owner tries it with real providers.

## 2026-12-13: a top bar instead of the sidebar

**Asked:** Move the sidebar to a top bar with only Overview and Requests,
put everything else under Settings, and keep the UI clean.

**Done:** `web/src/components/TopNav.tsx`: brand, Overview, Requests, and on
the right ⌘K, a Settings gear and the account menu (command palette,
settings, log out). It goes in through the shell's `Layout header` prop,
so `web/vendor/groot/` is untouched. `web/src/pages/settings/SettingsShell.tsx`:
a grouped menu (Access, Routing, Gateway, Personal) beside the page, a
sideways-scrolling row on phones. `App.tsx` now has two lists, `MAIN` and
`SETTINGS`, feeding the routes and ⌘K; `/keys` and the other old paths
redirect to `/settings/<id>` with their query string. Limits, Backup and
Appearance became pages with their own `PageLayout`. Links in Overview,
Connect, Playground, Models and Routes point at the new paths. ADR-0036;
chapter 14 section, worked example, experiment and question; glossary
("Nested route"); DESIGN.md.

**Decisions:** ADR-0036: our own settings layout rather than groot's
full-page `Settings`, because our pages bring their own titles and buttons.

**Checked:** `pnpm --dir web typecheck`, `make web`, `make test`. In a
browser: `/admin/keys` lands on `/admin/settings/keys`; the layout at
1280 px and at phone width.

**Learned:** the shell's `Layout` already accepts a custom header, which
also turns off its sidebar offset and mobile bar.

**Not done / open:** the Playground sits under Settings as asked; it could
move back to the top bar if it gets used daily.

**Next:** the owner looks it over.

## 2026-12-13: an end-to-end pass, and one home for each shared rule

**Asked:** Test the app end to end, find the frictions and fix them;
improve the architecture (the improve-codebase-architecture skill) and
organise the code so others can use it.

**Done:** Ran the lab (`mockllm` plus the gateway) and went through the
CLI, the unified and passthrough APIs (streaming, errors, limits) and the
admin page, including the playground. Fixed what got in the way:

- The Overview's error count ignored streams that broke after the first
  byte (logged as 200 with `stream_truncated`); `db.UsageSummary` now
  counts them, as the Requests page already did.
- `GET /v1/messages` or `POST /v1/responses` said "no provider named v1".
  A `/v1/{path...}` handler now answers 405 (wrong method) or 404 naming
  the unified routes and the passthrough prefix.
- The unknown-provider error pointed at `gateway.yaml`; it now points at
  the admin page.
- `tiny-ai-gateway -h` printed `serve`'s flags as if they were the
  program's. `help`, `-h` and `--help` now list the commands; unknown
  commands point at `help`.
- `keys create` printed `localhost:8080` whatever `TINY_AIGW_ADDR` said,
  and did not say a running gateway needs up to a second to accept the
  key (the first request I sent was refused for exactly that reason).
- `/v1/models` answered 401 for every auth error and skipped the
  `rejected{auth}` metric.
- A `fallback_on` typo silently disabled fallback; `config.Build` now
  refuses names that are not failure classes (`schema.FallbackClasses`).
- `make lab` and `examples/lab.yaml`: the lab in one command.

Architecture (ADR-0037): `config.Load`, `Compile` and `Import` are the one
way in to the stored config (they replace six hand-written copies in
`state.go` and `main.go`); `auth.Create` replaces `server.CreateKey`;
`db.KeyRecord.Status` and `db.Prune` take rules out of `main`;
`internal/edge/errors.go` holds every error body, which fixed a drift
(Anthropic passthrough 503 was `api_error`, now `overloaded_error` as on
`/v1/messages`). Removed dead code: `server/util.go`, `edge.ParseDataURL`,
`State.Store`, two copies of a sorted-keys helper. Renamed
`config/store.go` to `rows.go`, since it converts and stores nothing.
`CONTRIBUTING.md` (setup, the lab, a "where to change what" table) linked
from the README. Chapter 05: "One way in: a deep module", an experiment
and a question; glossary ("Deep module"); DESIGN.md sections 5, 11, 13, 15.

**Decisions:** ADR-0037.

**Checked:** `make test` (new tests: truncated streams counted as errors,
`db.Prune`, unknown `/v1/` paths, `fallback_on` typos). `make lab` with
`TINY_AIGW_ADDR=127.0.0.1:8189`: chat, streaming, an in-stream error
(counted in `/admin/api/usage`), the new 404 and 405 answers, `help`,
`keys list`, `check`. The playground streamed `mock/mock_err2_tokens5`
and showed the error.

**Learned:** the error types for the same status had drifted between two
copies of one table within a few weeks. Copies diverge; that is the case
for one home per rule.

**Not done / open:** the upstream attempt step (`upstream.Do`, classify,
`h.Failure`) is still written four times (passthrough, chat, embeddings,
model test), each slightly different; folding it into one function touches
the commit-point rules (ADR-0009) and deserves its own session.
`adminTestModel` prices with the configured price only, skipping
provider-reported cost and models.dev. `/v1/models` lists nothing when only
`provider/model` names are in use.

**Next:** the owner reviews; then the shared attempt step.

## 2026-12-13: the rest of the architecture review

**Asked:** Do all the recommendations from the review above.

**Done:**
- `internal/server/send.go`: `send` makes one upstream request,
  classifies a failure and tells the deployment's health. Passthrough,
  chat, embeddings and the model test all use it; `transportError` moved
  there too. Side effect: a redirect on the unified API is now a client
  error that is never retried, as it already was on passthrough.
- `call.settle` ends a unified request; chat and embeddings share it, so
  embeddings errors now carry `Retry-After` and follow the client's format.
- The model test runs through the call lifecycle as the built-in `admin`
  identity: logged with metrics and priced in ADR-0027's order (it used
  the configured price only), with `price_source` in its answer and on
  the Models page ("no price known"). It uses a throwaway health, so
  testing a failing model six times no longer opens the breaker clients
  depend on.
- `/v1/models` also lists `provider/model` for each model the pricing
  catalog knows on an enabled provider, so model pickers in OpenCode or
  Cline are not empty when nothing is configured.
- `edge.AppendString` unexported (only `edge` uses it).
- ADR-0037 gained two rows; chapter 07: where `send` lives, an experiment
  and a question; DESIGN.md sections 5 and 15.

**Decisions:** keep `edge.NewID` where it is: the code scan suggested
moving it, but `edge` uses it for response ids, so it belongs there.
`GET /api/config` and `GET /api/config/all` stay two views; merging them
means changing the Status page and buys little.

**Checked:** `make test`, `go test -race ./internal/server`,
`pnpm --dir web typecheck`, `make web`. New tests: model test pricing,
its log row, the breaker left closed; catalog names in `/v1/models`. In
the lab: chat, a 503, an embeddings 429 with `Retry-After: 2`, a
passthrough 503 forwarded as the provider sent it, and a model test with
`price_source: config`.

**Next:** the owner reviews.

## 2026-12-13: an end-to-end pass over the admin UI

**Asked:** Test the UI end to end, find frictions and fix them.

**Done:** Walked every page in the lab (onboarding, keys, providers,
models and their test, routes, requests and the detail panel, status,
limits, backup, connect, appearance, the ⌘K search). Fixed:
- A typo in a key's models list (`mok/*`) was saved, and then every
  request got 403. `provider/...` entries must now name a configured
  provider, on the admin page and in `keys create` (ADR-0038).
- Keys could not be edited. The Keys page has an Edit item;
  `PUT /admin/api/keys/{id}` changes name, models, limits and budget and
  keeps the secret (ADR-0038, chapter 06 "Changing a key").
- On the Routes form, "Add fallback" started on the route's own model.
  A new row now starts on the first model not already in the other list.
- Status showed "1" key for providers with no key set (an empty secret
  was counted). It shows "none" now.

**Learned:** the secret answers "who", the settings answer "what". Keeping
them apart is what lets a budget change without breaking any app.

**Checked:** `make test` (new `TestAdminKeyAllowlistAndEdit`),
`pnpm --dir web typecheck`, `make web`; in the browser: the typo refused
with the providers named, the edit saved and the same secret still
answering, Status "none", fallback defaulting to another model.

**Next:** the owner reviews.

## 2026-12-13: pick models instead of typing them

**Asked:** The Models page asked for a model's name to be typed even
though the provider was configured. Offer the available models, let the
owner pick, and make adding models quicker.

**Done:**
- `provider.ListModels` (`internal/provider/models.go`) asks a provider
  for its model list in each wire format.
- `GET /admin/api/config/providers/{name}/models` returns that list with
  models.dev prices, or models.dev's list with the reason when the
  provider cannot be asked.
- "Add models" (`web/src/components/ModelPicker.tsx`,
  `web/src/pages/Models.tsx`): a searchable checklist with prices, chips
  for what is picked, Enter to pick the first match, any typed name
  allowed, several models in one save. Models already added show as
  "added". Names never overwrite an existing model. Editing a model
  suggests names from the same list; price boxes show the models.dev
  price as their placeholder.

**Decisions:** ADR-0039: ask the provider first, fall back to models.dev,
do not copy prices into the configuration.

**Learned:** every provider already publishes its model list; the
gateway holds the key, so it is the natural one to ask.

**Checked:** `make test` (new `TestAdminProviderModels`,
`TestParseModelList`), `pnpm --dir web typecheck`, `make web`; against
the mock (live list) and OpenAI with a bad key (models.dev list with the
401 explained).

**Not done / open:** the dialog was not clicked through in a browser.

**Next:** the owner tries "Add models" with a real key.

## 2026-12-13: a provider's key is checked, and allowlists are picked

**Asked:** Of the follow-ups to "pick models", do the provider flow and
the key allowlist picker first.

**Done:**
- Providers table: a **Key** column (`KeyCheck`) shows whether the key
  works, from the model-list request, with "check again". Each row has
  "Add models".
- Adding a provider moves straight to "Pick models for <provider>"
  (`ModelDialog`, now in `web/src/components/ModelDialog.tsx`, with an
  `intro` and "Skip"). Saving a provider clears its cached check.
- `provider.ListModels` replaces the key with `[the key]` in the
  provider's error text (OpenAI echoes it).
- Keys page: "Models it may use" is `AllowlistPicker`: routes, models,
  `provider/*`, and a provider's models after typing `openai/`. Unknown
  providers cannot be added.
- The search-and-checklist UI is one component, `Picker.tsx`, used by
  `ModelPicker` and `AllowlistPicker`.

**Decisions:** ADR-0040: the model list is the key check (free, needs the
key, and its answer is what you want next); save even when it fails.

**Learned:** a key check and a model list are the same request; using one
for both means one cache and one error message.

**Checked:** `make test` (new `TestListModelsHidesTheKey`),
`pnpm --dir web typecheck`, `make web`.

**Not done / open:** not clicked through in a browser. This branch is
stacked on the "pick models" branch (PR #21).

**Next:** routes that can use any available model; test-all on Models.


## 2026-12-14: first principles, and the friction found on the way

**Asked:** Rethink the gateway from first principles and remove friction
for everyone who touches it: the operator at the command line, the client
SDKs, the person on the admin page, and the next reader of the code. ADRs
were treated as non-binding for this session.

**Done:** parallel audits of the CLI, the client API, the admin UI and the
architecture, each followed by fixes, then an end-to-end run and this
clean-up. By area:

- **CLI** (`d185681`, `0395ebb`): `check` validates the YAML file and the
  stored config without writing, prints every provider problem and fails
  when a provider is disabled. Only `serve` creates a database; `-h`,
  `--help`, `help COMMAND` and `-v` work before any database opens; flags
  may follow arguments; `keys revoke` takes the full `tgw_` key. Startup
  names the providers and where each came from, the absolute DB path, and
  how to reach the admin page. `keys create` prints the base URL from
  `-url`, `TINY_AIGW_URL` or `TINY_AIGW_ADDR`.
- **Client API** (`ccc54c1`, `8f59315`, `c059a6f`): `/v1/models` merges each
  provider's own model list (cached) with the pricing catalog and the key's
  allowlist, and leaves out disabled providers. An alias, its
  `provider/upstream` name and the bare upstream name are one model to an
  allowlist. Refusals that retrying cannot fix send `x-should-retry: false`.
  The "paused" 503 names the provider, its last error and when it is tried
  again. `POST /v1/messages/count_tokens` works. A missing `/v1` gets a 404
  that says so. Responses echo the model name the client sent. A key that
  looks truncated is called that, not a provider key.
- **Config and reliability** (`85d6663`, `8ff9c97`, `63149ad`): a provider
  whose key cannot be read is disabled with a **provider problem** instead
  of stopping the gateway, and import no longer needs provider secrets.
  401/403 and 429 cool down the provider key (`anthropic#0`), shared by
  unified and passthrough; the 5xx breaker stays per model and key.
  Passthrough retries at least twice. Deleting an environment provider
  records it in `disabled_providers`, and it can be turned back on. Route
  names with `/` are refused. Spend rolls over by the clock and each row is
  booked under its own month.
- **Admin UI** (`3bababd`, `b2baa47`, `5d13072`, `91a086a`, `05e5a1a`): every
  working page is in the top bar (old `/settings/*` URLs redirect); Settings
  keeps only limits, backup and appearance. Providers shows the provider →
  model → route → key chain, problems as warnings, and a "next: create a
  key" step. Status says "degraded"; requests say how many attempts and
  why. Overview has a copy-ready curl and counts only provider and gateway
  failures as errors. The playground can run as any key and recovers
  cleanly from an error.
- **Today:** merged the docs-drift branch (DESIGN, PRD, example config) and
  corrected it: cooldowns are per provider key, not per deployment. DESIGN
  now covers provider problems, `disabled_providers`, `/v1/models`,
  `count_tokens`, `x-should-retry` and the echoed model name. A request to
  a disabled provider now gets `X-Gateway-Provider` and
  `x-should-retry: false` with its 503 (`UpstreamError.Final`,
  `Route.ProblemProviders`).

**Decisions, and the ADRs that now lag:** no new ADRs were written this
session. These changes contradict or extend accepted ADRs and need one
each before the next release: the cooldown scope moved from deployment to
provider key (one-way: the breaker did not move with it);
`disabled_providers`; route names may not contain `/`; responses echo the
client's model name; the admin navigation was restructured (top-level
pages, Settings reduced).

**Learned:** most friction was not a missing feature but a missing
sentence: an error that did not say what would work, a 503 that did not
say who failed or whether to retry. Failure state belongs to the thing
that failed: a rate limit belongs to the key, an outage to the model.
And a configuration error that only one provider can cause should disable
that provider, never the gateway.

**Checked:** `make test` (new cases in `TestProviderWithUnsetKeyIsDisabledNotFatal`),
`pnpm --dir web typecheck`, `make build`.

**Next:**
- (a) Merge Models and Routes into one **Alias** concept: a name that
  points at one or more deployments, with fallbacks.
- (b) Make the database the only config source: environment variables
  supply secrets only, YAML is only a backup format, and the first-start
  import goes away.
- (c) Settings that can still only be edited in YAML need a place on the
  admin page: passthrough aliases, `reasoning_budgets`,
  `default_max_tokens`, timeouts, `retry_budget_ratio`,
  `max_inflight_body_bytes`, `quirks.no_stream_options`.
- (d) Full-database backup via `VACUUM INTO`; a budget warning at 80%.
- (e) `keys create` does not know the running server's address: it only
  knows what `-url` or the environment tell it.
- Write the lagging ADRs listed above.

## 2026-12-14: one example file for any key, and "off" means off

**Why:** a re-audit found that `gateway.example.yaml` only started with
all three of Anthropic, OpenAI and Gemini keys set, and that a provider
turned off on the admin page still received passthrough traffic through
the "first provider of that kind" fallback.

**Done:**
- Built-in providers that are not on are now **off providers**
  (`Snapshot.Off`, glossary): known by name, no keys, a problem that says
  why ("openai is built in but OPENAI_API_KEY is not set", "openai is
  turned off on the admin page"). Models, route targets, `provider/model`
  names and `/openai/...` that name one get that reason as a 503. Only a
  name the gateway does not know at all is a config error, and it lists
  the providers that exist.
- The same-kind passthrough fallback is gone: `/openai/...` reaches the
  provider named `openai`, or the one `passthrough:` names. The tests now
  say `passthrough: {openai: oai, ...}` explicitly.
- Route deployments may be `provider/model`, as the unified API accepts.
- `serve` removes a database it just created when the config file fails,
  so the next start imports the fixed file.
- `/v1/v1/...` (an SDK base URL ending in /v1) says to remove the /v1.
- YAML errors name the real file and describe the expected shape instead
  of Go types; `check` lists off providers that models use,
  `disabled_providers` and unpriced models a budgeted key can reach;
  `keys create -budget` warns that budgets count priced models only;
  `keys list` shows budget, rpm and body storage; a second revoke says
  "already revoked"; the admin 403 says to use localhost or set the token;
  a model-list failure on the admin page reads "could not reach
  api.openai.com: DNS lookup failed".
- README: Claude Code uses `ANTHROPIC_AUTH_TOKEN` (what the Connect page
  sets up; the gateway takes Bearer and x-api-key both), and the checklist
  step is "send a request from an app". The website no longer says bodies
  are never stored.

**Learned:** a fallback that guesses ("the first provider of that kind")
saves one line of config and costs a surprise in exactly the case that
matters, when a provider was turned off on purpose. Explicit beats
convenient when the payload is someone's prompt.

**Checked:** `make test`.

**Next:** the admin page cannot yet edit `passthrough:` aliases (journal
item (c) above); with the fallback gone, that matters more.

## 2026-12-18: a pi extension, and model facts on /v1/models

**Asked:** a first-class extension for the pi coding agent that registers the
gateway as a provider: every model in pi's picker, with streaming, tool
calls, thinking and usage/cost working as with a built-in provider; config
by pi's own mechanisms; metadata from the gateway, adding a field to the
gateway where it lacked one; installable from this repository; tests and an
end-to-end check with pi.

**Done:**
- `GET /v1/models` entries carry **model facts** (glossary): `format`,
  `upstream`, `context_length`, `max_output_tokens`, `reasoning`,
  `input_modalities`, `pricing`, each left out when unknown
  (`internal/server/models.go`, `facts`). A route takes the smallest limits
  of every target and fallback.
- `internal/pricing` keeps `Info` (limits, reasoning, image input) next to
  each price. `models.json` gained those fields from today's models.dev
  for 9442 of its 9667 models (0.95 MB to 1.75 MB); its prices are exactly
  the ones committed on 2026-12-13. A plain `make prices` would also have
  dropped 196 models models.dev no longer lists (`openai/gpt-5` among
  them, still callable and now unpriced) and repriced 297: that refresh
  is its own decision, not part of this change.
- `integrations/pi/`: the extension. `gateway.ts` (config, list, mapping;
  no pi code, tested with `node --test`), `index.ts` (a native pi provider:
  `/login`, `refreshModels`, streams through pi's Anthropic and OpenAI
  clients), README. A root `package.json` lets
  `pi install git:github.com/AshikNesin/tiny-ai-gateway` find it.
- The Connect page's Pi recipe now installs the extension instead of a
  hand-written `models.json`.
- learn/15-coding-agents.md, five glossary terms, DESIGN.md (API surface,
  code layout), README section.

**Decisions:** ADR-0041. Facts go on the existing list (extra JSON fields
break no OpenAI client) rather than a new endpoint; Anthropic-format models
use `/v1/messages` so caching and thinking signatures survive; pi's own
catalog fills protocol details (adaptive thinking, thinking levels) while
the gateway's facts win on limits and price; env names follow pi's
`<PROVIDER>_API_KEY` shape (`TINY_AIGW_API_KEY`, `TINY_AIGW_BASE_URL`) and
accept the repository's older `TINY_AIGW_KEY`/`TINY_AIGW_URL`.

**Learned:**
- pi refreshes provider catalogs from the network only in interactive and
  RPC mode; `pi -p` and `--list-models` read the stored copy. A dynamic
  provider that relies only on pi's refresh shows a stale list forever in
  scripts, so the extension refreshes at startup when its copy is missing,
  old or from another URL.
- An auth result's `baseUrl` replaces every model's own base URL in pi. The
  gateway needs two (the root for Anthropic's client, `/v1` for OpenAI's),
  so the URL travels in the credential's `env` and each request sets its
  model's URL from it.
- pi gives extensions only five pi-ai entry points (the root, `/compat`,
  `/models`, `/oauth`, `/providers/all`). The first version imported
  `@earendil-works/pi-ai/api/*.lazy`, which loaded from the checkout (its
  dev `node_modules` had them) and failed once installed from git. The
  end-to-end runs now use a checkout with `node_modules` moved away.
- `pi auth login` does not load extensions; only `/login` inside pi reaches
  an extension provider. And pi's "default model after login" is a fixed
  table, so an extension provider always gets "no default model is
  configured" after `/login`.

**Checked:** `make test`; `npm test` and `npm run typecheck` in
`integrations/pi`; `pnpm --dir web typecheck` and `make web`. End to end
with pi 1.10.0 against a local gateway: `pi --list-models`, `pi -p` on both
paths, `/login` driven in the real TUI, thinking requests (`thinking:
adaptive` + `output_config.effort` on `/v1/messages`; `reasoning_effort` +
`include_reasoning` on chat), and a scripted upstream that streams thinking
and a `read` tool call: the tool ran, the signed thinking block went back
on the next turn, and pi's cost equalled the gateway's recorded cost on
both paths. `pi install` from a checkout and from GitHub over SSH (the
repository is private, so the HTTPS `git:github.com/...` form needs git
credentials for github.com). Not checked against real providers (no keys
used).

**Next:** if the gateway grows OpenAI's Responses API, send OpenAI models
through it, as pi does natively.

## 2026-12-18: refresh the built-in prices, and keep retired models' prices

**Done:** ran `make prices` against today's models.dev catalog. It adds 332
models and changes 297 prices; most of the changes are on aggregators
(OpenRouter, nano-gpt and the like), and none are on `openai`, `anthropic`
or `google`. It also dropped 196 models, among them OpenAI's `gpt-5`,
`gpt-5-mini`, `gpt-5-nano`, `gpt-5-pro`, `o3` and `o3-pro`. `TestCheckNotes`
caught it: its `gpt` model (`openai/gpt-5`) had become unpriced.

**Why it matters:** a model with no price is recorded as $0, and a budget
cannot stop it. Providers keep serving retired models for months, so a
refresh that drops them makes costs wrong for exactly the models people
still use. The background `-pricing-refresh` had the same flaw.

**Changed:** `Table.Keep(old)` copies the models a new table lacks from the
old one. `cmd/pricegen` keeps what the `models.json` it replaces priced;
`Catalog.Refresh` keeps what the running table priced (ADR-0042). The
refresh now has 9999 models: 196 of them kept.

**Learned:** an outside catalog describes what is on sale today, not what
is still running. Anything built from it that has to stay correct for
existing traffic should merge new data in, not replace the old.

**Checked:** `make test` (with the refreshed `models.json`, `TestCheckNotes`
passes unchanged), `go test -race ./internal/pricing`, new tests for `Keep`
and for a refresh that must not drop built-in prices.

**Next:** nothing pressing. If `models.json` grows enough to matter, prune
kept prices that no configuration has used in a long time.

## 2026-12-19: the rewrite: four packages, the tailnet, and app names

**Asked:** rewrite the gateway in place as a simpler app that keeps the
client API, the data, the deployment and the admin UI, and add three
things: an `X-App-Name` label, an embedded Tailscale node, and keyless
calls from the owner's own tailnet machines. Keep the ADR, learn and journal
process.

**Done:**
- Thirteen packages (`db/` and twelve under `internal/`) became four: `internal/llm` (wire formats, adapters,
  outbound client), `internal/store` (SQLite), `internal/gateway`
  (everything on the request path and the admin side) and
  `internal/tailnet` (the tsnet node). The old tests were ported into the
  new packages; the playground and its tests were removed.
- `X-App-Name` is cleaned and stored in a new `app` column (migration
  `006-app-and-client.sql`, which also adds `client`). Requests filters by
  app and machine; Overview groups by them.
- `internal/tailnet/node.go` runs a tsnet node (`tiny-ai-gateway`, state in
  `/data/tailscale`, login by `TS_AUTHKEY` or a login link), off unless
  `TINY_AIGW_TAILSCALE=1`, `-tailscale` or the setting turns it on.
  `internal/gateway/tailnet.go` runs keyless calls from the tailnet's own
  machines as the Tailnet caller. Settings > Tailnet shows the node and
  edits the access rules.
- Pausing: five failures in a row pause a deployment (30 s doubling to
  5 min); a 429 or refused key pauses the provider key. The retry budget is
  gone.
- `internal/gateway/upgrade_test.go` opens a database made by the old binary
  (`testdata/v1.db`) and checks that keys, the sealed provider key, limits,
  spend and history survive and that requests work.
- The Docker image creates `/data` owned by the non-root user, so a fresh
  volume is writable.

**Decisions:** ADR-0043 (no retry budget; pause per deployment, cool down
per provider key), ADR-0044 (embedded tailnet node), ADR-0045 (keyless
Tailnet caller: own tailnet only, the public port always needs a key, a
presented key is never replaced), ADR-0046 (`X-App-Name`), ADR-0047 (remove
the playground), ADR-0048 (four packages). ADR-0009, 0013, 0035 and 0037 are
marked as superseded or amended.

**Learned:**
- The first version kept health per provider key only. That paused a
  fallback route that used the same key with another model, exactly when it
  was needed. A model failing is a fact about the deployment; a 429 or a
  refused key is a fact about the key. `TestFallbackToSameKeyAfterPause`
  keeps it that way.
- A fresh Docker volume mounted on `/data` was owned by root, so the
  non-root binary could not create the database. This was true before the
  rewrite too; nobody hit it because the production volume already existed.
- tsnet is most of a Tailscale client: the binary goes from about 18 MB to
  about 32 MB, and the image to about 51 MB.
- WhoIs alone does not say "one of yours": a machine shared in from
  another tailnet answers too. The `Sharer` and `ShareeNode` fields and the
  MagicDNS suffix are what tell them apart.

**Checked:** `go vet ./...`, `go test ./...`, web typecheck and build,
`make build`, `docker build`, an end-to-end run against the mock (chat,
messages, streams, fallback, embeddings, tools, hints, budget, app
grouping, metrics), and the tsnet node starting in the container and
reaching "needs login".

**Not done / open:** a real tailnet login, WhoIs against real machines and
HTTPS certificates were not tested live; the tailnet rules are tested with a
fake WhoIs. The production volume upgrade itself has not run.

**Next:** deploy to Coolify with `/data` on the volume, join the tailnet with
a one-off auth key, and point one tool at `http://tiny-ai-gateway/` with no
key.

## 2026-12-20: built on groot-go

**Asked:** move the gateway onto groot-go, the owner's Go boilerplate, so it
can pull groot-go's updates (`make groot-sync`) and send fixes back
(`make groot-upstream`), without changing what the gateway does.

**Done:**
- `go run ./.groot adopt` (from groot-go 0.1.0) added `kit/`, `.groot/`,
  `groot.mk`, `docs/groot/`, `web/tsconfig.groot.json`, `web/vite.groot.ts`,
  the groot-sync workflow and the newer vendored UI, and wrote
  `.groot/boilerplate-sync.json` with the two overrides excluded.
- The 38 vendored files that differed were unmodified groot 3.3.0 copies;
  they now match groot-go (groot 3.6.0). `web/scripts/sync-groot.sh` is gone.
- `web/vendor/groot/shell/src/store/auth.ts` (the override) gained
  `isAdmin`, `setup` and `loginWithPasskey`, which the newer shell reads.
- The UI moved from Radix to Base UI: `asChild` became `render={...}` in
  `TopNav.tsx`, `Keys.tsx`, `Overview.tsx`, `Providers.tsx`, `Requests.tsx`;
  `onCloseAutoFocus` became `finalFocus`. `web/tsconfig.json` extends
  `tsconfig.groot.json`; `web/vite.config.ts` takes its aliases from
  `grootAliases()` and keeps its own `/admin` proxy.
- `internal/gateway/spa.go` hands the gateway's CSP and "not built" page to
  `kit/spa`. `spa_test.go` now checks the exact CSP, `nosniff` and the 405.
- The Makefile sets `APP` and includes `groot.mk`, which provides `web` and
  `web-dev`; `make help` reads both files.

**Decisions:** ADR-0049 (adopt groot-go; use `kit/spa`; keep the store's own
migrations). ADR-0024 and ADR-0048 are marked amended.

**Learned:**
- `internal/store` may not import `kit/sqlitedb`: once synced, the kit is
  part of this module, and ADR-0048 keeps the store free of it. The two do
  the same work, so the store stays as it is.
- Base UI's `Select.Value` shows the raw value unless the root is given its
  items; groot's `Select` wrapper collects them from the `SelectItem`s, so
  `Choice` still shows "last 24 hours", not `24h`.
- `make help` grepped `$(MAKEFILE_LIST)`; with two files, grep prefixes
  each match with its file name. `grep -h` fixes it.
- `testdata/v1.db` was never committed: `.gitignore`'s `*.db` swallows it,
  so `TestUpgradeFromV1` fails on a fresh clone. Rebuilt with
  `testdata/make-v1-db.sh`, the test passes; the fixture is still not
  committed.

**Not done / open:** `TestUpgradeFromV1` needs its fixture committed (a
`!internal/gateway/testdata/v1.db` line in `.gitignore`, then the file).

**Next:** commit the v1 fixture; run `make groot-check` now and then.

## 2026-12-21: groot-go 0.3.0, kit/ is now groot/

**Asked:** groot-go renamed `kit/` to `groot/`, laid out like groot's npm
workspace (`groot/core/*` is `@groot/core/*`, plus `groot/jobs` and
`groot/ai`); take that release.

**Done:**
- `make groot-sync` to 0.3.0, run twice as groot-go's CHANGELOG says: the
  0.2 sync tool deleted `kit/` but did not know `groot/`; the second run,
  with the new tool, added it.
- `internal/gateway/spa.go` imports `groot/core/spa`. AGENTS.md, DESIGN.md,
  CONTRIBUTING.md, the glossary and chapter 14 name the new paths; ADR-0048
  and ADR-0049 have a dated note.

**Learned:** a sync runs the project's copy of the tool, so a release that
moves synced paths needs the target's lists; from 0.3.0 the tool reads them
from groot-go at both commits.


## 2026-12-24: Official Pi Roam plugin (ADR-0050)

**Asked:** Figure out why connecting `tiny-ai-gateway` in Pi Roam showed
"No models available", then build an official Pi Roam plugin to fix it.

**Done:**
- Investigated `earendil-works/pi/apps/roam`: Pi Roam's built-in Compatible
  endpoint (`pi.providers.compatible`) hardcodes `getModels: () => []` and
  never calls `GET /v1/models`; it also requires typing an API key, which
  conflicts with keyless tailnet access (ADR-0045).
- Built `integrations/pi-roam/` (`ashiknesin.tiny-ai-gateway`), implementing
  `pi.providers.model-provider` across server (`server.ts`, `store.ts`,
  `flow.ts`, `discover.ts`), worker (`worker.ts`), and web (`web.tsx`,
  `make.tsx`, `settings.tsx`) facets, reusing the gateway model-mapping logic
  in `gateway.ts` and auto-discovering `tiny-ai-gateway` on the Tailnet, env,
  and localhost.
- Added the same Tailnet/localhost auto-discovery (`integrations/pi/discover.ts`)
  and keyless `/login` support to the `pi` CLI extension (`integrations/pi/index.ts`).
- Updated `internal/gateway/call.go` (`authenticate`), `internal/gateway/tailnet.go`,
  `internal/tailnet/node.go`, and `tailnet_test.go` (ADR-0051, amending ADR-0045):
  on the tailnet listener with keyless access on, a blank or invalid API key is
  ignored and falls back to the `Tailnet` caller, and shared-in tailnet machines
  are admitted as long as `WhoIs` identifies them and they pass the allow/deny
  lists (while a valid `tgw_...` key still runs as that key, and the public
  listener still always requires a valid key).
- Added `"chord": { "plugins": ["integrations/pi-roam"] }` to the root
  `package.json` so `pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway`
  works from the repository URL.
- Added a Pi Roam entry on the admin Connect page (`web/src/lib/agents.ts`),
  wrote `docs/adr/0050-pi-roam-plugin.md`, and updated `learn/15-coding-agents.md`,
  `docs/DESIGN.md`, and `README.md`.

**Decisions:** ADR-0050 — ship a native Pi Roam plugin in `integrations/pi-roam/`
rather than documenting manual `models.json` entries, so models auto-discover
from `GET /v1/models` and both virtual-key and keyless tailnet auth work.

**Learned:**
- In Pi Roam's `saveSignInCredential`, sign-ins started from a Make form (or
  an unbound `SignInForm`) use `binding: "unbound"`, not `"thing"`.
- On a `ModelProvider` thing, `authorize` is gated to the agent `use` tick
  (not people), and `CheckSchedule.run` rejects when its object ends so its
  background promise should catch shutdown errors cleanly.

- Renamed the admin route prefix from `/admin/` to `/backstage/` across Go
  routing, reserved provider names, Vite `base`, React Router `basename`, API
  clients, tests, and docs (ADR-0052, amending ADR-0026).

**Next:** Run `pi-roam plugin install ./integrations/pi-roam` (or from git
once pushed) and connect `tiny-ai-gateway.tail8073d.ts.net` with Keyless
(Tailnet) or a virtual key.


## 2026-12-26: Antigravity workers (ADR-0054)

**Asked:** Build a first-class, non-spoofing Antigravity bridge: a worker
binary that talks to the official CLI over ACP and dials out to the gateway,
plus gateway support for worker-backed models.

**Done:**
- Added `internal/worker` (ACP JSON-RPC client over stdio and the reconnecting
  worker runner) and `cmd/tiny-ai-worker` with flags and `TINY_AIGW_WORKER_*`
  env. The worker spawns `agy acp --stdio`, probes models/modes/tier, registers
  over HTTPS with a worker token, holds an SSE control stream, heartbeats, and
  uploads each job's events as streaming NDJSON. Cancellation sends ACP
  `session/cancel`; jobs timeout and the worker reconnects with backoff.
- Safe defaults: plan mode, tool permissions cancelled unless `-allow-tools`,
  only `fs.readTextFile` advertised and confined to `-workspace` (1 MiB cap),
  bounded concurrency and timeouts.
- Gateway: migration `007-worker-tokens.sql` and `worker_tokens` store; hashed,
  revocable `tgww_...` tokens scoped to `/backstage/workers/...`; in-memory
  worker registry; protocol endpoints (`register`, SSE `control`, `heartbeat`,
  NDJSON `jobs/{id}/events`); `workerTransport` RoundTripper with a first-event
  barrier so retries/fallbacks work before the first byte; provider kind
  `agent_worker` (no URL or key) with `PricePlan` (`plan`, cost 0); admin API
  and CLI (`workers create|list|revoke`); admin Providers page card and worker
  provider form; model suggestions from online workers.
- Tests: fake ACP server and fake gateway for the worker; token/registry/stale
  sweep/transport/full-flow provider tests for the gateway. No real `agy` or
  quota is needed.
- Docs: ADR-0054, later notes on ADR-0027 and ADR-0048, this chapter and
  journal entry, glossary terms, `docs/DESIGN.md` and README updates.

**Decisions:** ADR-0054 — auth belongs to `agy login`; the worker dials out
over the existing HTTPS listener with a dedicated hashed token; protocol v1
uses SSE downlink + NDJSON upload with stdlib only; the worker is an
`http.RoundTripper` and an `agent_worker` provider kind; cost is `plan` (zero
dollars) with token counts still recorded.

**Learned:** ACP is newline-delimited JSON-RPC over stdio; `initialize`
advertises capabilities (including `systemPrompt.append` and `turnUsage`
metadata), `session/new` lists models/modes/config options, and
`session/set_config_option` selects model, `thought_level` and mode. The
`_meta.antigravity.systemPrompt` object must contain `append`. One ACP session
is one prompt, so multi-turn history is flattened into a transcript.

**Next:** Try the worker on a machine with `agy login` against the gateway
(create a token on Providers or with `tiny-ai-gateway workers create`), watch
the Providers page show it online, and note any proxy buffering of SSE; a
WebSocket transport remains the documented fallback behind an ADR.

## 2026-12-26: Worker defaults to ACP default mode

**Asked:** Run the worker in ACP `default` mode, not `plan` mode, and make
sure the repo docs say so.

**Done:**
- Changed `worker.DefaultConfig()` and the `tiny-ai-worker -mode` flag to
  default to `default`; updated the unit test to pin that default.
- Updated README, `docs/operations.md`, `docs/DESIGN.md`,
  `learn/16-agent-workers.md` and ADR-0054 (with a dated later note) to
  explain the difference: `default` returns normal answers, while `plan`
  returns an `implementation_plan.md` artifact.
- Documented the tailnet keyless step: add `<provider>/*` (for example
  `antigravity/*`) under **Settings → Tailnet → Models**, because keyless
  calls run as the Tailnet caller.

**Learned:** `agy`'s `plan` mode is a full planning agent behavior, not a
read-only chat mode. A plain prompt like "Reply with exactly: hello" produces
a plan file under `~/.gemini/antigravity-cli/brain/` and a link back to the
client. Tool permissions being cancelled does not change that; only switching
ACP mode to `default` does.

**Next:** Consider per-request mode selection if callers need both chat and
planning behavior from one worker; today mode and workspace are per-worker.
