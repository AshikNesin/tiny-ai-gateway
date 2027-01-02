# Architecture decision records

An ADR (architecture decision record) is one short file per decision. It says
what the situation was, what was chosen, what was rejected, and what would
make the decision worth revisiting. Reading the ADRs in order tells you why
the code looks the way it does.

Rules:

- One decision per file, numbered in the order decided. Copy `template.md`.
- An accepted ADR is not edited to change its meaning. To change a decision,
  write a new ADR and mark the old one `Superseded by NNNN`.
- If you cannot write the "alternatives" section, the decision is not
  understood yet.

| # | Decision | Status |
| --- | --- | --- |
| [0001](0001-record-architecture-decisions.md) | Record architecture decisions as ADRs | Accepted |
| [0002](0002-go-and-net-http.md) | Go with standard-library `net/http` | Accepted |
| [0003](0003-single-binary-sqlite.md) | One binary with SQLite; no Redis or Postgres | Accepted |
| [0004](0004-canonical-schema.md) | OpenAI Chat Completions is the canonical schema | Accepted |
| [0005](0005-passthrough-first.md) | Passthrough first, translation second | Accepted |
| [0006](0006-config-and-snapshot.md) | YAML for topology, SQLite for runtime state, one immutable snapshot | Accepted; decision 1 superseded by 0021 |
| [0007](0007-virtual-keys.md) | Virtual keys are prefixed, random and stored as SHA-256 | Accepted |
| [0008](0008-streaming-loop-and-sse-parser.md) | Hand-written SSE parser and a single-loop stream | Accepted |
| [0009](0009-retries-and-breakers.md) | Retries only before the commit point; breakers per deployment | Accepted; decision 4 superseded and 5 amended by 0043 |
| [0010](0010-rate-limiting.md) | In-memory GCRA with reserve-then-settle | Accepted |
| [0011](0011-non-blocking-observability.md) | Logging and usage never block a request | Accepted |
| [0012](0012-v1-scope-cuts.md) | Scope cuts for v1 | Accepted |
| [0013](0013-dependency-policy.md) | Standard library first; three allowed dependencies | Accepted (amended by 0044) |
| [0014](0014-two-listeners.md) | Separate data and admin listeners | Superseded by 0026 |
| [0015](0015-learn-and-adrs-are-part-of-done.md) | A `learn/` chapter and ADRs are part of every milestone | Accepted |
| [0016](0016-hand-written-sql.md) | Hand-written SQL instead of sqlc | Accepted |
| [0017](0017-vanilla-admin-page.md) | A single-file admin page in plain JavaScript | Superseded by 0024 |
| [0018](0018-simple-to-point-at.md) | Provider keys from the environment, provider in the URL or the model name | Accepted |
| [0019](0019-anthropic-format-endpoint.md) | Serve the unified API in Anthropic's format too, forwarding when the provider is Anthropic | Accepted |
| [0020](0020-website.md) | A static project website in `website/`, with simulated demos | Accepted |
| [0021](0021-config-in-sqlite.md) | Providers, models and routes live in SQLite and are edited on the admin page | Accepted |
| [0022](0022-provider-keys-at-rest.md) | Provider keys: environment references, or pasted and stored encrypted | Accepted |
| [0023](0023-errors-that-name-the-fix.md) | A provider refusing the gateway's key is a 502, and errors name the fix | Accepted |
| [0024](0024-react-admin-ui.md) | The admin UI is a React app built like release-hub's, embedded in the binary | Accepted (amended by 0049) |
| [0025](0025-master-key-required.md) | The gateway does not start without `TINY_AIGW_SECRET_KEY` | Accepted (amends 0022) |
| [0026](0026-one-port-admin-under-prefix.md) | One port; the admin side lives under `/admin/` | Accepted (supersedes 0014; amended by 0052) |
| [0027](0027-prices-from-models-dev.md) | Price a request from the provider's reported cost, then config, then models.dev | Accepted (amended by 0054) |
| [0028](0028-opt-in-body-storage.md) | Store request and response bodies only for keys that opt in | Accepted (amended by 0032) |
| [0029](0029-connect-page.md) | A Connect page with per-agent setup steps, built in the browser | Accepted (amended by 0030) |
| [0030](0030-connect-placeholder-and-logos.md) | Connect asks for nothing: a key placeholder, a real model, official logos | Accepted (amends 0029) |
| [0031](0031-requests-log-explorer.md) | The Requests page is a log explorer: a time window on the server, a query language in the browser | Accepted (amended by 0033) |
| [0032](0032-store-whole-bodies.md) | Store bodies whole: the request always, the response up to 32 MiB | Accepted (amends 0028) |
| [0033](0033-request-detail-slide-over.md) | A request opens in a panel that slides in from the right | Accepted (amends 0031) |
| [0034](0034-compress-stored-bodies.md) | Compress stored bodies with gzip, on the writer | Accepted |
| [0035](0035-playground.md) | A playground on the admin page, running as its own identity | Superseded by 0047 |
| [0036](0036-top-bar-and-settings.md) | A top bar with two pages; everything else under Settings | Accepted |
| [0037](0037-one-way-in-to-shared-rules.md) | Shared rules live in the package that owns them, not in main or the HTTP layer | Accepted (amended by 0048) |
| [0038](0038-edit-keys-in-place.md) | A key's settings can be edited in place; its allowlist is checked against the providers | Accepted |
| [0039](0039-pick-models-from-the-provider.md) | New models are picked from the provider's own list | Accepted |
| [0040](0040-check-provider-keys-by-listing-models.md) | A provider's key is checked by listing its models; key allowlists are picked | Accepted |
| [0041](0041-pi-extension.md) | A pi extension in this repository, fed by facts on GET /v1/models | Accepted |
| [0042](0042-keep-retired-model-prices.md) | A price refresh never drops a model: retired models keep their last price | Accepted |

0006 and 0012 were "Proposed" until the owner accepted the recommended
answers to the PRD's open questions on 2026-12-06.
| [0043](0043-no-retry-budget.md) | No retry budget; a deployment pauses after five failures in a row | Accepted (supersedes decision 4 of 0009, amends 5) |
| [0044](0044-embedded-tailnet-node.md) | Join the tailnet with an embedded tsnet node | Accepted (amends 0013) |
| [0045](0045-keyless-tailnet-caller.md) | The tailnet's own machines may call without a key, as the caller "Tailnet" | Accepted (amended by 0051) |
| [0046](0046-app-name-header.md) | Clients may name themselves with X-App-Name | Accepted |
| [0047](0047-remove-the-playground.md) | Remove the playground | Accepted (supersedes 0035) |
| [0048](0048-four-packages.md) | Four packages: llm, store, gateway, tailnet | Accepted (amends 0037; amended by 0049 and 0054) |
| [0049](0049-adopt-groot-go.md) | Take the groot UI and the SPA handler from groot-go, kept in step by its sync tool | Accepted (amends 0024 and 0048) |
| [0050](0050-pi-roam-plugin.md) | A Pi Roam plugin in this repository implementing `pi.providers.model-provider` | Accepted |
| [0051](0051-tailnet-keyless-fallback.md) | Ignore blank or invalid API keys on the keyless tailnet listener | Accepted (amends 0045) |
| [0052](0052-backstage-admin-prefix.md) | Rename the admin route prefix from `/admin/` to `/backstage/` | Accepted (amends 0026) |
| [0053](0053-tailscale-exit-node.md) | Route outbound upstream traffic through a Tailscale exit node with automatic direct fallback | Accepted |
| [0054](0054-agent-worker-bridge.md) | Antigravity workers: an outbound worker binary speaks ACP to the CLI and the gateway proxies worker models with `plan` pricing | Accepted (amends 0027 and 0048) |
| [0055](0055-messages-models-on-openai-provider.md) | An OpenAI-compatible provider can name models it serves in Anthropic's format (`quirks.messages_models`) | Accepted |
| [0056](0056-translate-for-the-model-not-only-the-format.md) | A translated request leaves out what the named model rejects (sampling, thinking budgets, forced tools, `max_tokens`) | Accepted |
| [0057](0057-price-unknown-provider-by-model-maker.md) | A provider the price catalog does not know is priced by the model's maker; `count_tokens` goes by the model's format | Accepted (amends 0027 and 0055) |
| [0058](0058-quickfix-feedback-widget.md) | The admin page loads the Quickfix feedback widget from rocket.ashiknesin.com | Accepted |
