# 0043. Machines in the gateway's tailnet may call without a key, proven by tailscaled

- Status: Accepted
- Date: 2026-12-19
- Learn: [16 Tailnet access](../../learn/16-tailnet-access.md)

## Context

The owner runs their own apps and agents on machines joined by Tailscale (a
tailnet). Each needs a virtual key today, which means creating, pasting and
rotating a secret for programs that already sit on a private network the
owner controls. The owner asked for keyless calls from the tailnet, and only
from their own tailnet, with addresses they can allow and deny. They also
asked that a request say which app sent it, the way OpenRouter's `X-Title`
does, and that the log keep the app and the machine.

The risk is letting in something that only looks like it is on the tailnet:
a spoofed header, a reverse proxy that forwards the internet from a tailnet
machine, a machine that another tailnet shared in, or an address in
Tailscale's range (100.64.0.0/10, the CGNAT range) that some other network
also uses.

## Decision

Keyless access is a gateway setting, `tailnet` (`key`, `allow`, `deny`),
stored with the other settings (ADR-0021) and edited on Settings › Tailnet.
It is off unless `key` names a virtual key.

A request that sends no key is served as that key only when all of these
hold:

1. It has no forwarding header (`Forwarded`, `X-Forwarded-For`,
   `X-Forwarded-Host`, `X-Real-IP`), the same rule as the admin page
   (ADR-0026).
2. The connection's own address (`RemoteAddr`, never a header) passes the
   deny list, then the allow list if there is one. Deny wins.
3. tailscaled, asked over its LocalAPI socket (`whois`), names a peer at
   that address.
4. That peer belongs to this tailnet: it was not shared in (`Sharer`), it is
   not a sharee's machine (`Hostinfo.ShareeNode`), and its name ends in this
   tailnet's MagicDNS suffix.

The key's allowlist, limits and budget apply as for any request; its row in
the request log has `client` set to the machine's name. A request that sends
a key, even a wrong one, is checked as a key and never falls back to keyless.
If tailscaled cannot be asked, keyless requests get 503 (the gateway's fault,
retryable), never a pass.

Every request may name its app in `X-App-Name`, the gateway's own,
descriptive header. OpenRouter's `X-OpenRouter-Title` and `X-Title` are read
next, in that order, so apps set up for OpenRouter are named without a
change; we add a name rather than rename theirs. The name is cleaned of control characters, cut to 100 characters
and stored in the request log's `app` column. The Overview groups by app and
by machine; the Requests page shows and filters both.

The LocalAPI client is about 200 lines of standard library (`net/http` over a
Unix socket). The socket path is `-tailscale-socket` /
`TINY_AIGW_TAILSCALE_SOCKET` (default `/var/run/tailscale/tailscaled.sock`).
Answers are cached for 30 seconds per address.

## Alternatives considered

- **Trust the address range alone (100.64.0.0/10 and fd7a:115c:a1e0::/48).**
  No daemon needed, but it cannot tell your tailnet from a machine another
  tailnet shared in, and the CGNAT range is used by ISPs and other VPNs. It
  is what the allow list can narrow to, not a proof.
- **`tailscale.com/tsnet`: the gateway joins the tailnet itself.** It gets
  `WhoIs` for free and needs no socket in Docker, but it is a very large
  dependency (ADR-0013), needs an auth key, and turns the gateway into its
  own tailnet machine with its own state directory.
- **`tailscale.com/client/local`, the official LocalAPI client.** Correct
  and maintained, but it pulls in a large part of the Tailscale module for
  two GET requests whose JSON fields the gateway reads.
- **Tailscale Serve with identity headers (`Tailscale-User-Login`).** Serve
  adds who-is headers when it proxies, but the gateway would then trust
  headers, which only holds if nothing else can reach its port, and every
  client would have to go through Serve's HTTPS name.
- **Per-key "tailnet" flag instead of a gateway setting.** More flexible,
  but which key applies when several have it? One setting naming one key
  keeps the answer obvious; per-machine keys can come later.
- **A gateway-specific header (`X-App`) for the app name.** Clearer name,
  but every client would have to be taught it; OpenRouter's header is
  already sent by many tools.

## Consequences

- Machines in the tailnet need no secret. Revoking the tailnet key, or
  emptying the setting, turns keyless access off at once.
- The gateway must reach tailscaled: run it on a tailnet machine, or in
  Docker mount the host's socket
  (`-v /var/run/tailscale/tailscaled.sock:/var/run/tailscale/tailscaled.sock`).
  The macOS app does not expose that socket.
- Keyless calls must reach the gateway directly on its tailnet address and
  port. Through a reverse proxy (Coolify's Traefik, Caddy) they need a key,
  because the proxy adds forwarding headers and is the connection's peer.
- A machine removed from the tailnet can still call for up to 30 seconds
  (the cache). A per-request lookup was judged not worth the cost.
- The request log gains two columns (`app`, `client`, migration 006).

## Revisit when

The owner wants different limits per tailnet machine or user (map Tailscale
users or tags to keys), or the gateway needs to run where no tailscaled
socket is reachable (then consider tsnet).
