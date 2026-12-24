# tiny-ai-gateway

A small, self-hosted AI gateway: one Go binary and one SQLite file. It sits
between your apps (and coding agents such as Claude Code) and the LLM
providers you pay for. Your apps hold a gateway key (`tgw_...`) instead of
a real provider key. The gateway holds the provider keys, forwards or
translates each request, streams the answer back, and records what each
request used and cost.

**Status: v1 built.** All the milestones in the design are in the code, with
tests. Gaps that remain are listed at the end of
[learn/journal.md](learn/journal.md).

## Why use it

| Without a gateway | With tiny-ai-gateway |
| --- | --- |
| Every app, script and agent holds a real provider key. Rotating one means finding every copy; a leak exposes your whole account. | Provider keys live in one place. Each app gets its own gateway key, which you can revoke on its own; it stops working within about a second. |
| You learn what you spent from each provider's dashboard, days later, with no idea which app spent it. | Every request is logged with its key, model, tokens, cost, time to first token and outcome. The admin page shows spend per key and per model. |
| A loop in a script can run up a large bill. | Each key can have a monthly budget, rate limits and a list of allowed models. Going over returns a 429, not a bill. |
| Each provider speaks a different API, so switching models means changing code. | Any OpenAI or Anthropic SDK reaches any provider: name the model `provider/model`, such as `openai/gpt-5` from the Anthropic SDK. |
| A 429, a 5xx or Anthropic's 529 reaches your app, and each app handles it differently. | Failures before the first byte are retried or sent to a fallback model. A provider that keeps failing is paused for a while. The app sees an answer, or one clear error. |
| Other gateways (LiteLLM and the like) need Python, Postgres and Redis. | One binary and one SQLite file. No Redis, no Postgres. |
| A hosted gateway puts a third party on the path of every prompt. | It runs on your machine or server. Prompts and responses are not stored unless you turn that on for a key. |

It is built for one operator running many apps on one small server. It has
no teams or user accounts, and it runs as a single instance. The
performance targets in [docs/PRD.md](docs/PRD.md) (added latency, memory)
are goals; they are not yet measured and published here.

## How it works

```
  your apps, scripts,          tiny-ai-gateway                  providers
  Claude Code, other agents   +-------------------------+
                              | 1. check the gateway key|      Anthropic
  gateway key tgw_...  -----> | 2. apply limits, budget |      OpenAI
  OpenAI or Anthropic API     | 3. pick a route, retry, | ---> Gemini
                              |    fall back            |      OpenRouter
                       <----- | 4. stream the answer    |      Ollama and other
                              | 5. log tokens and cost  |      OpenAI-compatible
                              +------------+------------+      servers
                                           |
                                     SQLite file
                         (config, keys, request log, spend)
```

## Quick start

### 1. Get the binary

Building needs Go 1.26, Node 22 and pnpm (`corepack enable` turns pnpm on).
`make build` builds the admin UI in `web/`, then the binaries into `bin/`,
with the UI inside them.

```bash
make build
```

Or build the Docker image, which needs none of these installed:

```bash
docker build -t tiny-ai-gateway .
```

### 2. Set the environment and run

```bash
export TINY_AIGW_SECRET_KEY=$(openssl rand -base64 32)   # required; save a copy
export ANTHROPIC_API_KEY=sk-ant-...   # and/or OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
./bin/tiny-ai-gateway serve
```

| Variable | What it does |
| --- | --- |
| `TINY_AIGW_SECRET_KEY` | Required. Encrypts the provider keys you paste on the admin page. The gateway does not start without it, and stored keys cannot be read with a different one, so keep it in a password manager. |
| `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY` | Each one set turns that provider on. The startup log names the providers that are on. You can also add providers on the admin page instead. |
| `TINY_AIGW_ADMIN_TOKEN` | The admin page password. Without it the admin page answers only on the same machine (localhost). Set it in Docker or on a server, where your browser is not localhost to the gateway. |

No config file is needed. Every flag has a `TINY_AIGW_*` variable;
`./bin/tiny-ai-gateway help` lists them.

In Docker:

```bash
docker run -p 8080:8080 -v aigw:/data \
  -e TINY_AIGW_SECRET_KEY="$(openssl rand -base64 32)" \
  -e TINY_AIGW_ADMIN_TOKEN="$(openssl rand -base64 24)" \
  -e ANTHROPIC_API_KEY=sk-ant-... \
  tiny-ai-gateway
```

Keep both generated values: the secret key must stay the same across
restarts, and you sign in to the admin page with the admin token. The
database lives in the `aigw` volume.

On Coolify (or any platform that runs the Dockerfile): mount a persistent
volume at `/data`, expose port 8080, and set `TINY_AIGW_SECRET_KEY`,
`TINY_AIGW_ADMIN_TOKEN` and your provider keys as secrets. For the optional
tailnet node, see [Reach it over your tailnet](#reach-it-over-your-tailnet).

### 3. Open the admin page

Open http://127.0.0.1:8080/backstage/ (in Docker, http://localhost:8080/backstage/
and sign in with the admin token). A checklist walks you through the rest:

1. Turn on a provider, if none is on yet.
2. Create a gateway key for your app. The secret is shown once.
3. Send a first request: run the curl command it shows, or pick your agent
   on the Connect page and copy its ready-made setup.

No API keys yet? `make lab` runs the gateway against a built-in mock
provider (see [CONTRIBUTING.md](CONTRIBUTING.md)).

## Use it from your app or agent

Two base URLs, depending on the API your client speaks:

| Client speaks | Base URL |
| --- | --- |
| OpenAI API (OpenAI SDKs, most agents) | `http://localhost:8080/v1` |
| Anthropic API (Anthropic SDKs, Claude Code) | `http://localhost:8080` (no `/v1`: these SDKs add it) |

The gateway key goes where the provider key would. It is accepted as
`Authorization: Bearer` or as `x-api-key`.

### Model names

- `provider/model` reaches any provider that is on, from either API:
  `anthropic/claude-sonnet-4-5`, `openai/gpt-5`, `gemini/gemini-2.5-flash`,
  `openrouter/meta-llama/llama-3.3-70b-instruct`.
- Short names and routes you define on the admin page (Models, Routes) work
  too: `sonnet`, or a route `smart` that tries one model and falls back to
  another. See [gateway.example.yaml](gateway.example.yaml).
- On the Anthropic API, a bare name that is not a model or route you
  defined goes to Anthropic unchanged, so Claude Code's own model names work.
  On the OpenAI API, a bare name must be a model or route you defined.
- `GET /v1/models` lists what the calling key may use.

### Claude Code

Put this in `~/.claude/settings.json` (merge it with what is there). It is
what the Connect page generates:

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "http://localhost:8080",
    "ANTHROPIC_AUTH_TOKEN": "tgw_...",
    "ANTHROPIC_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_OPUS_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "anthropic/claude-sonnet-4-5"
  }
}
```

Run `/status` in Claude Code: the "Anthropic base URL" line should show the
gateway. Any `provider/model` works in those slots, such as `openai/gpt-5`.
A non-Claude model works best effort; if its provider refuses unknown
fields, add `"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1"` to `env`.
`ANTHROPIC_API_KEY` works in place of `ANTHROPIC_AUTH_TOKEN`, but Claude Code
then asks once whether to trust the key.

### OpenAI SDK (Python)

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:8080/v1", api_key="tgw_...")
resp = client.chat.completions.create(
    model="anthropic/claude-sonnet-4-5",
    messages=[{"role": "user", "content": "Say hi"}],
)
print(resp.choices[0].message.content)
```

The unified OpenAI API covers `/v1/chat/completions` (streaming, tools,
images, JSON mode), `/v1/embeddings` and `/v1/models`.

### Anthropic SDK (Python)

```python
import anthropic

client = anthropic.Anthropic(base_url="http://localhost:8080", api_key="tgw_...")
msg = client.messages.create(
    model="openai/gpt-5",
    max_tokens=200,
    messages=[{"role": "user", "content": "Say hi"}],
)
print(msg.content[0].text)
```

### curl

```bash
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer tgw_..." \
  -d '{"model":"anthropic/claude-sonnet-4-5","messages":[{"role":"user","content":"Say hi"}]}'
```

### pi

The [pi](https://pi.dev) coding agent gets an extension that registers the
gateway as a provider. Every model your key may use shows up in pi's
`/model` picker, with its context window, output limit, thinking levels,
image input and price taken from the gateway, so pi's session cost matches
the gateway's request log.

```bash
pi install git:github.com/AshikNesin/tiny-ai-gateway
export TINY_AIGW_BASE_URL=http://localhost:8080
export TINY_AIGW_API_KEY=tgw_...
pi --model tiny-ai-gateway/anthropic/claude-sonnet-4-5
```

Instead of the two variables, you can run `/login tiny-ai-gateway` inside
pi. Claude models go through `/v1/messages` (prompt caching and thinking as
with pi's own Anthropic provider); the rest through `/v1/chat/completions`.
See [integrations/pi/README.md](integrations/pi/README.md).

For **Pi Roam**, install the native plugin (Pi Roam's built-in Compatible
endpoint does not call `GET /v1/models`):

```bash
pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway
```

Then add **tiny-ai-gateway** under Global → Settings → + New → Model provider
with your gateway URL and either a virtual key (`tgw_...`) or **Keyless
(Tailnet)**. See [integrations/pi-roam/README.md](integrations/pi-roam/README.md).

### Other agents

The Connect page on the admin site has step-by-step setups, filled in with
your gateway's address, key and model, for Claude Code, Pi, OpenCode,
Kilo Code, Hermes, GitHub Copilot (VS Code), Cline, Roo Code, Aider and
Codex CLI, plus a generic one for anything that takes an OpenAI-compatible
base URL.

### Native APIs, untranslated (passthrough)

To talk to one provider's own API with nothing translated, for example the
OpenAI Responses API or an endpoint the gateway has never heard of, use that
provider's prefix as the base URL:

| Provider | Base URL |
| --- | --- |
| Anthropic | `http://localhost:8080/anthropic` |
| OpenAI | `http://localhost:8080/openai/v1` |
| Gemini | `http://localhost:8080/gemini` |
| OpenRouter, or a provider you added | `http://localhost:8080/{name}` followed by the path that provider expects |

Only the auth is swapped: your gateway key out, the provider key in. Usage
and cost are still recorded.

## Day to day

### Keys

On the admin page, **Keys** creates, edits and revokes keys. From the
terminal (a running gateway picks up changes within about a second):

```bash
./bin/tiny-ai-gateway keys create -name laptop
./bin/tiny-ai-gateway keys create -name batch-job -models anthropic/claude-sonnet-4-5 -budget 20 -rpm 60
./bin/tiny-ai-gateway keys list
./bin/tiny-ai-gateway keys revoke ID
```

`keys create` prints the key once, with the base URLs to use. Set `-url`
(or `TINY_AIGW_URL`) when clients reach the gateway at another address. In
Docker, run commands inside the container:
`docker exec CONTAINER /tiny-ai-gateway keys create -name laptop`.

### Limits and budgets

Each key can have a model allowlist (`-models`), requests per minute
(`-rpm`), tokens per minute (`-tpm`), concurrent requests (`-concurrency`),
a monthly budget in USD (`-budget`) and an expiry (`-expires-days`). Keys
without their own limits use the defaults set on the admin page. Going over
a limit returns 429 in the error shape your SDK already understands.

A budget counts only what has a price. The gateway takes the cost the
provider reports first, then the prices you set on a model, then a built-in
copy of [models.dev](https://models.dev)'s list prices. `check` lists models
with no price.

### Seeing usage

- **Overview**: requests, errors, tokens and cost over a period, grouped
  by model, key, provider, route, app, machine or day.
- **Requests**: one row per request, with its key, model, provider,
  attempts, tokens, cost, time to first token and error. Open a row to see
  what happened to that request.
- **Which app**: a client that sends `X-App-Name: my-script` is logged
  under that name, so one key shared by several tools still shows who spent
  what. Filter with `app:my-script` on the Requests page.
- Each request is also one JSON line on stdout (`-log-requests`, on by
  default), and Prometheus metrics are at `/backstage/metrics`.

Prompts and responses are never stored or logged, unless you turn on body
storage for one key (`keys bodies ID on`, or on the Keys page); those
bodies are size-capped and kept for a short time.

### Fallbacks

On the admin page, **Routes** gives a name such as `smart` one or more
models to try, and a fallback for when they are rate limited or down. A
429, 5xx or 529 before the first byte reaches your app is retried, then the
fallback is tried. A provider that keeps failing is paused for a short time;
requests to it then fail fast with a message that says when it is tried
again.

### Reach it over your tailnet

If your machines are on [Tailscale](https://tailscale.com), the gateway can
join your tailnet as a machine of its own (it embeds Tailscale's `tsnet`; no
`tailscaled` needed). Turn it on under **Settings > Tailnet**, or with
`TINY_AIGW_TAILSCALE=1`. The first time, open the login link shown there
(and in the log), or set `TS_AUTHKEY` to an auth key from the Tailscale
admin console. The gateway then answers at `http://tiny-ai-gateway/` on
your tailnet, and at `https://tiny-ai-gateway.<your-tailnet>.ts.net/` when
HTTPS certificates are on for the tailnet.

With **Let my machines call without a key** on, your own machines can call
it with no `tgw_` key at all. Those calls run as the built-in caller
**Tailnet**, with its own model list, limits and budget, and the Requests
page shows which machine sent each one. Machines shared into your tailnet
from someone else's still need a key, and the public port always needs one.

| Variable | Default | Meaning |
| --- | --- | --- |
| `TINY_AIGW_TAILSCALE` | off | `1` runs the node whatever Settings says |
| `TINY_AIGW_TAILSCALE_HOSTNAME` | `tiny-ai-gateway` | The machine name on the tailnet |
| `TINY_AIGW_TAILSCALE_DIR` | `tailscale/` next to the database (`/data/tailscale` in Docker) | The node's identity; keep it on the volume, or it joins as a new machine |
| `TS_AUTHKEY` | none | Joins without the login link |

### Config: export, import, check

Providers, models, routes and settings are edited on the admin page and
stored in the SQLite file. Changes take effect at once, with no restart. To
keep the config in git or move it between machines:

```bash
./bin/tiny-ai-gateway config export > gateway.yaml
./bin/tiny-ai-gateway config import -replace gateway.yaml
./bin/tiny-ai-gateway check -config gateway.yaml   # check a file before importing it
./bin/tiny-ai-gateway check                         # check the stored config
```

A `gateway.yaml` present on first start is imported once (see
[gateway.example.yaml](gateway.example.yaml)). Commands other than `serve`
work on an existing database and never create one, so a mistyped `-db` is
an error rather than an empty database. `help COMMAND` shows a command's
flags.

### Troubleshooting

| Error says | What to do |
| --- | --- |
| `did you mean /v1/chat/completions?` | An OpenAI SDK's base URL is missing `/v1`. Use `http://HOST:8080/v1`. |
| `the path has /v1 twice` | An Anthropic SDK or Claude Code was given a base URL ending in `/v1`. Remove it: `http://HOST:8080`. |
| `invalid API key` | Check the `tgw_` key. A key made with the CLI works about a second after it is created. |
| `monthly budget $N used up; resets DATE` | Raise the key's budget on the Keys page, or wait for the date. |
| `... is paused after recent failures; it is tried again in 30s` | The provider kept failing. The last error is in the message. Wait, or add a fallback route. |
| `anthropic is built in but ANTHROPIC_API_KEY is not set` | Set that variable and restart, or paste a key for the provider on the admin page. |
| `... is turned off on the admin page` | Turn the provider on again under Providers. |
| Admin page answers 403 (`answers only on localhost`) | You are not on the gateway's machine. Set `TINY_AIGW_ADMIN_TOKEN` and sign in with it. |
| `keyless access from the tailnet is off` | Send a key, or turn on keyless access under Settings > Tailnet. |
| `... is shared into this tailnet from another one` | That machine belongs to another tailnet: it needs a gateway key. |
| `... is not on the tailnet allow list` / `deny list` | Change the lists under Settings > Tailnet, or send a key. |

## Start here

| If you want to know | Read |
| --- | --- |
| What is being built and why | [docs/PRD.md](docs/PRD.md) |
| How it is built | [docs/DESIGN.md](docs/DESIGN.md) |
| Why each choice was made, and what was rejected | [docs/adr/](docs/adr/README.md) |
| The concepts behind it, taught from scratch | [learn/](learn/README.md) |
| What happened in each working session | [learn/journal.md](learn/journal.md) |
| How to build, run without API keys (`make lab`), find your way around the code and contribute | [CONTRIBUTING.md](CONTRIBUTING.md) |
| The research this design started from | [learn/research/](learn/research/2026-11-25-ai-gateway-first-principles.md) |

## The website

`website/` holds a one-page site that shows what the gateway is for, with
three demos you can click through: which requests are forwarded and which
are translated, what happens when a provider fails, and how a key's limits
behave. The demos are simulations that run in the browser.

```bash
make site-dev
```

`make site` builds it into `website/dist/`, ready for any static host
(ADR-0020).

## The shape of it

- Go, standard-library `net/http`, no web framework.
- One process, one SQLite file. No Redis, no Postgres.
- Passthrough routes (`/{provider}/*`) for native SDKs, and unified routes
  that take `provider/model` names and reach any provider: OpenAI-shaped
  (`/v1/chat/completions`) and Anthropic-shaped (`/v1/messages`).
- Virtual keys with model allowlists, rate limits and monthly budgets.
- Optional: a node on your tailnet, where your own machines need no key.
- Usage and cost for every request. `-pricing-refresh 24h` keeps the
  built-in list prices current; it is off by default.
- Code conventions borrowed from
  [release-hub](https://github.com/AshikNesin/release-hub). The twelve
  milestones, M0 to M11, are in
  [docs/DESIGN.md](docs/DESIGN.md#16-build-plan); all are built.
