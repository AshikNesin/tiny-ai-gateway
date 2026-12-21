# 0049. Take the groot UI and the SPA handler from groot-go, kept in step by its sync tool

- Status: Accepted (amends 0024 and 0048)
- Date: 2026-12-20
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section "Staying in step with groot-go"

## Context

The admin UI is built from groot's React kit and shell, vendored into
`web/vendor/groot/` (ADR-0024). Until now `web/scripts/sync-groot.sh` copied
them from a groot checkout by hand. Nothing recorded which groot version the
copy came from beyond a `VERSION` line, nothing merged: the script deleted
and recopied, and the two files the gateway overrides were listed only in
the script. The copy had fallen three groot versions behind (3.3.0 against
3.6.0).

groot-go is the owner's Go twin of groot: the same React UI vendored the
same way, plus a small Go kit (`kit/`: SPA serving, SQLite and migrations,
JSON helpers, auth, jobs and more) and a sync tool (`.groot/`, standard
library only) that three-way merges groot-go's changes into a project
(`make groot-sync`) and sends a project's fixes back (`make groot-upstream`).
Every Go app of the owner's is meant to share it.

## Decision

Adopt groot-go: the project carries groot-go's synced files (`kit/**`,
`.groot/**`, `web/vendor/groot/**`, `web/embed.go`, `web/tsconfig.groot.json`,
`web/vite.groot.ts`, `groot.mk`, `docs/groot/**`,
`.github/workflows/groot-sync.yml`) and keeps them in step with
`make groot-sync`. `.groot/patterns.go` owns that list.

- **The UI.** `web/vendor/groot/` now comes from groot-go (groot 3.6.0) and
  is updated by `make groot-sync`; `web/scripts/sync-groot.sh` is removed.
  The two overrides stay the gateway's own, listed in
  `.groot/boilerplate-sync.json` (`additional_exclusions`):
  `shell/src/store/auth.ts` (the admin token, no sessions) and
  `shell/src/pages/settings/sections.tsx` (no groot default sections).
  `auth.ts` gained what the newer shell reads from it (`isAdmin`, `setup`,
  `loginWithPasskey`); the last two only refuse, since the gateway never
  shows groot's sign-in pages.
- **The SPA handler.** `internal/gateway/spa.go` serves the UI with
  `kit/spa`, passing the gateway's own CSP and "not built" page. The headers,
  caching and fallbacks are the ones it had; the one addition is an `Allow:
  GET, HEAD` header on the 405 that a `POST` to a UI path gets.
- **Not the store.** `internal/store` keeps its own `Open` and migrations.
  ADR-0048 says `internal/store` imports nothing else from this module, and
  `kit/sqlitedb` is in this module once synced. The two do the same thing
  (the same pragmas on the DSN, numbered files, the `migrations` table, one
  transaction per file), so nothing is lost by waiting.
- **Nothing else from the kit is used.** The gateway's admin API is plain
  JSON, not groot's `/api/v1` envelope, and its auth is a token, not
  accounts; `kit/api`, `kit/auth`, `kit/mcp` and the rest are not imported.
  They still build and are tested with `go test ./...`, because they sit in
  the module.
- **Dependencies.** No Go module is added: the kit needs only the standard
  library and `modernc.org/sqlite`, which the gateway already has (ADR-0013).
  The newer UI is built on Base UI (`@base-ui/react`, pinned to 1.9.0) and
  TypeScript 7; groot-go's merge also added the packages the rest of its
  vendored UI imports (CodeMirror, `@simplewebauthn/browser`, `nuqs`,
  `console-feed`, `drizzle-orm` for types). They are build-time only and are
  bundled only if the gateway's pages import them.
- **Make.** The Makefile sets `APP := tiny-ai-gateway` and includes
  `groot.mk`, which now provides `web`, `web-dev` and the `groot-*` targets.
  `make test` means what it did: `go vet ./...` and `go test ./...`.

## Alternatives considered

- **Keep `sync-groot.sh`.** It works, but every update is a full recopy
  that a person diffs by hand, and fixes made here never reach groot. The
  sync tool merges, records the base it merged from, and can send fixes back.
- **Switch the store to `kit/sqlitedb` now.** It would break ADR-0048's rule
  that `internal/store` imports nothing else from this module, for a package
  that does what `store.go` already does. If the rule changes, the switch is
  small: create the `migrations` table with the gateway's own definition
  first (its `executed_at` is an ISO text stamp, the kit's a SQL timestamp),
  then call `sqlitedb.Migrate`.
- **Exclude the parts of the kit the gateway does not use.** Possible with
  `additional_exclusions`, but then a later sync cannot bring them in when
  they are wanted, and the kit is cheap to carry: it adds no Go module.
- **Keep the old vendored UI files as overrides.** They were unmodified
  groot 3.3.0 copies; keeping them would freeze the UI and make every sync
  a conflict.

## Consequences

- `make groot-sync` updates the kit, the UI and the make targets in one
  three-way merge; `make groot-upstream` offers kit and UI fixes back to
  groot-go.
- Files under `kit/` and `web/vendor/groot/` are not edited here except to
  send the change upstream; the two overrides are the exception.
- The module has about fifty more Go files in `kit/` (and the sync tool's in
  `.groot/`) that the gateway does not run, and `go test ./...` takes a
  little longer.
- The UI moved from Radix to Base UI: `asChild` became `render={...}` in
  five files and `onCloseAutoFocus` became `finalFocus`.
  `src/components/RequestDetail.tsx` still uses `radix-ui` directly.

## Revisit when

`internal/store` may import from the module (ADR-0048 changes), so
`kit/sqlitedb` can replace `store.go`'s migrate; or a groot-go sync keeps
conflicting with the two overrides, which would mean the gateway should run
groot's auth or stop using the shell.

## Later notes

- 2026-12-21: groot-go 0.3.0 moved `kit/` to `groot/`, laid out like groot's
  workspace: `kit/spa` is now `groot/core/spa` and `kit/sqlitedb` is
  `groot/core/sqlitedb`. The decision is unchanged.
