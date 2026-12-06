# 0018. Simple to point at: provider keys from the environment, provider in the URL or the model name

- Status: Accepted
- Date: 2026-12-06
- Learn: [05 Config and snapshots](../../learn/05-config-and-snapshots.md),
  [04 Translation](../../learn/04-translation.md)

## Context

The owner asked for the gateway to be as simple to use as a hosted gateway
such as Cloudflare AI Gateway: change the base URL and keep working. They
also asked not to copy that product and not to over-engineer it.

The first build required a YAML file listing every provider and every model
before anything worked, and passthrough to a named provider used an extra
`/p/{provider}/` prefix.

## Decision

Three small changes:

1. **A built-in catalog of four providers** (`internal/config/catalog.go`):
   OpenAI, Anthropic, Gemini and OpenRouter. A provider is enabled when its
   key variable is set (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`,
   `GEMINI_API_KEY` or `GOOGLE_API_KEY`, `OPENROUTER_API_KEY`). The YAML file
   becomes optional; `- name: anthropic` in it is a complete entry.
   `auto_providers: false` turns this off.
2. **The provider is the first path segment** for passthrough:
   `/anthropic/v1/messages`, `/openai/v1/chat/completions`,
   `/openrouter/v1/...`, or any configured provider's name. This replaces
   `/p/{provider}/` from ADR-0005.
3. **`provider/model` names in the unified API**: `"anthropic/claude-sonnet-4-5"`
   reaches that model without a `models:` entry. Key allowlists accept
   `anthropic/*`. A configured model with the same upstream name lends its
   price and capabilities.

Virtual keys stay required. That keeps the public port safe; it plays the
part of Cloudflare's "authenticated gateway".

## Alternatives considered

- **Copy more of the hosted product**: a catalog of a dozen providers,
  callers sending their own provider keys, a response cache. Each is more
  code to understand and the owner uses four providers. Rejected on the
  owner's instruction.
- **Keep everything in YAML.** Explicit, but the first-run experience is a
  file to write before any request works.
- **Keep `/p/{provider}/`.** One more thing to remember for no gain:
  `/v1/...` and `/health` are the only top-level paths the gateway owns, and
  they are reserved names.

## Consequences

- Setup is: set a key variable, start the binary, create a virtual key.
- Models reached only by `provider/model` have no price, so their cost is
  recorded as 0 until a `models:` entry gives one. Usage is still counted.
- Provider names `v1` and `health` are refused.
- A provider is enabled by the environment, so `tiny-ai-gateway check` and
  the startup log list which providers are active.

## Revisit when

A fifth provider is used often enough to deserve a catalog entry, or prices
for `provider/model` names are wanted without config (a built-in price table
would need regular updates).
