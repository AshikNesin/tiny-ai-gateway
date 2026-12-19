# 0013. Standard library first; three allowed dependencies

- Status: Accepted (amended by 0044)
- Date: 2026-12-06

## Context

Every dependency is code the owner has not read, running in a process that
holds every provider key. Go's standard library already covers HTTP/1.1 and
HTTP/2 servers and clients, TLS, JSON, hashing, structured logging, fuzzing,
benchmarking and profiling.

## Decision

Code on the request path uses only the standard library. Three third-party
modules are allowed at runtime:

| Module | Used for | Why not the standard library |
| --- | --- | --- |
| `modernc.org/sqlite` | Storage | There is no SQLite in the standard library; this driver is pure Go |
| A YAML parser (`gopkg.in/yaml.v3` or successor) | Importing and exporting the config (ADR-0021) | No YAML in the standard library |
| `prometheus/client_golang` | `/metrics` | Histograms and the exposition format are fiddly to get right |

`sqlc` is used as a build-time tool. Adding any other dependency requires a
new ADR that says what it replaces and why writing it ourselves is worse.

## Alternatives considered

- **Use libraries freely (router, config loader, SSE client, rate limiter,
  breaker).** Faster to a first version, but each hides a concept this project
  exists to teach, and each widens the supply-chain surface.
- **Zero dependencies (JSON config, hand-written metrics).** Possible, but
  YAML comments are valuable in a config file and a hand-rolled Prometheus
  exposition is busywork with no learning value.

## Consequences

- More code to write: SSE parser, GCRA, breaker, retry budget. Each is small
  and each is a `learn/` chapter.
- Upgrades are rare and reviews are short.

## Revisit when

A candidate dependency is small, well understood, and replaces code that
keeps causing bugs. Known candidates: `gjson` for lazy field reads, `fsnotify`
for file watching.

## Later notes

- 2026-12-06: queries are written by hand; sqlc is not used ([ADR-0016](0016-hand-written-sql.md)).
