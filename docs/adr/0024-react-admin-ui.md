# 0024. The admin UI is a React app built like release-hub's, embedded in the binary

- Status: Accepted (amended by 0049)
- Date: 2026-12-07
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md)
- Supersedes: [0017](0017-vanilla-admin-page.md)

## Context

ADR-0017 chose one HTML file with plain JavaScript for an admin page of four
tables. Since then the page grew into the main way to set the gateway up:
providers with presets and key lines, models with prices and a Test button,
routes with weights and fallbacks, settings, a first-run checklist, sign-in.
The file passed 700 lines of hand-built DOM code, which is the signal 0017
named for revisiting it.

The owner also runs release-hub, whose UI is a React app built from the
groot kit, and asked for the same here: one look, one set of components and
one way of building pages across their projects.

## Decision

The admin UI lives in `web/` and copies release-hub's `web/` setup:

- React 19, Vite, Tailwind CSS 4, React Router and TanStack Query (React
  Query), with forms in react-hook-form and zod.
- The groot UI kit and shell (`web/vendor/groot/`) vendored unchanged, synced
  with `web/scripts/sync-groot.sh`. Two files are overridden, as in
  release-hub: `shell/src/store/auth.ts` (here: the admin token, no
  sessions) and `shell/src/pages/settings/sections.tsx`.
- pnpm installs it; `make web` builds it into `web/dist`; `web/embed.go`
  embeds `web/dist` with `go:embed`; `internal/server/spa.go` serves it on
  the admin port for every path the route table does not claim.
- The Go side is unchanged: the admin JSON API stays as it was
  (`/api/...`, `{"error": "..."}`). `web/src/lib/api.ts` calls it and turns
  refusals into the shell's `ApiError`, so the shell's error wording works.

The JavaScript dependencies are build-time only. None of them is in the Go
binary as code that runs on the server, so ADR-0013 (standard library first
on the request path) still holds.

## Alternatives considered

- **Keep the single HTML file (ADR-0017).** No toolchain, but every new
  screen is more hand-written DOM code, it looks unlike the owner's other
  tools, and nothing is shared with release-hub.
- **The same groot look in plain JavaScript.** The groot components are
  React; rewriting them would be a second kit to maintain.
- **A lighter framework (Preact, htmx, Lit).** Smaller, but different from
  release-hub, which is the point of the change.
- **Serve the UI separately (its own container or a CDN).** Two things to
  deploy, and the admin port would need CORS. One binary is a goal (PRD).

## Consequences

- Building from source needs Node 22 and pnpm, besides Go. The Dockerfile
  has a `ui` stage, so `docker build` still needs nothing installed.
- `go build` alone still works: without a UI build, `web/dist` holds only
  `.gitkeep` and the admin port shows a page saying to run `make build`.
  The API, the CLI and the gateway itself do not depend on the UI.
- The UI is about 300 KB of JavaScript (gzipped) instead of one 40 KB HTML file.
  It loads once and is cached forever: Vite names each file by a hash of its
  content.
- The page is served with a strict Content-Security-Policy (scripts only
  from the gateway itself, no eval).
- The JavaScript dependencies need updating from time to time; pnpm waits a
  day before taking a new release (`minimumReleaseAge`), as release-hub does.
- Screens are now small React components over shared building blocks
  (`TableCard`, `ConfigDialog`), which is easier to read than the DOM code.

## Revisit when

The groot kit stops being used in the owner's other projects, or the
JavaScript toolchain costs more upkeep than the screens it builds.

## Later notes

- 2026-12-20: the vendored groot UI now comes from groot-go and is kept in
  step with `make groot-sync`; `web/scripts/sync-groot.sh` is gone, and the
  two overrides are listed in `.groot/boilerplate-sync.json`
  ([ADR-0049](0049-adopt-groot-go.md)).
