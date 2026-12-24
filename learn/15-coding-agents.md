# 15. Coding agents as clients: the pi extension

*Built: 2026-12-18. ADR: [0041](../docs/adr/0041-pi-extension.md).*

## The problem

A chat app sends a prompt and shows the answer. A **coding agent** (pi,
Claude Code, OpenCode) runs a loop instead: it sends the conversation,
the model asks to run a tool ("read note.txt"), the agent runs it, sends
the result back, and goes round again until the model answers. One user
request can be twenty model calls, each one longer than the last.

To run that loop well the agent needs to know things about each model
before it calls it:

- **How big the context window is**, so it can shorten (compact) the
  conversation before it overflows instead of after a failed call.
- **How many tokens one answer may have**, to set `max_tokens`.
- **Whether the model thinks**, and how to ask for more or less thinking.
- **Whether it reads images**, so a screenshot is sent or refused.
- **What it costs**, to show the user what a session spent.
- **Which wire API to speak**, OpenAI's or Anthropic's, because they
  differ in how tools, thinking and caching are written (chapter 02).

An agent that talks to the gateway knows none of this from a name like
`smart` or `openai/gpt-5.5`. Before this chapter, `GET /v1/models` only
listed names, so a user had to type every number into the agent by hand,
and the list went stale the day someone added a model on the admin page.

## The idea

### Say what you know, next to the name

The gateway already knew most of the answers. Its pricing catalog comes
from models.dev, whose file lists, for every model, a `limit` (context and
output), whether it does `reasoning`, and its input `modalities`. Its
configuration knows the prices and capabilities the owner set. And its
routes know which provider a name goes to.

So `GET /v1/models` now carries those facts on each entry:

```json
{"id": "smart", "object": "model", "owned_by": "tiny-ai-gateway",
 "format": "anthropic", "upstream": "anthropic/claude-opus-4-7",
 "context_length": 200000, "max_output_tokens": 64000,
 "reasoning": true, "input_modalities": ["text", "image"],
 "pricing": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}
```

Adding fields to a JSON object is safe: a client that does not know a field
ignores it. That is why the facts sit on the existing list instead of a new
endpoint. A field the gateway does not know is left out, not guessed.

### A route is only as big as its smallest fallback

`smart` above tries Opus (1M tokens of context) and falls back to Haiku
(200K). If the agent believed the window was 1M, it would let the
conversation grow past 200K, and the day Opus is down the fallback would
fail on every call. So a route reports the **smallest** limits of every
model it may use, and says it reads images or thinks only if **all** of
them do. The price is the first target's: that is what usually runs.

### A dynamic catalog

pi keeps a **catalog**: the list of models it can offer, with their facts.
Most providers' catalogs ship inside pi and change with pi's releases. A
gateway's catalog is different: it changes when the owner edits the
admin page. pi calls a provider like that **dynamic**: instead of a fixed
list, the provider has a `refreshModels` function that pi calls to fetch
the current list, and pi stores the result (`models-store.json`) so the
next start does not have to wait for the network.

pi refreshes from the network in its interactive mode, after the screen is
drawn. In print mode (`pi -p`) it never does, which would keep a stale
list forever. The extension therefore also refreshes at startup when the
stored list is missing, older than five minutes, or from another URL: a
short request to the user's own server, with the stored list kept if the
gateway does not answer.

### The endpoint that forwards unchanged

The gateway speaks two client formats (chapter 04): OpenAI Chat Completions
and Anthropic Messages. When the provider behind a name speaks the same
format as the client, the gateway forwards the request unchanged; otherwise
it translates, and translation drops what the other format cannot say
(Anthropic's signed thinking blocks, cache control).

`format` tells the client which is which. The extension uses pi's
Anthropic client for `format: anthropic`, so Claude models keep prompt
caching and thinking exactly as with pi's built-in Anthropic provider, and
pi's OpenAI client for everything else.

### Borrowing what the agent already knows

Some facts are about the protocol, not the model: Claude Opus 4.7 wants
"adaptive" thinking with an effort level, older Claude models want a token
budget. pi's own catalog already records this for every model it knows. So
when a gateway model goes to a model pi knows, the extension borrows those
details from pi's entry, and takes everything the gateway knows (limits,
price) from the gateway. The gateway wins where both answer, because its
prices are the ones it records and its limits account for fallbacks.

## A worked example

The owner defines one route and gives a key to pi:

```yaml
routes:
  smart:
    deployments: [{model: anthropic/claude-opus-4-7}]
    fallback: [anthropic/claude-haiku-4-5]
```

1. pi starts and calls the extension's `refreshModels`. It reads
   `GET /v1/models` with the virtual key and gets the entry above.
2. `toPiModel` (`integrations/pi/gateway.ts`) makes a pi model: api
   `anthropic-messages` (because `format` is `anthropic`), base URL the
   gateway root, context 200000, output 64000, reasoning on, images on,
   the gateway's price. The name is `smart`; pi's entry for
   `claude-opus-4-7` adds `forceAdaptiveThinking` and the `xhigh`/`max`
   thinking levels.
3. The user picks `tiny-ai-gateway/smart` and `/thinking high`. pi's
   Anthropic client sends
   `POST /v1/messages {"model":"smart","thinking":{"type":"adaptive"},"output_config":{"effort":"high"},...}`.
4. The gateway resolves `smart` to Opus, forwards the body unchanged, and
   streams Anthropic's events back unchanged. pi shows the thinking, runs
   the tool the model asked for, and sends the result with the signed
   thinking block in place.
5. pi prices the turn with the model's `cost`: 1000 input tokens, 400 of
   them cache reads, 100 cache writes and 42 output tokens come to
   $0.006875. The gateway's request log shows the same $0.006875, from the
   same price.

## In this codebase

- `internal/pricing/pricing.go`: `Info` (context, output, reasoning,
  image) next to each price; `Table.Info` and `Catalog.Info`; `Encode`
  writes them back in models.dev's shape. `make prices` refreshes them.
- `internal/gateway/models.go`: `facts` and `Server.facts`, which walk a
  name's route chain; `Server.price` mirrors the order `cost` uses
  (ADR-0027).
- `integrations/pi/gateway.ts`: everything about the gateway, with no pi
  code: `resolveConfig` (credential, then `TINY_AIGW_API_KEY` /
  `TINY_AIGW_KEY`, `TINY_AIGW_BASE_URL` / `TINY_AIGW_URL`),
  `fetchGatewayModels`, `toPiModel`, `addIncludeReasoning`.
- `integrations/pi/index.ts`: the pi provider: `/login`, `refreshModels`
  and the stream functions that hand each request to pi's own clients.
- `integrations/pi/gateway.test.ts`: the mapping and configuration tests.
- `package.json` at the root: holds both `pi` (for `pi install`) and
  `chord.plugins` (for `pi-roam plugin install`), so one repository URL
  installs both integrations.

## Pi Roam: why Compatible endpoint lists no models

Pi Roam runs a server (`server.ts`), a per-session worker (`worker.ts`), and
a browser UI (`web.tsx`). Its built-in **Compatible endpoint**
(`pi.providers.compatible`) intentionally never calls `GET /v1/models` — it
returns `getModels: () => []` and expects every model to be entered by hand
in Settings or `models.json`. It also requires an API key, which fails
against the gateway's keyless tailnet listener (ADR-0045).

`integrations/pi-roam/` implements Pi Roam's `pi.providers.model-provider`
interface directly (ADR-0050):

- `integrations/pi-roam/flow.ts`: offers two sign-in methods — Virtual key
  (`tgw_...`) and Keyless (Tailnet) — stored in Pi Roam `Secrets`.
- `integrations/pi-roam/server.ts` & `store.ts`: calls `GET /v1/models`
  eagerly when the provider is created (so models appear immediately on the
  Connected screen), caches the catalog in Chord SQLite, refreshes every
  4 hours or on demand, and serves model definitions to session workers via
  `ModelDefinitions`.
- `integrations/pi-roam/worker.ts`: routes `anthropic-messages` models to
  `/v1/messages` and all others to `/v1/chat/completions` with
  `include_reasoning: true`.
- `integrations/pi-roam/discover.ts`: probes `TINY_AIGW_BASE_URL`, online
  Tailscale peers named `tiny-ai-gateway*` (via `tailscale status --json` or
  MagicDNS), and `127.0.0.1:8080` with `/health` and a keyless `/v1/models`
  check so the Make form prefills the URL and tells you if keyless is ready.
- `integrations/pi-roam/make.tsx`, `settings.tsx`, `web.tsx`: the Make form
  and Settings panel.

### Try it (Pi Roam)

```sh
pi-roam plugin install ./integrations/pi-roam
```

Or run its integration tests (which boot a real Pi Roam `testServer` against
a local stand-in gateway for both Virtual key and Keyless Tailnet modes):

```sh
pnpm --dir integrations/pi-roam test
```

## Try it

Start the lab (`make lab`), make a key, and look at the facts:

```sh
curl -s localhost:8080/v1/models -H "Authorization: Bearer $TINY_AIGW_KEY" | jq '.data[0]'
```

The lab's mock models are not in models.dev, so they carry only `format`
and `upstream`. Add a provider named `anthropic` on the admin page, pointed
at the mock (`http://127.0.0.1:9999`, any key), and list again:
`anthropic/claude-opus-4-7` now has limits and a price, because the
catalog is looked up by provider name.

Then install pi and the extension and ask for the list:

```sh
npm install -g --ignore-scripts @earendil-works/pi-coding-agent
pi install ./                                  # from the repository root
TINY_AIGW_API_KEY=$TINY_AIGW_KEY pi --list-models tiny-ai-gateway
TINY_AIGW_API_KEY=$TINY_AIGW_KEY pi -p --model tiny-ai-gateway/mock/mock_tokens20 "hi"
```

Make a route on the admin page whose fallback has a smaller window, wait
five minutes (or delete `~/.pi/agent/models-store.json`), and list again:
the route's context is the fallback's.

## Check yourself

1. Why does a route report the smallest context window of its targets and
   not the first target's?
2. A model is in models.dev with `reasoning: true`, but the configuration
   says `caps: {reasoning: false}`. What does `/v1/models` say, and why?
3. Why does the extension send Claude models to `/v1/messages` even though
   `/v1/chat/completions` reaches them too?
4. pi's catalog and the gateway both have a price for a model. Which one
   does the extension use, and what would go wrong with the other?
5. Why can the facts be added to the existing `/v1/models` answer without
   breaking the OpenAI SDK?
