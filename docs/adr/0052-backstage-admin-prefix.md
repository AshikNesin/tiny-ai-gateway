# 0052. Rename the admin route prefix from `/admin/` to `/backstage/`

- Status: Accepted (amends 0026)
- Date: 2026-12-24
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md)

## Context

ADR-0026 put the admin API, UI, metrics, and profiler under `/admin/` on the
same port as LLM traffic. The owner prefers `/backstage/` as a clearer, more
distinctive route prefix for the operator console and its endpoints.

## Decision

Rename the admin route prefix from `/admin/` to `/backstage/`:

- `Server.Handler` mounts `adminHandler()` at `/backstage/` via
  `http.StripPrefix("/backstage", ...)`.
- `GET /` and `GET /backstage` redirect to `/backstage/`.
- `backstage` replaces `admin` in `reservedNames` (`v1`, `health`,
  `backstage`) so passthrough routes never collide with it.
- The React UI builds with Vite `base: "/backstage/"`, React Router
  `basename="/backstage"`, and calls `/backstage/api/...`.
- Prometheus metrics move to `/backstage/metrics` and pprof to
  `/backstage/debug/pprof/`.

## Alternatives considered

- **Keep `/admin/` and add a redirect from `/backstage/`.** Maintains two
  prefixes and reserves two provider names unnecessarily.
- **Keep `/admin/` as-is.** Less aligned with the owner's preferred naming.

## Consequences

- Existing bookmarks to `/admin/` and Prometheus scrape configs pointing at
  `/admin/metrics` should be updated to `/backstage/` and
  `/backstage/metrics`.
- `GET /` continues to redirect automatically to `/backstage/`.
