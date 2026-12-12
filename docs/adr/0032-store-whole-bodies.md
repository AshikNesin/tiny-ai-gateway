# 0032. Store bodies whole: the request always, the response up to 32 MiB

- Status: Accepted (amends 0028)
- Date: 2026-12-12
- Learn: [10 Observability](../../learn/10-observability.md#storing-bodies-opt-in)

## Context

ADR-0028 cut each stored body at 256 KiB. Its "revisit when" was: "the
256 KiB cap cuts most stored agent prompts". It does. A coding agent resends
its whole conversation every turn: 100K input tokens is about 400 KB of
JSON, so the owner's agent prompts were stored cut, no longer valid JSON,
and could not be read as a conversation, which is the reason to store them.

The cap had three jobs: bound the memory a stored request holds while in
flight, bound the body bytes waiting in the usage queue, and limit disk.

## Decision

- **The request is stored whole.** No cap of its own: the handler already
  holds the whole body in memory to route it, and the key's
  `max_body_bytes` (25 MiB unless set) caps it on the way in. Storing it
  adds one copy, at the end of the request.
- **The response is stored whole up to 32 MiB** (`maxStoredResponse`).
  Nothing else limits a response, so this is the only bound on the copy
  held while it streams. A model's reply never comes near it; it guards
  against a runaway stream. Past it, the rest is cut and
  `response_truncated` is set, as before.
- **The body queue limit rises from 32 MiB to 256 MiB**
  (`usage.Options.BodyQueueBytes`), so a few large prompts arriving
  together are not dropped. Over it, bodies are still dropped and counted,
  and their rows kept (ADR-0011).

## Alternatives considered

- **No limit at all.** Simplest, but breaks the rule that every buffer has
  a limit (ADR-0011): one endless stream could use all memory.
- **A setting for the cap.** More control, but one more knob nobody would
  turn: the request is already bounded by `max_body_bytes`, and the
  response bound is a safety net, not a choice.
- **Compress bodies in SQLite.** Agent prompts repeat and compress 5-10x;
  worth doing, but it is a separate change (a format flag, decompression on
  read) and does not change what is kept.

## Consequences

- Agent prompts are readable as conversations and filterable as JSON.
- Disk grows faster. An agent making 2,000 calls a day at 400 KB stores
  about 800 MB a day: 5.6 GB at the default 7 days. `body_retention_days`
  is the lever.
- Worst-case memory for bodies waiting to be written is 256 MiB, up from
  32 MiB; for one in-flight stored response, 32 MiB.
- Bodies stored before this change stay cut; the page still says so.

## Revisit when

The database grows faster than the owner wants to keep: then compress
bodies, or store only the newest turn of a conversation.
