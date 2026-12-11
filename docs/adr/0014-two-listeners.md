# 0014. Separate data and admin listeners

- Status: Superseded by [0026](0026-one-port-admin-under-prefix.md)
- Date: 2026-12-06
- Learn: [12 Security](../../learn/12-security.md)

## Context

The gateway serves two audiences. LLM clients need the data routes and are
often on the public internet. The operator needs the admin API, metrics and
the Go profiler, which expose usage data, internal state and heap contents.
release-hub serves everything on one port with per-route auth.

## Decision

Run two `http.Server`s in one process:

- **Data port** (default `:8080`): `/v1/*`, passthrough routes, `/health`.
- **Admin port** (default `127.0.0.1:8081`): `/admin/api/*`, the admin UI,
  `/metrics`, `/debug/pprof/*`.

The admin port binds to localhost unless configured otherwise and still
requires authentication.

## Alternatives considered

- **One port with auth on admin routes (release-hub's approach).** Simpler to
  deploy, but one routing or auth mistake exposes pprof or metrics to the
  internet. A separate listener makes the safe state the default: the reverse
  proxy simply never forwards to the admin port.
- **A separate admin binary.** Stronger isolation, but two processes sharing
  one SQLite file and one snapshot is more machinery than one operator needs.

## Consequences

- The public surface is small and easy to reason about.
- Reaching the UI needs a second proxy rule, a tunnel or a private network.
- Two servers to shut down gracefully.

## Revisit when

Deployment friction outweighs the safety margin. Then serve the UI on the data
port behind session auth and keep metrics and pprof private.

## Later notes

- 2026-12-06: the admin API is served at `/api/*` on the admin port (the port already separates it, so no `/admin` prefix), the page at `/`. The admin UI is a single HTML file ([ADR-0017](0017-vanilla-admin-page.md)).
