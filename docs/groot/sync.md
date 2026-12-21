# Syncing with groot-go

Every project built on groot-go carries the sync tool in `.groot/` (a
stdlib-only Go program, run as `go run ./.groot <command>` or through the
`groot-*` make targets in `groot.mk`). It pulls groot-go's changes into the
project, and sends the project's groot/ fixes back to groot-go.

## What is synced

`.groot/patterns.go` owns the lists. In short:

| Synced (groot-go owns)                | App-owned (never touched)          |
| ------------------------------------- | ---------------------------------- |
| `groot/**` — groot's packages in Go     | `app/**`, `cmd/**`                 |
| `.groot/**` — this tool               | `web/src/**`, `web/index.html`     |
| `web/vendor/groot/**` — groot's UI    | `Makefile`, `Dockerfile`, `README.md` |
| `web/embed.go`, `web/tsconfig.groot.json`, `web/vite.groot.ts` (aliases for the vendored UI), `groot.mk` | `go.mod`/`go.sum`, `web/package.json` (merged, see below) |
| `docs/groot/**`                       |                                    |
| `.github/workflows/groot-sync.yml`    |                                    |

A path a project wants to keep its own goes in
`.groot/boilerplate-sync.json` → `additional_exclusions` (globs).

`go.mod` is merged, not copied: groot-go's `go` version and direct
requirements are raised in the project when newer, then `go mod tidy` runs.
`web/package.json` dependencies are merged three ways per package, so a
version the project chose is kept unless groot-go changed it too.

Kit imports name groot-go's module path; sync rewrites them to the
project's module on the way in, and `upstream` rewrites them back.

## Commands

| Command                              | Does                                                                     |
| ------------------------------------ | ------------------------------------------------------------------------ |
| `make groot-check`                   | Dry run: writes `.groot/sync-report.json` and prints what would change   |
| `make groot-sync`                    | Three-way merge from the last synced commit; conflicts get diff3 markers |
| `go run ./.groot sync -skip-conflicts` | Clean changes only; conflicts are recorded for later (CI uses this)    |
| `make groot-resolve`                 | Hands each conflict to a coding agent (`pi`, or `$GROOT_RESOLVE_CMD`), checks the result has no markers and that `go build ./...` passes |
| `make groot-upstream`                | Opens a pull request on groot-go with the groot/ files you changed          |
| `make groot-version`                 | The groot-go version and commit this project is on                       |

Sync reads groot-go from `-from <dir>` or `$GROOT_GO_DIR`, else
`~/Code/groot-go` when it is a clean checkout of the right repository
(fast-forwarded first), else a fresh clone into a temp directory.

Sync refuses to overwrite a file with uncommitted changes; commit first or
pass `-force`. It records where it got to in `.groot/boilerplate-sync.json`
(written last, so an interrupted sync can be run again).

### Conflicts

A conflict is written with `<<<<<<<`, `|||||||` (the last synced version)
and `>>>>>>>` markers and listed in `.groot/needs-review/manifest.json`. A
file with markers is left alone by later syncs until it is resolved. A
conflict skipped with `-skip-conflicts` keeps its base in the manifest, so a
later `sync` or `resolve` merges it again from the right point.

### Sending fixes upstream

`make groot-upstream` finds the synced files you changed since the last
sync, merges each onto groot-go's current head, and pushes a branch
`upstream/<project>/<timestamp>` to groot-go with a pull request (`gh`), or
prints a compare URL. `-dry-run` lists, `-all` takes every clean file,
`-file <path>` picks some, `-no-pr` only pushes. A file changed on both
sides is not offered: sync and resolve it first.

## Starting and adopting

- New project: clone groot-go, then
  `go run ./.groot init -module github.com/you/app [-name app]`. It renames
  the module and the command, removes template-only files and starts a
  fresh git history with the sync config pointing at the clone's commit.
- Existing Go project: from a groot-go checkout,
  `go run ./.groot adopt -project ../myapp [-exclude 'web/vendor/groot/shell/src/store/auth.ts' …]`.
  It copies the synced files the project lacks, keeps the ones it already
  has (they show up as local changes), merges `go.mod` and
  `web/package.json`, and writes the sync config.

## CI

`.github/workflows/groot-sync.yml` runs `check`, then
`sync -skip-conflicts`, twice a day and opens a pull request listing what
changed and any conflicts to resolve locally.
