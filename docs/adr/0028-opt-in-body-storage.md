# 0028. Store request and response bodies only for keys that opt in

- Status: Accepted (point 3 and the queue limit amended by 0032)
- Date: 2026-12-12
- Learn: [10 Observability](../../learn/10-observability.md#storing-bodies-opt-in)

## Context

The request log records what happened to a request (model, status, tokens,
cost, timings) but never what was said. That was a privacy rule from the
start: the PRD's privacy row reads "Prompts and responses are not stored
unless a key opts in", and F29 (opt-in, size-capped, short-retention body
storage) was planned for after v1.

Without bodies, some questions cannot be answered: why did an app get a bad
answer, what prompt did a tool actually send, what did the stream look like
when it was cut. The owner asked for bodies to be logged, with a per-key
opt-in.

Bodies are different from log rows in three ways. They are private (a
prompt can hold anything). They are large (an agent's prompt can be
hundreds of kilobytes; a row is a few hundred bytes). And on a stream, the
response does not exist in one piece anywhere in the gateway: it passes
through event by event.

## Decision

1. **Off by default, per key.** `api_keys.log_bodies` (migration 004). It is
   set when a key is created (admin page, `keys create -log-bodies`) or
   changed later (`PATCH /admin/api/keys/{id}`, `keys bodies <id> on|off`).
   Turning it on in the UI asks for confirmation.
2. **What is stored is what the client saw.** The request body as the
   client sent it (before the gateway adds `stream_options` or translates
   it), and the bytes the gateway wrote back, captured by wrapping the
   `http.ResponseWriter` right after authentication (`bodyCapture` in
   `internal/server/bodies.go`). One wrapper covers unified and passthrough,
   streams and errors. The upstream request in a provider's format is not
   stored.
3. **Capped.** Each side is cut at 256 KiB (`maxStoredBody`) and marked
   `request_truncated` / `response_truncated`.
4. **Its own table, its own retention.** `request_bodies`, keyed by request
   id, pruned after `defaults.body_retention_days` (default 7, never longer
   than the request log), checked hourly.
5. **Same queue rules as ADR-0011.** Bodies ride with their row through the
   usage queue and are written in the same transaction. The queue also has a
   limit in bytes for bodies (`BodyQueueBytes`, 32 MiB): over it, the body
   is dropped and counted (`tinygw_body_dropped_total`), the row is kept.
6. **Never on stdout.** Bodies go only to SQLite. The JSON log line is
   unchanged. Headers and keys are never stored.
7. **Read through the admin API only.** `GET /admin/api/requests/{id}/body`,
   behind the admin token; the Requests page shows a "Body" button for rows
   that have one.

## Alternatives considered

- **Store bodies for every key.** Simplest to use, but makes the gateway a
  store of every prompt by default, which the PRD rules out.
- **A gateway-wide switch.** One setting instead of one per key, but an
  owner who wants to debug one app would record all of them.
- **Store the upstream request and response.** Shows what the provider
  saw, but on the unified API that is a translated payload the client never
  wrote, and a stream would have to be captured before translation. The
  client's view answers "what did my app send and get", which is the usual
  question; passthrough is the same either way.
- **Write bodies to files instead of SQLite.** Keeps the database small, but
  adds a second store to prune, back up and secure. SQLite with a short
  retention is enough for a single-operator gateway.
- **Uncapped bodies.** Complete, but a few large requests could fill the
  queue and the disk.

## Consequences

- An opted-in request holds up to 256 KiB more memory while in flight (the
  response copy), on top of its request body. The PRD's per-stream memory
  target holds only for keys that do not store bodies.
- The database grows with stored bodies; the short retention bounds it.
- Anyone with the admin token can read stored prompts. The confirmation in
  the UI says so.
- A body may be lost under load (dropped from the queue); its row and spend
  never are.
- The rule in AGENTS.md ("never log prompts or responses") now has one
  exception: this table, for opted-in keys.

## Revisit when

The 256 KiB cap cuts most stored agent prompts, or the owner needs the
provider-side view of unified requests.
