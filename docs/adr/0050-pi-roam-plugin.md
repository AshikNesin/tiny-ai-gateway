# 0050. A Pi Roam plugin in this repository

- Status: Accepted
- Date: 2026-12-24
- Learn: [15-coding-agents.md](../../learn/15-coding-agents.md)

## Context

When connecting `tiny-ai-gateway` to Pi Roam via its built-in **Compatible
endpoint** (`pi.providers.compatible`), Pi Roam connects and then displays
"No models available".

By design, Pi Roam's Compatible endpoint never calls `GET /v1/models`
(`compatibleProvider` returns `getModels: () => []`); its models must be
typed one by one in Settings or declared in `models.json`. It also requires
typing an API key, which conflicts with the gateway's keyless tailnet
listener (ADR-0045): any presented key is validated as a virtual key and
never falls back to keyless access.

The gateway already exposes every model fact Pi needs on `GET /v1/models`
(ADR-0041) and ships a `pi` CLI extension in `integrations/pi/`.

## Decision

1. **Ship a native Pi Roam plugin in `integrations/pi-roam/`** (`ashiknesin.tiny-ai-gateway`)
   implementing Pi Roam's `pi.providers.model-provider` interface across its
   three facets:
   - `server.ts` / `store.ts` / `flow.ts`: stores the gateway URL and cached
     catalog in Chord SQLite, stores the credential in Pi Roam `Secrets`,
     fetches `GET /v1/models` eagerly on connect (so the Connected screen
     shows models immediately) and refreshes every 4 hours or on demand, and
     publishes model definitions to `ModelDefinitions`.
   - `worker.ts`: registers `ModelProviderCode` so Anthropic-format models
     stream through `/v1/messages` (preserving prompt caching and signed
     thinking blocks) and all other models stream through
     `/v1/chat/completions` with `include_reasoning: true`.
   - `web.tsx` / `make.tsx` / `settings.tsx`: provides the Make form (auto-discovers
     reachable `tiny-ai-gateway` nodes on the Tailnet via `tailscale status --json`
     and MagicDNS, env vars, and `127.0.0.1:8080`, prefills the URL, and reports
     whether keyless access is ready) and Settings view (models list, refresh,
     editable URL, sign in again, prompt cache settings).

2. **Point the root `package.json` at both integrations.** Adding
   `"chord": { "plugins": ["integrations/pi-roam"] }` beside `"pi"` lets
   both `pi install git:github.com/AshikNesin/tiny-ai-gateway` and
   `pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway` work
   from the same repository URL.

3. **Support both Virtual key and Keyless (Tailnet) auth** in the plugin's
   `CredentialFlow`. Keyless mode sends no `Authorization` header on
   `GET /v1/models` and passes a placeholder key with `null` auth headers on
   inference requests, matching `integrations/pi/` (ADR-0045).

## Alternatives considered

- **Document manual model entry or a `models.json` generator.** No plugin to
  maintain, but the list goes stale whenever providers or routes change on
  the gateway, and Compatible endpoint still cannot use keyless tailnet
  access without a real virtual key.
- **Patch Pi Roam's built-in Compatible endpoint upstream.** Would help
  generic OpenAI-compatible servers, but wouldn't read `tiny-ai-gateway`'s
  enriched `/v1/models` facts (`format`, `upstream`, `pricing`, limits),
  route Anthropic models to `/v1/messages`, or support keyless tailnet auth.
- **Publish in a separate repository.** Splits the gateway's `/v1/models`
  contract from the client that consumes it; keeping it in `integrations/pi-roam/`
  beside `integrations/pi/` keeps both in lockstep.

## Consequences

- Connecting `tiny-ai-gateway` in Pi Roam immediately lists all models the
  virtual key or tailnet caller may use, with accurate context windows,
  thinking levels, image support, and pricing.
- The plugin targets `@earendil-works/pi-roam` `^1.10.0` (peer dependency)
  and is verified by `tsc`, Biome, `pi-roam plugin check`, and a real
  `testServer` integration suite.

## Revisit when

- Pi Roam's `pi.providers.model-provider` contract bumps to v3.
- The gateway adds OpenAI Responses API support (worker routing can then use
  `openAIResponsesApi` for OpenAI models).
