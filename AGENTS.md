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
  request without one, and a presented key is never replaced (ADR-0045).
- Never log provider keys, virtual key secrets, prompts or responses. The one
  exception is `request_bodies`, for keys that opted in (ADR-0028); bodies
  never go to stdout or slog.
- Prefer small, readable code over clever code. The owner reads every line.
- The admin UI in `web/` follows release-hub's `web/` (ADR-0024): React,
  the groot kit, React Query. Never edit `web/vendor/groot/` except the
  overrides listed in `web/scripts/sync-groot.sh`. Run `make web` after a UI
  change; `make test` covers the Go side, `pnpm --dir web typecheck` the UI.

## Working style

- The owner may write core pieces (interfaces, parsers) by hand. When asked to
  review, review; do not rewrite.
- Explain in plain words. Define a term the first time it appears and add it
  to `learn/glossary.md`.
