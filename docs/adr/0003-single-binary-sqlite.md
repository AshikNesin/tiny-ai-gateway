# 0003. One binary with SQLite; no Redis or Postgres

- Status: Accepted
- Date: 2026-12-06
- Learn: [09 Usage and cost](../../learn/09-usage-and-cost.md)

## Context

The gateway serves one operator on one server. It needs durable storage for
three things: virtual keys, a request log, and monthly spend. Most gateways
reach for Postgres for those and Redis for shared rate limits, which turns one
service into three.

## Decision

Run exactly one gateway process. Store durable state in one SQLite file, using
the pure-Go `modernc.org/sqlite` driver in WAL mode, with embedded numbered
migrations and sqlc, as release-hub does. Keep rate-limit and breaker state in
process memory. Do not support Redis or Postgres in v1.

## Alternatives considered

- **Postgres.** Needed only when several instances share state or the request
  log outgrows one file. Neither applies. It would add a service to run, back
  up and upgrade.
- **Redis for rate limits.** Needed only to share counters between instances.
  With one instance, an in-memory counter is exact and costs no network trip.
- **No database; keys in the YAML file.** Simplest, but then creating a key
  means editing a file and the request log has nowhere to live.
- **`mattn/go-sqlite3`.** Faster, but needs cgo, which complicates static
  builds and cross-compilation. The hot path never touches SQLite, so driver
  speed does not matter.

## Consequences

- Deploying is one container and one volume.
- Backups are one file (plus its WAL).
- The gateway cannot scale horizontally. A restart or crash is a short outage
  for all AI traffic.
- In-memory rate-limit state resets on restart. That is acceptable: buckets
  refill within a minute anyway. Spend does not reset; it is reloaded from
  SQLite.
- SQLite has one writer at a time. All writes go through one background
  goroutine (ADR-0011), which fits.

## Revisit when

A second instance is needed for availability, or the request log exceeds what
one SQLite file handles comfortably (tens of millions of rows).

## Later notes

- 2026-12-06: queries are written by hand; sqlc is not used ([ADR-0016](0016-hand-written-sql.md)).
