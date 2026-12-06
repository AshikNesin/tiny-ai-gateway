# 04. Translation: passthrough, unified mode and the canonical schema

*Status: built (`internal/server/passthrough.go`, `internal/provider`, `internal/edge`).*

## The problem

Clients speak one dialect. Providers speak several (chapter 02). The gateway
must connect any client to any provider without becoming a tangle of special
cases, and it must carry real traffic long before every translation exists.

## The idea

### Mode 1: passthrough

The simplest thing a gateway can do with a request is not understand it.

In passthrough, the client speaks a provider's own API to a path that names
the provider: `/anthropic/v1/messages` goes to Anthropic. The gateway:

1. reads two fields from the body, `model` and `stream`;
2. checks the virtual key and whether that key may use that model;
3. replaces the client's auth header with the real provider key;
4. forwards everything else untouched, in both directions;
5. watches the response for the usage numbers.

Because nothing is translated, nothing can be translated wrongly, and a
feature the provider shipped yesterday works today. This is why passthrough is
built first ([ADR-0005](../docs/adr/0005-passthrough-first.md)): at the end of
M2 the gateway can carry all real traffic.

What passthrough cannot do: send the request to a *different* provider. The
bytes are in one provider's dialect.

### Mode 2: unified

In unified mode the client always speaks OpenAI Chat Completions to
`/v1/chat/completions`, and the gateway translates to whichever provider the
model lives on.

### Why a canonical schema

Suppose there are 2 client formats and 4 provider formats.

- Translating each pair directly needs 2 x 4 = **8** translators. Add a
  provider: 2 more. Add a client format: 4 more.
- With one internal shape in the middle, each client format converts to it and
  each provider converts from it: 2 + 4 = **6**. Add a provider: 1 more.

```
client formats        canonical         provider formats
  OpenAI   ──decode──▶           ──adapter──▶ OpenAI-compatible
                      ChatRequest ──adapter──▶ Anthropic
  (later)  ──decode──▶           ──adapter──▶ Gemini
```

That internal shape is the **canonical schema**. Ours follows OpenAI Chat
Completions, because most clients and most providers already speak it, so the
most common conversions are nearly free.

"Follows" does not mean "is the raw JSON". The canonical types are Go structs,
and they hold a little more than OpenAI can express, so that nothing is lost
when the source and target are both, say, Anthropic-shaped.

### The adapter

An **adapter** is one package that knows one provider. It answers five
questions:

| Method | Question |
| --- | --- |
| `Capabilities` | What can this model do (tools, images, reasoning)? |
| `BuildRequest` | Given a canonical request, what HTTP request do I send? |
| `ParseResponse` | Given the provider's full reply, what is it in canonical form? |
| `NewStreamDecoder` | Given a streaming reply, give me canonical events one at a time. |
| `ParseError` | Given an error reply, what kind of failure is it, and is it retryable? |

The streaming path has two halves that never meet directly:

```
provider bytes ─▶ StreamDecoder ─▶ StreamEvent ─▶ edge encoder ─▶ client bytes
                  (per provider)   (canonical)    (per client format)
```

`StreamEvent` is small: a text delta, a tool-call fragment, usage, a finish
reason, or an error. The decoder for Anthropic and the decoder for Gemini both
produce it; the OpenAI edge encoder consumes it without knowing which provider
it came from.

### Borrowed bytes

A stream has thousands of events. If each one allocated a new string for its
text, the garbage collector would be busy for nothing. Instead
`StreamEvent.Text` is a slice that points *into the decoder's own buffer*. It
is valid only until the next call to `Next()`. The encoder writes it out
immediately, so that is long enough. This is called a **borrowed** slice, and
it is the main allocation saving on the streaming path.

### When the provider cannot do it

The client asks for something the chosen model lacks. Three policies, chosen
per capability:

| Kind | Policy |
| --- | --- |
| Hard capability (images, tools) | Skip that model. If no candidate is left, 400 with a clear message. |
| Soft capability with a known emulation | Emulate if configured, and say so in a response header. |
| Harmless parameter | Drop it, and list it in a response header. |

The rule behind all three: **never silently change what was asked.**

## A worked example

Client sends OpenAI-shaped JSON with a system message, to route `smart`, which
resolves to an Anthropic model. `BuildRequest` does this:

1. Pull `role: system` messages out of the list into the top-level `system`.
2. Merge consecutive same-role messages (chapter 02).
3. Turn `role: tool` messages into `tool_result` blocks inside a user message.
4. Unquote each tool call's `arguments` string into an `input` object.
5. Supply `max_tokens` if the client gave none.
6. Set `x-api-key` and `anthropic-version`.

The response comes back as Anthropic events; the decoder emits canonical
events; the edge writes OpenAI chunks. The client never learns that Anthropic
was involved, except from the `x-gateway-provider` header.

## In this codebase

- Passthrough: `internal/server/passthrough.go`. `peek` reads two fields,
  `forwardHeaders` is the allowlist, `copyResponse` streams bytes through
  unchanged while `provider.UsageTap` reads usage from the same bytes.
- Unified: `internal/edge/request.go` (OpenAI JSON to `schema.ChatRequest`),
  `internal/provider/*.go` (canonical to each wire format and back),
  `internal/edge/response.go` (canonical events to OpenAI chunks).
- For OpenAI-compatible upstreams the body is forwarded with only `model`
  and `stream_options` changed, so unknown fields keep working.
- Parameters a provider cannot honour are listed in the
  `X-Gateway-Dropped-Params` response header, never silently lost.
- Decisions: [ADR-0004](../docs/adr/0004-canonical-schema.md),
  [ADR-0005](../docs/adr/0005-passthrough-first.md),
  [ADR-0018](../docs/adr/0018-simple-to-point-at.md).

## Try it

Point Claude Code at the gateway and use it normally:

```bash
export ANTHROPIC_BASE_URL=http://localhost:8080/anthropic
export ANTHROPIC_API_KEY=tgw_...        # a virtual key, not your Anthropic key
claude
```

Read the gateway's request log: every call is there with tokens and cost, and
features the gateway has no code for still work, because passthrough does not
translate.

Then try unified mode with a translated provider and look at the headers:

```bash
curl -si localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINYGW_KEY" \
  -d '{"model":"anthropic/claude-haiku-4-5","seed":1,"messages":[{"role":"user","content":"hi"}]}' | head -20
```

`X-Gateway-Dropped-Params: seed` tells you Anthropic has no `seed`.

## Check yourself

1. In passthrough, which parts of the request does the gateway read, and which
   does it change?
2. With 3 client formats and 5 providers, how many translators are needed
   without a canonical schema? With one?
3. Why can passthrough not fall back from Anthropic to OpenAI?
4. What does "borrowed" mean for `StreamEvent.Text`, and what bug appears if
   someone stores that slice for later?
5. A client sends `logit_bias` to a model that ignores it. What should the
   gateway do, and how does the client find out?

## Go deeper

Research document, section 7.
