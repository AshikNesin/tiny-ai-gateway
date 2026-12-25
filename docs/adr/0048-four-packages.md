# 0048. Four packages: llm, store, gateway, tailnet

- Status: Accepted (amends 0037; amended by 0049)
- Date: 2026-12-19
- Learn: [00 Start here](../../learn/00-start-here.md), section "Where things live"

## Context

The code had grown to fourteen packages under `internal/` plus `db/`. Many were a
single file or two (`secret`, `auth`, `limits`, `usage`, `sse`, `upstream`,
`reliability`), and a change to the request path usually touched five of
them, with exported names that existed only to cross package lines. Reading
the request path meant jumping between packages that could not be
understood alone.

## Decision

Four packages, each a real boundary:

| Package | Holds | Imports |
| --- | --- | --- |
| `internal/llm` | Wire formats and provider adapters: the canonical types, OpenAI and Anthropic client formats, the OpenAI-compatible, Anthropic and Gemini adapters, the SSE reader, the SSRF-safe HTTP client and timeouts | nothing else from this module |
| `internal/store` | SQLite: open, migrations (`internal/store/migrations/NNN-name.sql`), hand-written queries | nothing else from this module |
| `internal/gateway` | Everything the gateway decides: config and snapshot, provider key sealing, virtual keys, limits and spend, provider health, the request path, the request log, the admin API, keyless tailnet access | `llm`, `store`, `pricing` |
| `internal/tailnet` | The tsnet node (ADR-0044) | `gateway` (for its types) |

`internal/pricing` and `internal/mockllm` stay as they were. ADR-0037's rule
stands (one home per shared rule); the homes are now in `internal/gateway`:
`LoadConfig`, `CompileSnapshot`, `ImportConfig` (`config_store.go`),
`CreateKey` (`keys_create.go`), `Server.send` (`send.go`), `call.settle`
(`call.go`).

## Alternatives considered

- **Keep the packages.** Fine-grained, but most boundaries were not real:
  the pieces only ever ran together.
- **One package for everything.** Wire formats are a real boundary (they
  know nothing of keys or SQLite) and are the most tested code; keeping them
  apart keeps that true.

## Consequences

- Fewer exported names; internal helpers are lower-case again.
- `internal/gateway` is large (about 30 files). Files are named by concept
  (`keys.go`, `health.go`, `recorder.go`, `tailnet.go`) to stay findable.
- Paths in older ADRs and journal entries point at the old packages; they are
  history and stay as written.

## Revisit when

A piece of `internal/gateway` is used on its own elsewhere, or a file there
grows past what one sitting can read.

## Later notes

- 2026-12-20: `internal/gateway` also imports `kit/spa`, synced from
  groot-go, to serve the admin UI. `internal/store` still imports nothing
  else from this module, so it keeps its own migrations rather than
  `kit/sqlitedb` ([ADR-0049](0049-adopt-groot-go.md)).
- 2026-12-21: groot-go 0.3.0 renamed those packages `groot/core/spa` and
  `groot/core/sqlitedb`.


## Later note (2026-12-26, ADR-0054)

ADR-0054 adds a fifth package, `internal/worker` (the Antigravity ACP
worker), and `cmd/tiny-ai-worker`. It imports only `internal/llm` and the
standard library; `internal/llm` and `internal/store` keep their rule of
importing nothing else from this module, and the gateway does not import
`internal/worker`.
