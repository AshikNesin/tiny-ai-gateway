# 0017. A single-file admin page in plain JavaScript

- Status: Superseded by [0024](0024-react-admin-ui.md)
- Date: 2026-12-06
- Learn: [10 Observability](../../learn/10-observability.md)

## Context

The design (section 15) planned an embedded React UI as in release-hub. The
admin page has four views: usage, keys, recent requests and the running
config. All four are tables over the admin JSON API.

## Decision

One HTML file, `internal/server/admin.html`, with plain JavaScript and no
build step, embedded with `go:embed` and served on the admin port. Values
from the API are inserted with `textContent` only, never as HTML.

## Alternatives considered

- **React with a bundler, as in release-hub.** A Node toolchain, a
  `node_modules` folder and a build step for four tables. Lost on size and on
  the owner having to learn and update it.
- **No UI, only the CLI and JSON API.** Usage is much easier to read as a
  table, and the page costs about 150 lines.

## Consequences

- `go build` is the whole build. The page works offline and has no
  dependencies to update.
- Richer views (charts, filters) will grow the file. If it passes a few
  hundred lines it becomes hard to read.

## Revisit when

The page needs charts or interactions that plain DOM code makes awkward.
