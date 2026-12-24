# Agent Instructions

tiny-ai-gateway: a self-hosted AI gateway in Go (standard-library `net/http`,
SQLite). The owner wants to understand every part of it from first principles,
so documentation is part of the work, not an afterthought.

## Read first

- `docs/PRD.md`: what and why. `docs/DESIGN.md`: how.
- `docs/adr/`: one file per decision. Do not contradict an accepted ADR
  silently: write a new ADR that supersedes it.
- `learn/`: the course that explains each concept. `learn/journal.md` is the
  log of every working session.

## Definition of done (ADR-0015)

A change is finished only when all of these are true:

1. Code and tests pass (`make test`, once the Makefile exists).
2. Every new concept the change introduces is explained in a `learn/` chapter:
   the problem, the idea, a worked example, where it lives in the code, and an
   experiment the owner can run.
3. Every decision with a real alternative has an ADR in `docs/adr/`.
4. `learn/journal.md` has a dated entry: what was done, why, what was learned,
   what is next.
5. `docs/DESIGN.md` still matches the code.

## Code rules

- Follow release-hub's conventions: `http.ServeMux` with method patterns, one
  route table, an `Options` struct injected into `New`, flags with environment
  overrides (`TINY_AIGW_*`), `modernc.org/sqlite`, numbered migrations in
  `internal/store/migrations/NNN-name.sql`, hand-written SQL (ADR-0016).
- Four packages (ADR-0048): `internal/llm` (wire formats), `internal/store`
  (SQLite), `internal/gateway` (everything the gateway decides),
  `internal/tailnet` (the tsnet node).
- Standard library first (ADR-0013). Adding a dependency needs an ADR.
- `internal/llm` and `internal/store` import nothing else from this module.
- Nothing on the request path may block on logging, metrics or SQLite
  (ADR-0011). Every buffer, queue and body has a size limit.
- The public port always needs a key; only the tailnet listener may run a
  request keyless, and a valid presented key still runs as that key while a
  blank or invalid key falls back to keyless when enabled (ADR-0045, ADR-0051).
- Never log provider keys, virtual key secrets, prompts or responses. The one
  exception is `request_bodies`, for keys that opted in (ADR-0028); bodies
  never go to stdout or slog.
- Prefer small, readable code over clever code. The owner reads every line.
- The admin UI in `web/` follows release-hub's `web/` (ADR-0024): React,
  the groot kit, React Query. Never edit `web/vendor/groot/` except the
  overrides listed in `.groot/boilerplate-sync.json` (see groot-go below).
  Run `make web` after a UI change; `make test` covers the Go side,
  `pnpm --dir web typecheck` the UI.

## groot-go

The project is built on groot-go, the owner's Go boilerplate (ADR-0049,
`docs/groot/sync.md`). Its sync tool keeps these paths in step with it
(`.groot/patterns.go` owns the list): `groot/`, `.groot/`, `web/vendor/groot/`,
`web/embed.go`, `web/tsconfig.groot.json`, `web/vite.groot.ts`, `groot.mk`,
`docs/groot/` and `.github/workflows/groot-sync.yml`. `go.mod` and
`web/package.json` are merged, not copied.

- `make groot-sync` pulls groot-go's changes (a three-way merge; conflicts
  get markers and are listed in `.groot/needs-review/`). `make groot-check`
  is the dry run.
- `make groot-upstream` sends fixes to synced files back to groot-go as a
  pull request.
- Do not edit `groot/` or `web/vendor/groot/` here except to send the change
  upstream. The two exceptions are the gateway's overrides, listed in
  `.groot/boilerplate-sync.json` (`additional_exclusions`):
  `web/vendor/groot/shell/src/store/auth.ts` (the admin token, no sessions)
  and `web/vendor/groot/shell/src/pages/settings/sections.tsx`.
- The gateway uses `groot/core/spa` only. `internal/store` keeps its own
  migrations, since it may not import `groot/core/sqlitedb` (the rule above);
  the rest of `groot/` is unused but still has to build and pass `go vet` and
  `go test`.

## Working style

- The owner may write core pieces (interfaces, parsers) by hand. When asked to
  review, review; do not rewrite.
- Explain in plain words. Define a term the first time it appears and add it
  to `learn/glossary.md`.
