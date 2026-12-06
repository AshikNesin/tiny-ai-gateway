# 0016. Hand-written SQL instead of sqlc

- Status: Accepted
- Date: 2026-12-06
- Learn: [09 Usage and cost](../../learn/09-usage-and-cost.md)

## Context

release-hub generates its query code with sqlc, and AGENTS.md copied that
rule. This gateway has about ten queries in two files (`db/keys.go`,
`db/requests.go`). One of them builds its `GROUP BY` column from a fixed map,
which sqlc cannot express without one query per grouping.

## Decision

Write the queries by hand with `database/sql`, next to the types they fill.
Every query uses `?` placeholders; the one dynamic part (the grouping column)
is chosen from a fixed map, never taken from input.

## Alternatives considered

- **sqlc, as in release-hub.** Type-checked queries and generated scanning
  code. Lost because it adds a build step, a generated directory and a tool
  to learn, for ten queries the owner can read in one sitting, and it cannot
  express the usage summary's grouping without duplication.
- **An ORM.** Hides the SQL that the owner wants to understand, and is a
  runtime dependency (ADR-0013).

## Consequences

- No generated code: what runs is what is in the file.
- A typo in a column name is found by the tests (`db/db_test.go`, the server
  tests), not by a code generator.

## Revisit when

The number of queries passes about thirty, or a query bug reaches a release
that a generator would have caught.
