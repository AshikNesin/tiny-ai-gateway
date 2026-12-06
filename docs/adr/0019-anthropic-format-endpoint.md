# 0019. Serve the unified API in Anthropic's format too, forwarding when the provider is Anthropic

- Status: Accepted
- Date: 2026-12-06
- Learn: [04-translation.md](../../learn/04-translation.md)

## Context

The unified API (ADR-0004) speaks one client format: OpenAI Chat
Completions. Claude Code and the Anthropic SDKs speak Anthropic Messages,
so until now they could only use passthrough (`/anthropic/...`), which
reaches Anthropic models and nothing else. The owner asked for Claude Code to
reach any provider with a `provider/model` name. ADR-0012 had cut this from
v1; this ADR brings it back.

Claude Code is also the gateway's heaviest user. Its requests use features
that only Anthropic understands: prompt caching (`cache_control`), signed
thinking blocks, `anthropic-beta` headers, server tools. When the model
behind the route is an Anthropic model, losing any of these costs money or
breaks requests.

## Decision

Add `POST /v1/messages` on the data port: Anthropic Messages in, Anthropic
Messages out, any provider behind it. It takes the same model names as
`/v1/chat/completions` (routes, models, `provider/model`), plus one rule: a
bare name with no `/` that is not a route or model means
`anthropic/<name>`, so Claude Code's own model names work with no setting.

How a request reaches the provider depends on the provider's format:

- **Same format (Anthropic):** the client's body is forwarded as it is, with
  only `model` changed, along with the client's `anthropic-beta` header. The
  answer and every stream event come back unchanged. The gateway still
  decodes the events, but only to count tokens and see the end of the
  stream. This is the same trick the OpenAI route already uses for OpenAI
  upstreams.
- **Different format (OpenAI-compatible, Gemini):** the body is parsed into
  the canonical schema, the adapter translates it as before, and a new edge
  encoder writes the answer back as Messages events.

The canonical schema gains `Format` (which format the client speaks), `Beta`
and, on raw stream events, the SSE event `Name`. Adapters set `Raw` on every
complete response; the server forwards it only when the provider's format
equals the client's.

When translating, these are left out: reasoning text (a thinking block
without Anthropic's signature would be rejected if the client sent it back
to an Anthropic model), thinking settings, server tools, document blocks,
`metadata` and other Anthropic-only fields. All of them are listed in
`X-Gateway-Dropped-Params`.

## Alternatives considered

- **Keep passthrough only.** Simplest, but Claude Code then cannot use any
  model that is not Anthropic's, which is what was asked.
- **Always translate, Anthropic included.** One code path, but the
  round trip through the canonical schema drops cache control, thinking
  signatures and beta features. Claude Code would get slower, dearer and in
  places broken against the very provider it was built for.
- **A separate URL per direction** (`/anthropic-compat/{provider}/...`). More
  to explain; `provider/model` in the body already says where to go, and
  `/v1/messages` is the path Anthropic clients already call.
- **Translate reasoning into thinking blocks.** Shows the reasoning, but the
  blocks carry no valid signature. A conversation that later moves to an
  Anthropic model would fail. Dropping them is the safe default.
- **Serve `/v1/messages/count_tokens`.** Only Anthropic can count Anthropic
  tokens exactly; for other providers it would be an estimate pretending to
  be exact. Not served; clients that call it get a 404 and carry on.

## Consequences

- Claude Code can use any configured provider: set `ANTHROPIC_BASE_URL` to
  the gateway and `--model openai/<model>`. Verified with Claude Code and the
  official Anthropic Python SDK against the mock.
- Anthropic models on this route behave exactly as on passthrough, but get
  routes, fallbacks and the retry loop.
- The OpenAI adapter gained a translating mode (building a body, decoding
  every chunk), so it is no longer a pure forwarder.
- Two client formats means two encoders to keep correct. The server tests
  check the event order an Anthropic SDK relies on.
- Claude Code warns that it does not know a `provider/model` name and assumes
  a large context window. That is Claude Code's setting, not the gateway's.

## Revisit when

A third client format is wanted (Gemini's, or OpenAI Responses), or Claude
Code starts depending on an endpoint other than `/v1/messages`.
