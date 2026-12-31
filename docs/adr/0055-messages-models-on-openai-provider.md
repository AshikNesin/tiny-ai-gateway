# 0055. An OpenAI-compatible provider can name models it serves in Anthropic's format

- Status: Accepted
- Date: 2026-12-31
- Learn: [04 Translation](../../learn/04-translation.md#one-provider-two-formats)

## Context

A provider has one kind, and the kind picks the adapter (ADR-0004): every
model of an `openai_compatible` provider is called on `/chat/completions`.

Some hosted gateways are one service with two front doors. exe.dev's LLM
gateway is the case that showed it: one base URL and one key, with its GPT,
Fireworks and xAI models on `/v1/chat/completions` and its Claude models
only on `/v1/messages`. Configured as `exe-dev`, kind `openai_compatible`:

- `/exe-dev/v1/messages` (passthrough) worked, since passthrough forwards
  whatever path the client names;
- `exe-dev/claude-sonnet-5-6` on `/v1/messages` and `/v1/chat/completions`
  failed with a bare 400 "Bad Request". The gateway sent it to
  `/chat/completions`, where the upstream answered in plain text that the
  model is not in that endpoint's list, and the gateway only read JSON
  error bodies, so the reason was lost;
- `GET /v1/models` listed no `exe-dev/claude-*` name, because the
  provider's own model list is its OpenAI-format one.

## Decision

A provider quirk, `quirks.messages_models`, lists the models an
`openai_compatible` provider serves in Anthropic's format. An entry is an
upstream model name or a prefix ending in `*`:

```yaml
providers:
  - name: exe-dev
    kind: openai_compatible
    base_url: https://llm.example/v1
    quirks: {messages_models: [claude-sonnet-5-6, "claude-*"]}
```

For a model that matches (`Provider.kindFor`, `Model.kind` in
`internal/gateway/snapshot.go`):

- the Anthropic adapter builds the request and reads the answer, so
  `/v1/messages` forwards the client's body untouched (a PDF `document`
  block, prompt caching, thinking) and `/v1/chat/completions` translates;
- the URL is the provider's base URL without a trailing `/v1`, plus
  `/v1/messages`;
- the credential header stays the provider's own (`Authorization: Bearer`),
  not `x-api-key`: it is the same service, and it is exactly what the
  working passthrough request sends;
- `GET /v1/models` lists the entries that are names as
  `provider/name` with `format: anthropic`. A prefix routes but lists
  nothing, since the gateway cannot know which names exist behind it.

Separately, an upstream error body that is plain text and not JSON is now
passed to the client as the message (`plainText` in
`internal/llm/provider.go`), for every adapter. HTML pages and JSON without
a message still fall back to the status text.

## Alternatives considered

- **A second provider** (`exe-dev-claude`, kind `anthropic`, same host).
  No code, but the names become `exe-dev-claude/...` instead of
  `exe-dev/...`, the key is stored and rotated twice, health and cooldowns
  split in two for one upstream key, and the Anthropic adapter would send
  `x-api-key`, which this upstream is not known to accept.
- **Guess from the name** (any `claude-*` on an OpenAI-compatible provider
  goes to `/v1/messages`). Wrong for OpenRouter, LiteLLM and most proxies,
  which serve Claude on `/chat/completions`. The gateway never sends a
  request somewhere nobody named (ADR-0018).
- **Retry on the other endpoint after a 400.** Doubles latency on real
  errors and depends on recognising one provider's error text.
- **A `format` field on each configured model.** Precise, but every model
  must be configured by hand, and `provider/model` names (the way most
  callers reach a model) would still fail.
- **Read the provider's own catalogue** (exe.dev publishes `models.json`).
  One provider's private format, fetched on the listing path: code for one
  upstream. The quirk works for any provider shaped this way.

## Consequences

- One provider entry, one key and one health record cover both formats;
  existing names and passthrough are unchanged, and a provider without the
  quirk behaves exactly as before.
- A model's wire format is no longer always its provider's kind. Code that
  needs the format must ask the model (`m.kind()`), not `m.Provider.Kind`.
  Embeddings, passthrough and `count_tokens` still go by the provider's
  kind: `count_tokens` for such a model is estimated, not forwarded.
  (Changed by ADR-0057: `count_tokens` is forwarded for such a model.)
- To list a model in `GET /v1/models` the owner writes its name; a new
  upstream Claude model works at once under a prefix but is not listed
  until named.
- Passing plain-text upstream errors through shows clients one more kind of
  provider text. It is capped at 500 bytes like every other message.

## Revisit when

A second provider needs a different mix (Gemini-format models on an
OpenAI-compatible host, or a separate base URL or key per format): then a
per-format endpoint list on the provider is the better shape.
