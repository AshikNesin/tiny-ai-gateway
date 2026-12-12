# 0034. Compress stored bodies with gzip, on the writer

- Status: Accepted
- Date: 2026-12-12
- Learn: [10 Observability](../../learn/10-observability.md#storing-bodies-opt-in)

## Context

Since ADR-0032 bodies are stored whole. A coding agent resends its whole
conversation every turn, so its prompts are hundreds of kilobytes each:
2,000 calls a day at 400 KB is 800 MB a day, 5.6 GB at the default 7-day
retention. The owner asked to keep everything, but in less space.

Bodies are text that compresses well. Measured on a 453 KB agent-style
prompt (this repository's Go source and course as tool results) and its
76 KB streamed reply:

| | Stored before | gzip (default level) |
| --- | --- | --- |
| request | 453 KB | 122 KB (3.7x), about 3 ms |
| streamed response | 76 KB | 1.4 KB (53x) |

A stream shrinks most because every event repeats the same JSON wrapper
(`id`, `object`, `model`, `created`) around a few characters of text.

## Decision

- `db.WriteBatch` gzip-compresses each stored request and response
  (`compress/gzip`, default level) and marks the row `encoding = 'gzip'`
  (migration 005). `db.RequestBody` decompresses; callers, the admin API
  and the UI see plain text as before.
- Compression runs where the row is written: the usage writer goroutine,
  never the request path (ADR-0011). The queue still holds plain text,
  and its byte limit (ADR-0032) still counts plain bytes.
- Rows written before the migration keep `encoding = ''` and are read as
  plain text. They are not rewritten; retention removes them within days.
- A read never expands one body past 64 MiB (`maxBodyText`), more than the
  gateway ever writes, so a damaged row cannot make a read allocate
  without limit.

## Alternatives considered

- **zstd.** Compresses better and faster than gzip, and with a shared
  dictionary would do better still on small bodies. But Go's standard
  library has no zstd, so it would be the project's first compression
  dependency (ADR-0013), for a gain of maybe a third over gzip.
- **Store each conversation once, and only the new turns per request.**
  The biggest possible saving for agents (each prompt is the previous one
  plus a few messages), but it needs to match requests into conversations,
  store chunks by content hash, and rebuild a body from pieces on read. A
  real project; revisit if gzip is not enough.
- **Compress in the request handler.** Would make the queue smaller, but
  puts CPU work on the request path, which ADR-0011 rules out.
- **SQLite-level compression** (a compressing VFS or extension). Not
  available in `modernc.org/sqlite` without cgo or a custom build.
- **Lower retention instead.** Still available, and still the lever for
  disk, but it throws data away; compression keeps it.

## Consequences

- Stored bodies take about a quarter of the space for prompts and a
  fiftieth for streamed replies.
- The writer spends a few milliseconds of CPU per large body.
- `request_bodies` cannot be read with plain `sqlite3` any more; use the
  admin API (`GET /admin/api/requests/{id}/body`).
- Deleted rows free pages inside the file that SQLite reuses; the file
  itself does not shrink unless vacuumed.

## Revisit when

Disk is still the limit after compression: then store conversations once
and requests as their new turns, or move to zstd with a dictionary.
