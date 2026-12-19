# 0044. Join the tailnet with an embedded tsnet node

- Status: Accepted (amends 0013)
- Date: 2026-12-19
- Learn: [12 Security](../../learn/12-security.md), section "The tailnet"

## Context

The gateway runs on a server behind a reverse proxy, reachable from the
internet with a key. The owner's own machines (laptop, phone, CI runners) are
on a Tailscale network (a tailnet: a private network of the owner's devices,
with addresses in 100.64.0.0/10 and names under `<tailnet>.ts.net`). Reaching
the gateway over the tailnet means no public exposure for those calls, and
lets the gateway know which machine is calling (ADR-0045).

Running `tailscaled` next to the gateway in the container needs a TUN device
or a SOCKS proxy, extra capabilities and a second process to supervise.
Tailscale's `tsnet` package runs a whole tailnet node inside a Go program, in
user space: the program gets its own machine name and address and listens on
the tailnet like on any network.

## Decision

The binary embeds a tsnet node (`internal/tailnet`), off unless turned on by
`TINY_AIGW_TAILSCALE=1` (`-tailscale`) or Settings > Tailnet.

- Machine name `tiny-ai-gateway` (`TINY_AIGW_TAILSCALE_HOSTNAME`), state in
  `tailscale/` next to the database (`/data/tailscale` in Docker;
  `TINY_AIGW_TAILSCALE_DIR`), so it stays the same machine across restarts.
- Login with `TS_AUTHKEY`, or a login link printed in the log and shown on
  Settings > Tailnet.
- The same handler as the public port is served on the tailnet on port 80,
  and on 443 with a Let's Encrypt certificate when the tailnet has MagicDNS
  and HTTPS certificates turned on.
- tsnet's log upload to Tailscale is turned off (`TS_NO_LOGS_NO_SUPPORT`).

This adds `tailscale.com` to the allowed dependencies of ADR-0013. It needs
Go 1.27.

## Alternatives considered

- **tailscaled in the container, or on the host.** Works without code, but
  needs a TUN device or a userspace proxy, more privileges, and the gateway
  cannot ask who a caller is without talking to the daemon's socket.
- **Tailscale Serve or Funnel on the host.** Proxies to the public port: no
  machine identity reaches the gateway, so no keyless access (ADR-0045).
- **WireGuard or another VPN.** More setup, and no identity service.

## Consequences

- The binary grows from about 18 MB to about 32 MB (`-s -w`, darwin/arm64;
  33.7 MB for linux/amd64), and `go.mod` gains tsnet's dependency tree. None
  of it runs unless the node is turned on.
- The node keeps a long-lived connection to Tailscale's coordination server
  while on.
- Turning the node on or off on the admin page takes effect at once; the
  environment variable forces it on.

## Revisit when

tsnet's footprint becomes a problem for the build or the image, or the owner
moves off Tailscale.
