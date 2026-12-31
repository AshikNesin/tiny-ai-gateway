# 04. Translation: passthrough, unified mode and the canonical schema

*Status: built (`internal/gateway/passthrough.go`, `internal/llm`, `internal/llm`).*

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
bytes are in one provider's dialect. Nor does the gateway pick one: `/openai/...`
reaches the provider named `openai`, or the one `passthrough: {openai: ...}`
names, and nothing else. If `openai` is off, the answer says why rather than
sending the prompt to whichever OpenAI-compatible provider happens to be on.

### Mode 2: unified

In unified mode the client speaks one of two formats, OpenAI Chat
Completions to `/v1/chat/completions` or Anthropic Messages to
`/v1/messages`, and the gateway translates to whichever provider the model
lives on. The second format is explained in its own section below.

### Why a canonical schema

Suppose there are 2 client formats and 4 provider formats.

- Translating each pair directly needs 2 x 4 = **8** translators. Add a
  provider: 2 more. Add a client format: 4 more.
- With one internal shape in the middle, each client format converts to it and
  each provider converts from it: 2 + 4 = **6**. Add a provider: 1 more.

```
client formats        canonical         provider formats
  OpenAI    ──decode──▶           ──adapter──▶ OpenAI-compatible
                       ChatRequest ──adapter──▶ Anthropic
  Anthropic ──decode──▶           ──adapter──▶ Gemini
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

### When the model, not the format, says no

The table above is about what a *format* lacks. A second kind of refusal
comes from the *model*: vendors remove parameters from newer models and
answer 400 when one is sent.

```
POST /v1/chat/completions {"model":"anthropic/claude-sonnet-5-6","temperature":0.2,...}
  -> Anthropic: 400 `temperature` is deprecated for this model.
```

The client did nothing wrong for its own format, and it cannot send the
replacement, because the replacement exists only in the other format. So
when the gateway *builds* a request it reads the model name and leaves out
what that model rejects:

| Client sent | Model | Gateway sends |
| --- | --- | --- |
| `temperature`, `top_p` | Claude 4.7+ | nothing |
| `reasoning_effort: low` | Claude 4.6+ | `thinking: {type: adaptive}`, `output_config: {effort: low}` |
| `reasoning_effort: low` | older Claude | `thinking: {type: enabled, budget_tokens: 1024}` |
| `tool_choice: required` | Opus/Sonnet 5.5+, Fable 5.1+ | `tool_choice: auto` and a system sentence asking for the call |
| `max_tokens` (from `/v1/messages`) | `o3`, `gpt-5...` and later | `max_completion_tokens` |

Each one appears in `X-Gateway-Dropped-Params`, by the same rule: never
silently. A body the gateway *forwards* (client and provider share a
format) is not touched: there the provider's 400 is the right answer.
See [ADR-0056](../docs/adr/0056-translate-for-the-model-not-only-the-format.md).

### A second client format: Anthropic Messages

**The problem.** Claude Code and the Anthropic SDKs speak Anthropic
Messages, not OpenAI. Through passthrough they reach Anthropic models only.
To use another provider's model from Claude Code, the gateway must accept
Messages and answer in Messages, whatever is behind it.

**The idea, part 1: a second edge.** The canonical schema is in the middle,
so a new client format costs one decoder (Messages JSON to `ChatRequest`)
and one encoder (canonical events to Messages events). The adapters do not
change, which is the payoff the "Why a canonical schema" arithmetic
promised.

**The idea, part 2: do not translate what does not need it.** When the
model behind `/v1/messages` is an Anthropic model, client and provider speak
the same format. Translating to canonical and back would lose things the
canonical schema has no place for: `cache_control` (prompt caching),
signed thinking blocks, beta features. So the gateway forwards the body
untouched, with only `model` changed, and passes the provider's events
straight back. The OpenAI route has always done the same for OpenAI
upstreams. The rule: **translate only when the formats differ.**

**What a Messages stream looks like.** OpenAI sends a flat list of chunks,
each holding a small `delta`. Anthropic sends named events that build the
answer as a list of **content blocks** (a text block, a tool-use block, a
thinking block), each opened, filled and closed:

```
event: message_start         {"message":{"id":..,"content":[],"usage":{..}}}
event: content_block_start   {"index":0,"content_block":{"type":"text","text":""}}
event: content_block_delta   {"index":0,"delta":{"type":"text_delta","text":"Hel"}}
event: content_block_delta   {"index":0,"delta":{"type":"text_delta","text":"lo"}}
event: content_block_stop    {"index":0}
event: message_delta         {"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}
event: message_stop          {}
```

The encoder is therefore a small state machine: it remembers which block is
open, closes it when a different kind of content starts, and holds the stop
reason and usage until the end, because providers send those two in
different orders.

**What cannot be translated.** Reasoning from a non-Anthropic model is
dropped. Anthropic marks its thinking blocks with a signature, and a thinking
block without a valid one is rejected if the conversation later goes to an
Anthropic model. Thinking settings, server tools (web search runs on
Anthropic's side), document blocks and `metadata` are dropped too, and
listed in `X-Gateway-Dropped-Params`.

**One convenience.** On `/v1/messages`, a bare model name like
`claude-sonnet-4-5` that is not a route or a configured model means
`anthropic/claude-sonnet-4-5`. Claude Code's built-in names then work with
no setting.

**Worked example: an OpenAI stream to Messages events.** Claude Code asks
`openai/gpt-x` to call a tool. OpenAI streams:

```
data: {"choices":[{"delta":{"content":"Let me check."}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"Read","arguments":""}}]}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}
data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}
data: {"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":20}}
data: [DONE]
```

The OpenAI adapter turns that into canonical events: `EvText "Let me
check."`, `EvToolStart 0 call_1 Read`, `EvToolArgs {"path":`,
`EvToolArgs "a.go"}`, `EvFinish tool_calls`, `EvUsage 900/20`. The Messages
encoder writes:

| Canonical event | Messages events written |
| --- | --- |
| first event | `message_start` |
| `EvText` | `content_block_start` index 0 (text), `content_block_delta` text |
| `EvToolStart` | `content_block_stop` 0, `content_block_start` index 1 (tool_use, id, name) |
| `EvToolArgs` x2 | two `content_block_delta` index 1 (`input_json_delta`) |
| `EvFinish`, `EvUsage` | nothing yet: remembered |
| end of stream | `content_block_stop` 1, `message_delta` (stop_reason `tool_use`, usage), `message_stop` |

Claude Code runs the tool and sends the result back as a `tool_result`
block inside a user turn. The decoder turns that block into a canonical
`tool` message, placed before the rest of the user's turn, because OpenAI
wants tool results right after the call.

### One provider, two formats

**The problem.** So far a provider has one kind, and the kind picks the
adapter. Some hosted gateways break that: one base URL and one key, with
most models on `/chat/completions` and their Claude models only on
`/v1/messages`. Configured as `openai_compatible`, such a provider gets
every model sent to `/chat/completions`, and Claude fails there:

```
POST /v1/messages  {"model":"exe-dev/claude-sonnet-5-6", ...}
  -> gateway: exe-dev is openai_compatible -> POST {base}/chat/completions
  -> upstream: 400, text/plain: Model "claude-sonnet-5-6" is not in this
     integration's model list.
  -> client: 400 {"error":{"message":"Bad Request"}}
```

Two things went wrong. The request went to the wrong door, and the reason
was lost: the adapter read only JSON error bodies, so a plain-text one
became the status text, "Bad Request".

**The idea.** The wire format belongs to the *model*, not always to the
provider. A **quirk** (a known difference of one provider, set in its
config) names the exceptions:

```yaml
quirks: {messages_models: [claude-sonnet-5-6, "claude-*"]}
```

An entry is a model name, or a prefix ending in `*`. For a model that
matches, the gateway uses the Anthropic adapter, with two adjustments for
the fact that it is still the same service:

| | Anthropic provider | OpenAI-compatible provider, model in `messages_models` |
| --- | --- | --- |
| URL | `{base}/v1/messages` | `{base without /v1}/v1/messages` |
| Credential | `x-api-key: KEY` | `Authorization: Bearer KEY` (the provider's own) |
| `/v1/messages` client | body forwarded | body forwarded |
| `/v1/chat/completions` client | translated | translated |

Everything after the adapter (retries, health, usage, the log) is
unchanged, because it never looked at the wire format.

`GET /v1/models` lists the entries that are names. A prefix cannot be
listed: the gateway does not know which names exist behind `claude-*`.

A pattern is compared with the whole upstream name. exe.dev also takes
`anthropic/claude-sonnet-5-6`, and `claude-*` does not match that; add
`anthropic/*` for it. `POST /v1/messages/count_tokens` follows the same
rule: for a model on the list the provider counts, and if it has no such
endpoint (a 404) the gateway estimates
([ADR-0057](../docs/adr/0057-price-unknown-provider-by-model-maker.md)).

The second fix is independent: an upstream error body that is plain text
is now the client's error message. HTML pages are not, since a proxy's
502 page says nothing useful.

**Why not just guess from the name?** OpenRouter and most proxies serve
`claude-...` on `/chat/completions`. A guess would break them. See
[ADR-0055](../docs/adr/0055-messages-models-on-openai-provider.md) for
the other alternatives.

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

- Passthrough: `internal/gateway/passthrough.go`. `peek` reads two fields,
  `forwardHeaders` is the allowlist, `copyResponse` streams bytes through
  unchanged while `llm.UsageTap` reads usage from the same bytes.
- Unified: `internal/llm/openai_request.go` (OpenAI JSON to `llm.ChatRequest`),
  `internal/llm/*.go` (canonical to each wire format and back),
  `internal/llm/openai_response.go` (canonical events to OpenAI chunks).
- The Anthropic format: `internal/llm/messages.go` has
  `ParseMessagesRequest`, `EncodeMessagesResponse` and
  `MessagesStreamEncoder`. `internal/gateway/unified.go` serves both formats
  from one function, `unifiedChat`.
- When client and provider share a format, the body is forwarded with only
  `model` changed (and `stream_options` for OpenAI), so unknown fields keep
  working: see `forward` in `provider/anthropic.go` and `Chat` in
  `provider/openai.go`. `llm.Format` says which format a provider kind
  speaks.
- One provider, two formats: `Provider.kindFor`, `Model.kind` and
  `Model.chat` in `internal/gateway/snapshot.go`; the quirk is
  `QuirksFile.MessagesModels` in `internal/gateway/config.go`. Plain-text
  errors: `plainText` in `internal/llm/provider.go`.
- What a model rejects: `parseClaudeModel` in `internal/llm/anthropic.go`
  and `needsMaxCompletionTokens` in `internal/llm/openai.go` (ADR-0056).
- Parameters a provider cannot honour are listed in the
  `X-Gateway-Dropped-Params` response header, never silently lost.
- Decisions: [ADR-0004](../docs/adr/0004-canonical-schema.md),
  [ADR-0005](../docs/adr/0005-passthrough-first.md),
  [ADR-0018](../docs/adr/0018-simple-to-point-at.md),
  [ADR-0019](../docs/adr/0019-anthropic-format-endpoint.md),
  [ADR-0055](../docs/adr/0055-messages-models-on-openai-provider.md).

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
curl -si localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINY_AIGW_KEY" \
  -d '{"model":"anthropic/claude-haiku-4-5","seed":1,"messages":[{"role":"user","content":"hi"}]}' | head -20
```

`X-Gateway-Dropped-Params: seed` tells you Anthropic has no `seed`.

Now point Claude Code at the gateway's root instead of `/anthropic`, and pick
a model from another provider:

```bash
export ANTHROPIC_BASE_URL=http://localhost:8080
export ANTHROPIC_API_KEY=tgw_...
claude --model openai/gpt-5-mini
```

Claude Code warns that it does not know the model name: it is guessing the
context window, which is its own setting. In the request log, `route` is
`openai/gpt-5-mini` and `provider` is `openai`. Run `claude` with no
`--model` and the same log shows `anthropic/<its default model>`: bare names
go to Anthropic, forwarded untouched.

To watch the event translation without a real provider, use the lab setup
from chapter 00 and a mock model:

```bash
curl -N localhost:8080/v1/messages -H "x-api-key: $TINY_AIGW_KEY" \
  -d '{"model":"mock/mock_tool_tokens3","max_tokens":50,"stream":true,
       "messages":[{"role":"user","content":"hi"}]}'
```

Find the block that opens with `content_block_start` and holds the
`input_json_delta`s. Then send the same request to `/v1/chat/completions`
(with `messages` only) to see the chunks it was made from.

To see one provider speak two formats, add a quirk to the lab's mock
provider (Providers, edit `mock`, "Anthropic-format models":
`claude-*`), then:

```bash
curl -si localhost:8080/v1/chat/completions -H "Authorization: Bearer $TINY_AIGW_KEY" \
  -d '{"model":"mock/claude-x_tokens3","messages":[{"role":"user","content":"hi"}]}' | head -20
curl -s localhost:8080/v1/models -H "Authorization: Bearer $TINY_AIGW_KEY" | grep -o '"format":"[a-z]*"' | sort | uniq -c
```

The first answer is OpenAI-shaped, but the mock was called on
`/v1/messages` and the gateway translated. `mock/mock_tokens3` still goes to
`/chat/completions`. Add a full name to the quirk (`claude-x_tokens3`) and
it appears in `/v1/models` with `"format":"anthropic"`.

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
6. Why does `/v1/messages` forward the body to Anthropic models instead of
   translating it, and what would break if it translated?
7. An OpenAI model streams reasoning text. Why does the Messages encoder drop
   it instead of writing a thinking block?

## Go deeper

Research document, section 7.
