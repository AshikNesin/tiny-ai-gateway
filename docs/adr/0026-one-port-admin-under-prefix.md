# 0026. One port; the admin side lives under `/admin/`

- Status: Accepted (amended by 0052: prefix renamed to `/backstage/`)
- Date: 2026-12-11
- Learn: [12 Security](../../learn/12-security.md), [14 The admin UI](../../learn/14-the-admin-ui.md)
- Supersedes: [0014](0014-two-listeners.md)

## Context

ADR-0014 put the admin API, the admin UI, metrics and the profiler on a
second listener bound to `127.0.0.1:8081`. Since then the admin page became
the main way to set the gateway up (ADR-0021, ADR-0024), and the second port
is friction everywhere: a second proxy rule or an SSH tunnel to reach the
page, two ports in Docker, a dev server that must know which port is which,
and setup snippets that guess the data port's address. The owner asked for
one listener with everything admin under `/admin`.

ADR-0014's "Revisit when" named this case: deployment friction outweighing
the safety margin.

## Decision

The gateway listens on one address (`TINY_AIGW_ADDR`, default `:8080`).
`Server.Handler` is the one route table:

- `/v1/*`, `/health` and `/{provider}/*` as before.
- `/admin/` is handed to the admin route table with the prefix cut off
  (`http.StripPrefix`), so the admin code still reads `/api/keys`,
  `/metrics`, `/debug/pprof/`. Seen from outside they are
  `/admin/api/...`, `/admin/metrics`, `/admin/debug/pprof/`, and every
  other `/admin/...` path is the UI.
- `/admin` and `/` redirect to `/admin/`.
- `admin` joins `v1` and `health` as a reserved provider name.

`--admin-addr` and `TINY_AIGW_ADMIN_ADDR` are gone. The UI is built with
Vite's `base: "/admin/"`, React Router's `basename="/admin"`, and calls the
API at `/admin/api/...`. Its setup snippets use the page's own origin, which
is now the gateway's address, so `Options.PublicURL` is gone too.

Authentication is unchanged, with one addition. With `TINY_AIGW_ADMIN_TOKEN`
set, the API, metrics and profiler need it. Without it they answer only
requests from this machine: loopback address, loopback `Host` header, and
now also **no `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host` or
`X-Real-IP` header**. A reverse proxy on the same machine connects from
loopback, so without that check it would carry the whole internet past the
loopback rule.

## Alternatives considered

- **Keep two listeners (ADR-0014).** Safe by default, but the friction above
  is paid by every install, and the admin side is behind its own auth
  anyway.
- **One port, admin at the root (`/api/...`, UI at `/`).** Shorter paths,
  but the UI's client-side routes (`/keys`, `/models`) would collide with
  passthrough provider names, and there would be no single prefix a reverse
  proxy can block.
- **One port, but metrics and profiler still on a private second port.**
  ADR-0014's own suggestion. Keeps the heap dump off the public port, but
  brings back the second listener this change removes. All three are behind
  the same token instead; a proxy can still refuse `/admin/debug/` if wanted.

## Consequences

- One port to publish, proxy and document. The page works at
  `https://gateway.example/admin/` with no extra proxy rule.
- The admin API is now reachable wherever the LLM API is. Its safety rests on
  the admin token: set a long random `TINY_AIGW_ADMIN_TOKEN` on any gateway
  other people can reach. Without one, the loopback rules above hold.
- A reverse proxy that strips forwarding headers and rewrites `Host` to
  `127.0.0.1` would still look local. That is a deliberately odd setup; the
  startup warning says the token is not set.
- A proxy can block the whole admin side with one rule on `/admin/`.
- Existing installs: bookmarks to `:8081` and Prometheus scrape configs for
  `:8081/metrics` need the new paths. `TINY_AIGW_ADMIN_ADDR` is ignored.
- The admin side now shares the data server's timeouts and header limit
  (no `WriteTimeout`, 64 KB headers). pprof's 30-second profile still works.

## Revisit when

The admin side needs a different kind of login (sessions, SSO), or an
operator needs the profiler unreachable from the public port.
