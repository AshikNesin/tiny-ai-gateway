# 0041. A pi extension in this repository, fed by facts on GET /v1/models

- Status: Accepted
- Date: 2026-12-18
- Learn: [15-coding-agents.md](../../learn/15-coding-agents.md)

## Context

pi is a coding agent whose providers are plugins. A provider tells pi, for
every model, which wire API to speak, the context window, the output limit,
whether the model thinks and reads images, and its price per million
tokens. pi uses these to keep a conversation inside the window, to offer
thinking levels, to send images, and to show what a session cost.

The gateway could already be reached from pi by hand: a `models.json` entry
per model, with every number typed in. That list goes stale the day a model
is added on the admin page, and the numbers it holds are guesses.

`GET /v1/models` listed names only (`{"id": "anthropic/claude-opus-4-7"}`),
so a client could not learn any of those facts from the gateway. The
gateway did know most of them: its pricing catalog comes from models.dev,
whose `api.json` also has each model's limits, reasoning and input
modalities; its configuration knows prices and capabilities the owner set;
and its routes know which provider, and so which wire format, a name goes
to.

## Decision

1. **The gateway says what it knows.** Each entry of `GET /v1/models` gains
   optional fields, left out when unknown:

   | Field | From |
   | --- | --- |
   | `format` | the kind of the provider behind the first target: `openai`, `anthropic` or `gemini` |
   | `upstream` | `provider/model` of the first target |
   | `context_length`, `max_output_tokens` | models.dev, the smallest across every target and fallback of a route |
   | `reasoning`, `input_modalities` | models.dev, and only if every target has it; a capability turned off in the configuration is off |
   | `pricing` | USD per million tokens: the configured price, else the list price (the same order `cost` uses, ADR-0027) |

   The built-in `internal/pricing/models.json` keeps, besides prices, each
   model's `limit`, `reasoning` and image input, in models.dev's own shape,
   so a refreshed download fills them too. Fields a model lacks are left out
   of the file.

2. **The extension lives in `integrations/pi/`** and registers a native pi
   provider, `tiny-ai-gateway`, the same way pi's own llama.cpp provider
   does: `/login tiny-ai-gateway` asks for the URL and a virtual key, or
   `TINY_AIGW_API_KEY` and `TINY_AIGW_BASE_URL` set them (pi's
   `<PROVIDER>_API_KEY` shape; the repository's older `TINY_AIGW_KEY` and
   `TINY_AIGW_URL` work too). It reads the model list with `refreshModels`
   and keeps a copy in pi's model store.

3. **Each model goes through the endpoint that forwards it unchanged.**
   `format: anthropic` uses pi's Anthropic Messages client against
   `/v1/messages` (ADR-0019), so prompt caching and signed thinking blocks
   survive. Everything else uses pi's OpenAI Chat Completions client against
   `/v1/chat/completions`. The extension asks for reasoning text with
   `include_reasoning: true`, the gateway's one extension to that format.

4. **pi's own catalog fills the gaps.** For a model pi already knows
   (`anthropic/claude-opus-4-7` is pi's `anthropic` / `claude-opus-4-7`),
   the extension takes the protocol details from pi's built-in entry:
   adaptive thinking, the thinking levels, prompt-cache lifetimes. The
   gateway's facts win where both have one, because its prices are the ones
   it records and its limits account for fallbacks.

5. **A root `package.json`** holds only a `pi` manifest pointing at the
   extension, because `pi install git:...` reads the repository root and has
   no way to name a subdirectory.

## Alternatives considered

- **A `models.json` snippet in the README.** No code, but every model is
  typed by hand and goes stale; nothing would say a model was added.
- **Hard-code limits and capabilities in the extension.** The extension
  would need a release for every new model, and would disagree with the
  gateway's own prices.
- **A separate endpoint (`/v1/models/details`).** One more URL to document
  and authenticate. Extra fields on a JSON object are ignored by every
  OpenAI client (OpenRouter's list does the same), so the existing list can
  carry them.
- **Ship models.dev's whole entry (name, release date, family...).** pi
  takes display names from its own catalog; the rest is unused. The
  built-in file grew from 0.95 MB to 1.75 MB with the four fields kept;
  names alone would add about 0.3 MB more.
- **Send every model through `/v1/chat/completions`.** One code path, but
  Anthropic models would lose cache control and thinking signatures in
  translation (ADR-0019 explains why those are dropped).
- **Legacy `pi.registerProvider(name, config)` with a fetch in the
  extension's factory.** Simpler, but it cannot add a `/login` flow that
  asks for a URL, and it fetches on every start even when pi is offline.
- **A separate repository or an npm package.** The owner asked for the
  extension here, unpublished; a git install from this repository works.

## Consequences

- A model added on the admin page shows up in pi's `/model` on the next
  refresh, with its limits, thinking and price. pi's cost per session
  equals the gateway's recorded cost when the provider reports none.
- `GET /v1/models` answers are larger, and computing them resolves each
  name's route. It is not on the request path.
- pi refreshes catalogs from the network only in interactive and RPC mode.
  So that `pi -p` does not keep a stale list forever, the extension asks
  the gateway at startup when its cached list is missing, older than five
  minutes, or from another URL (three-second limit, cached list kept on
  failure, never when `PI_OFFLINE` is set).
- `pi auth login` (the CLI command) does not load extensions, so the
  `/login` flow is available only inside pi; the environment variables work
  everywhere.
- The extension depends on pi's provider API, which pi calls new
  (`Provider` from `@earendil-works/pi-ai`). It was written against pi
  1.10.0.

## Revisit when

- pi lets an extension declare a default model, or lets `pi auth login`
  reach extension providers: the README's caveats go away.
- The gateway serves OpenAI's Responses API: OpenAI models should then use
  it, as pi's built-in OpenAI provider does.
- models.dev's file stops carrying limits or modalities.
