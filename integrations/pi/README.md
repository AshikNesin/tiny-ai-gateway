# tiny-ai-gateway for pi

A [pi](https://pi.dev) extension that adds
[tiny-ai-gateway](https://github.com/AshikNesin/tiny-ai-gateway) as a
provider. Every model your virtual key may use appears in pi's model
picker as `tiny-ai-gateway/<name>`: routes (`smart`), models you defined
(`sonnet`) and `provider/model` names (`anthropic/claude-opus-4-7`).

What you get, the same as with pi's built-in providers:

- **Streaming and tool calls** through pi's own Anthropic and OpenAI clients.
- **Thinking.** Claude models get pi's thinking levels and adaptive thinking;
  other reasoning models get `reasoning_effort`, and their reasoning text is
  shown.
- **Limits.** The context window and output limit come from the gateway. A
  route reports the smallest limits of the models it may fall back to, so a
  conversation still fits after a fallback.
- **Usage and cost.** Prices come from the gateway (your configured price,
  else the models.dev list price), so pi's session cost matches the
  gateway's request log. Cache reads and writes are counted.
- **Images** for models that read them.

## Install

Use a gateway built from the same commit or later: its `GET /v1/models`
carries the model facts this extension reads. An older gateway works too,
but every model then goes through `/v1/chat/completions` with pi's
defaults for limits and no prices.

```bash
pi install git:github.com/AshikNesin/tiny-ai-gateway
```

Pin a version with `@<tag or commit>`. To use a checkout instead (pi loads
it in place, so edits apply on `/reload`):

```bash
git clone https://github.com/AshikNesin/tiny-ai-gateway
pi install ./tiny-ai-gateway
```

Try it once without installing: `pi -e git:github.com/AshikNesin/tiny-ai-gateway`.

## Configure

Either log in inside pi:

```
/login tiny-ai-gateway
```

pi automatically discovers a running `tiny-ai-gateway` on your Tailnet (via
`tailscale status --json` or MagicDNS `tiny-ai-gateway`) or `127.0.0.1:8080`
and prefills its URL. Press Enter to accept it, then paste a virtual key
(`tgw_...`) or leave the key blank for keyless Tailnet access (ADR-0045). It
checks both by listing the models, then stores them in `~/.pi/agent/auth.json`.
After a login pi says "no default model is configured for provider": pick one
with `/model`.

Or set the environment, which also works for `pi -p` and scripts:

| Variable | Meaning |
| --- | --- |
| `TINY_AIGW_API_KEY` | The virtual key. `TINY_AIGW_KEY` works too. |
| `TINY_AIGW_BASE_URL` | The gateway's address, default `http://localhost:8080`. `TINY_AIGW_URL` works too. |

A stored login wins over the environment, field by field.

## Use

```bash
pi --list-models tiny-ai-gateway
pi --model tiny-ai-gateway/smart
pi --model tiny-ai-gateway/anthropic/claude-opus-4-7 --thinking high
```

Inside pi: `/model`, then type `tiny-ai-gateway`.

## How it works

On start, pi asks the extension for its models; the extension reads the
gateway's `GET /v1/models` and keeps a copy in pi's model store. Each entry
says where the name goes and what the gateway knows about it:

```json
{"id": "smart", "format": "anthropic", "upstream": "anthropic/claude-opus-4-7",
 "context_length": 200000, "max_output_tokens": 64000, "reasoning": true,
 "input_modalities": ["text", "image"],
 "pricing": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}
```

- `format: anthropic` models use pi's Anthropic Messages client against the
  gateway's `/v1/messages`, which forwards the request unchanged, so prompt
  caching and signed thinking blocks survive. Everything else uses pi's
  OpenAI Chat Completions client against `/v1/chat/completions`.
- Facts the gateway leaves out come from pi's own catalog when pi knows the
  model behind the name; otherwise pi's defaults apply (128K context, 16K
  output, no thinking, text only, no price).
- The list refreshes when interactive pi starts, after `/login`, and, for
  `pi -p`, at startup when the copy is older than five minutes or from
  another URL. A gateway that does not answer within three seconds at
  startup leaves the copy in place. Nothing is fetched when `PI_OFFLINE`
  is set.

Why it is built this way: [ADR-0041](../../docs/adr/0041-pi-extension.md).
The concepts, step by step: [learn/15](../../learn/15-coding-agents.md).

## Limits

- `pi auth login tiny-ai-gateway` (the command-line login) does not work:
  pi does not load extensions for it. Use `/login` inside pi, or the
  environment.
- OpenAI models go through Chat Completions, not the Responses API pi uses
  for OpenAI directly: the gateway serves Chat Completions only.
- Written against pi 1.10.0 and its native provider API.

## Develop

```bash
cd integrations/pi
npm install      # pi's packages and TypeScript, for the checks only
npm test         # model mapping and configuration (node --test)
npm run typecheck
```

`gateway.ts` holds everything about the gateway and imports no pi code, so
the tests need nothing installed; `index.ts` wires it into pi. pi loads
the TypeScript directly; there is no build step.
