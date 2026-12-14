# tiny-ai-gateway

A small, self-hosted AI gateway in Go. One binary sits between every app I run
and every LLM provider I pay for. Apps hold a gateway-issued virtual key; the
gateway holds the real provider keys, forwards or translates each request,
streams the answer back, and records tokens, cost and latency in SQLite.

**Status: v1 built.** All the milestones in the design are in the code, with
tests. Gaps that remain are listed at the end of
[learn/journal.md](learn/journal.md).

## Quick start

Building needs Go 1.26, Node 22 and pnpm (`corepack enable` turns pnpm on).
`make build` builds the admin UI in `web/`, then the binaries, with the UI
inside them. `docker build .` needs none of these installed.

```bash
make build
```

```bash
export TINY_AIGW_SECRET_KEY=$(openssl rand -base64 32)   # required; keep a copy somewhere safe
export ANTHROPIC_API_KEY=sk-ant-...   # any of OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
./bin/tiny-ai-gateway serve
```

`TINY_AIGW_SECRET_KEY` encrypts the provider keys you paste on the admin
page. The gateway does not start without it, and stored keys cannot be read
with a different one, so save it in a password manager.

No config file is needed: each provider whose key is set in the environment
is turned on, and the startup log names them. Then open the admin page at
http://127.0.0.1:8080/admin/. A checklist walks through the rest: add a
provider if none is on yet, create a key for your app, and send a request
from an app: run the curl command it shows, or pick your coding agent
(Claude Code, Pi, OpenCode and more) on the Connect page to copy its
ready-made setup.

### Signing in to the admin page

Without `TINY_AIGW_ADMIN_TOKEN` the admin page has no password and answers
only requests from the same machine (localhost). That is fine on a laptop,
but not in Docker or on a server: there your browser is not "localhost" to
the gateway, and the page answers 403. Set the token to a long random value
and sign in with it:

```bash
export TINY_AIGW_ADMIN_TOKEN=$(openssl rand -base64 24)
```

### In Docker

```bash
docker build -t tiny-ai-gateway .
docker run -p 8080:8080 -v aigw:/data \
  -e TINY_AIGW_SECRET_KEY="$(openssl rand -base64 32)" \
  -e TINY_AIGW_ADMIN_TOKEN="$(openssl rand -base64 24)" \
  -e ANTHROPIC_API_KEY=sk-ant-... \
  tiny-ai-gateway
```

Keep both values: the secret key must stay the same across restarts, and
you sign in to http://localhost:8080/admin/ with the admin token. Run CLI
commands inside the container, e.g.
`docker exec CONTAINER /tiny-ai-gateway keys create -name laptop`.

### More

`./bin/tiny-ai-gateway help` lists every command and environment variable;
`help COMMAND` shows a command's flags. `./bin/tiny-ai-gateway check` tests
a configuration without starting anything. No API keys yet? `make lab`
runs the gateway against a built-in mock provider (see
[CONTRIBUTING.md](CONTRIBUTING.md)).

Prefer the terminal? Make a key with the CLI (a running gateway notices it
within a second):

```bash
./bin/tiny-ai-gateway keys create -name laptop
```

Point a client at the gateway, with the gateway key in place of the provider
key:

| Client | Setting |
| --- | --- |
| Claude Code, Anthropic SDK | base URL `http://localhost:8080`, not `.../v1` (Claude Code: `ANTHROPIC_BASE_URL`, key in `ANTHROPIC_AUTH_TOKEN`) |
| OpenAI SDK | base URL `http://localhost:8080/v1` |

The gateway accepts its key as `Authorization: Bearer` or `x-api-key`.
Claude Code sends `ANTHROPIC_AUTH_TOKEN` as a Bearer token, which is what
the Connect page sets up; `ANTHROPIC_API_KEY` (sent as `x-api-key`) works
too, but Claude Code then asks once whether to trust the key.

Both reach every provider: name the model `provider/model`, for example
`claude --model openai/<model>` or `"model": "anthropic/<model>"` in an
OpenAI SDK call. In Claude Code, bare names such as its defaults go to
Anthropic unchanged; on the OpenAI route a bare name must be a route or
model from your config. To talk to one provider's own API with nothing
translated, use its passthrough prefix instead: `http://localhost:8080/anthropic`,
`http://localhost:8080/openai/v1`.

Open the admin page at http://127.0.0.1:8080/admin/ to add providers, models
(with prices), routes with fallbacks, and default limits. Changes take
effect at once, with no restart. The config is stored in the SQLite file
next to the keys. A provider key pasted on the page is stored encrypted
with `TINY_AIGW_SECRET_KEY`.

To move a config between machines or keep it in git:

```bash
./bin/tiny-ai-gateway config export > gateway.yaml
```

```bash
./bin/tiny-ai-gateway config import -replace gateway.yaml
```

A `gateway.yaml` present on first start (see
[gateway.example.yaml](gateway.example.yaml)) is imported once. Check a
file before you import it with `./bin/tiny-ai-gateway check -config FILE`.

The commands other than `serve` work on an existing database and never
create one, so a mistyped `-db` is an error rather than an empty database.
`keys create` prints the base URL to use; set `-url` (or `TINY_AIGW_URL`)
when clients reach the gateway at another address.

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
- Passthrough routes (`/{provider}/*`: `/anthropic`, `/openai`, `/gemini`,
  `/openrouter`) for native SDKs, and unified routes that take
  `provider/model` names and reach any provider: OpenAI-shaped
  (`/v1/chat/completions`) and Anthropic-shaped (`/v1/messages`).
- Virtual keys with model allowlists, rate limits and monthly budgets.
- Usage and cost for every request. The cost the provider reports comes
  first, then your configured prices, then a built-in copy of
  [models.dev](https://models.dev)'s list prices as the fallback
  (`-pricing-refresh 24h` keeps it current; off by default).
- Code conventions borrowed from
  [release-hub](https://github.com/AshikNesin/release-hub).

## Build order

Twelve milestones, M0 to M11, listed in
[docs/DESIGN.md](docs/DESIGN.md#16-build-plan). All are built.
