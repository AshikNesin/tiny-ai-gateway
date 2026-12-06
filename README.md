# tiny-ai-gateway

A small, self-hosted AI gateway in Go. One binary sits between every app I run
and every LLM provider I pay for. Apps hold a gateway-issued virtual key; the
gateway holds the real provider keys, forwards or translates each request,
streams the answer back, and records tokens, cost and latency in SQLite.

**Status: v1 built.** All the milestones in the design are in the code, with
tests. Gaps that remain are listed at the end of
[learn/journal.md](learn/journal.md).

## Quick start

```bash
make build
```

```bash
export ANTHROPIC_API_KEY=sk-ant-...   # any of OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
./bin/tiny-ai-gateway serve
```

No config file is needed: each provider whose key is set in the environment
is turned on. In another terminal, make a virtual key for an app:

```bash
./bin/tiny-ai-gateway keys create -name laptop
```

A running gateway notices the new key within a second. Then point a client at
the gateway, with the virtual key in place of the
provider key:

| Client | Setting |
| --- | --- |
| Claude Code, Anthropic SDK | base URL `http://localhost:8080/anthropic` |
| OpenAI SDK | base URL `http://localhost:8080/openai/v1` |
| Any provider, OpenAI shape | `POST /v1/chat/completions` with `"model": "anthropic/<model>"` |

A config file (see [gateway.example.yaml](gateway.example.yaml)) adds
aliases, fallbacks, prices and limits. The admin page and API listen on
`127.0.0.1:8081`.

## Start here

| If you want to know | Read |
| --- | --- |
| What is being built and why | [docs/PRD.md](docs/PRD.md) |
| How it is built | [docs/DESIGN.md](docs/DESIGN.md) |
| Why each choice was made, and what was rejected | [docs/adr/](docs/adr/README.md) |
| The concepts behind it, taught from scratch | [learn/](learn/README.md) |
| What happened in each working session | [learn/journal.md](learn/journal.md) |
| The research this design started from | [learn/research/](learn/research/2026-11-25-ai-gateway-first-principles.md) |

## The shape of it

- Go, standard-library `net/http`, no web framework.
- One process, one SQLite file. No Redis, no Postgres.
- Passthrough routes (`/{provider}/*`: `/anthropic`, `/openai`, `/gemini`,
  `/openrouter`) for native SDKs, and a unified OpenAI-compatible route
  (`/v1/chat/completions`) that takes `provider/model` names.
- Virtual keys with model allowlists, rate limits and monthly budgets.
- Usage and cost for every request.
- Code conventions borrowed from
  [release-hub](https://github.com/AshikNesin/release-hub).

## Build order

Twelve milestones, M0 to M11, listed in
[docs/DESIGN.md](docs/DESIGN.md#16-build-plan). All are built.
