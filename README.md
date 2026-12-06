# tiny-ai-gateway

A small, self-hosted AI gateway in Go. One binary sits between every app I run
and every LLM provider I pay for. Apps hold a gateway-issued virtual key; the
gateway holds the real provider keys, forwards or translates each request,
streams the answer back, and records tokens, cost and latency in SQLite.

**Status: design phase.** There is no code yet. The documents below are the
plan, and they are written so that every decision can be understood from first
principles.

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
- Passthrough routes (`/anthropic/*`, `/openai/*`, `/gemini/*`) for native SDKs,
  and a unified OpenAI-compatible route (`/v1/chat/completions`) for everything.
- Virtual keys with model allowlists, rate limits and monthly budgets.
- Usage and cost for every request.
- Code conventions borrowed from
  [release-hub](https://github.com/AshikNesin/release-hub).

## Build order

Twelve milestones, M0 to M11, listed in
[docs/DESIGN.md](docs/DESIGN.md#16-build-plan). All real traffic can move onto
the gateway at the end of M2.
