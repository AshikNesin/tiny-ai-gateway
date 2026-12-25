# 0053. Route outbound upstream traffic through a Tailscale exit node with automatic direct fallback

- Status: Accepted
- Date: 2026-12-26
- Learn: [12 Security](../../learn/12-security.md), section "Outbound exit node"

## Context

The gateway already embeds a `tsnet` node (`internal/tailnet`, ADR-0044) so
the owner's tailnet machines can reach it privately without running
`tailscaled` on the host. Some operators also want all **outbound** upstream
LLM HTTP traffic (Anthropic, OpenAI, Gemini, OpenRouter, custom providers) to
egress through a Tailscale exit node — for example, to originate from a home
IP or a specific region when the gateway runs on a cloud VPS.

At the same time, an exit node (a home router, Raspberry Pi, or Mullvad
endpoint) is less available than the VPS's own internet connection. Tailscale's
default exit-node behavior is **fail-closed**: when `ExitNodeID` points to an
offline or missing peer, Tailscale installs a blackhole route so traffic cannot
escape directly. For a personal AI gateway, losing all LLM access because a
home exit node rebooted is worse than temporarily sending requests directly.

## Decision

Add optional outbound **Tailscale exit-node** routing through the embedded
`tsnet` node, with **prefer-exit-node, fail-open to direct outbound** policy:

- **Configuration and live control:** `tailnet.exit_node` in SQLite (edited
  live under **Settings → Tailnet** or imported via YAML), overridden when
  non-empty by `TINY_AIGW_TAILSCALE_EXIT_NODE` (`--tailscale-exit-node`).
  - `""` (default): disabled — direct outbound, zero change when off.
  - `"auto"` (or `"auto:any"` / `"true"`): automatically pick the first online
    peer advertising `ExitNodeOption == true` (sorted deterministically, sticky
    to the currently active online peer to avoid needless churn).
  - Specific peer selector: hostname, MagicDNS name (with or without trailing
    dot), Tailscale IP (`100.x.y.z` / `fd7a:...`), or `StableNodeID`.
- **Applying the preference in `tsnet`:** `internal/tailnet` polls
  `LocalClient.Status` (and reconciles immediately on config changes), discovers
  advertised exit nodes (`PeerStatus.ExitNodeOption == true`), and sets
  `ExitNodeID` via `LocalClient.EditPrefs` (clearing `ExitNodeIP` and
  `AutoExitNode` at the same time) only when a matching online peer is present.
  When disabled or when the peer goes offline/disappears, `ExitNodeID` is
  cleared so `tsnet` does not hold a stale blackhole route.
- **Dynamic upstream `DialContext` with automatic direct fallback:** Every
  provider's `http.Client` in `clientPool` wraps its `net.Dialer.DialContext`
  through `outboundRouter` (`internal/gateway/exitnode.go`, via
  `llm.NewClientWithDialer`).
  - When an exit node is configured, the `tsnet` node is running, and a
    matching online exit node is active, outbound TCP dials go through
    `tsnet.Server.Dial`.
  - When the tailnet node is off/starting/waiting for login/errored, or no
    matching online exit node is available, dials go directly via the standard
    `net.Dialer` — requests never fail because of exit-node unavailability.
  - If dialing through `tsnet` fails at connection time while the caller's
    request context is still alive (`ctx.Err() == nil`), the router immediately
    falls back to dialing directly so even that first request succeeds. If the
    direct dial succeeds, the router logs a warning, marks the exit-node path
    degraded for a 30-second cooldown before probing the exit node again, and
    closes idle connections on the upstream pool. If direct dialing also fails,
    the error propagates honestly to the gateway's existing retry, fallback,
    and circuit-breaker logic.
  - Post-connect upstream failures (HTTP 4xx/5xx, header/idle/total timeouts)
    are never intercepted by the dialer and go through existing retry/fallback/
    circuit-breaker handling unchanged.
- **Connection switching:** Changing the exit node on/off or to another peer,
  or transitioning between exit-node and direct paths, calls
  `CloseIdleConnections()` on all pooled upstream HTTP clients so new requests
  immediately use the new route instead of reusing stale keep-alive sockets.
- **Loopback & SSRF rules:** Loopback destinations (`localhost`,
  `*.localhost`, `127.0.0.1`, `::1`) always bypass the exit node and go to the
  direct dialer (so local Ollama or mock providers work even with an exit node
  enabled, while `allow_private: false` still blocks loopback via
  `blockPrivate`). Literal non-public IPs on `allow_private: false` providers
  are rejected with `llm.ErrBlockedAddress` before touching `tsnet`.
- **Visibility:** `GET /backstage/api/tailnet` exposes `exit_node` with
  `configured`, `status` (`disabled`, `connected`, `fallback_direct`),
  `active_path` (`exit_node` or `direct`), human-readable `reason` on fallback,
  `active_node`, and `available` advertised exit nodes.

## Alternatives considered

- **Fail-closed (strict exit-node enforcement).** Rejecting or blackholing
  outbound traffic when the exit node is down prevents direct egress, which is
  the right choice for strict geo-fencing or privacy-first VPNs, but causes
  total LLM outages whenever a home exit node reboots. The owner explicitly
  wants availability over hard egress blocking, with clear UI/API visibility
  when falling back to direct.
- **Host `tailscaled` + `tailscale set --exit-node` or `HTTP_PROXY`.** Routes
  the whole host or needs a separate proxy process and container capabilities,
  contradicting ADR-0044 (single self-contained binary with embedded `tsnet`)
  and `internal/llm`'s explicit `Proxy: nil` transport rule.
- **Replacing `*http.Client` on every exit-node transition.** Rebuilding the
  whole config snapshot and pool works, but a dynamic `DialContext` wrapper
  plus `CloseIdleConnections()` lets background health changes and dial-time
  fallback switch paths cleanly without touching the snapshot or interrupting
  in-flight streams.

## Consequences

- Operators can route all upstream LLM traffic through any Tailscale exit node
  and switch nodes live in **Settings → Tailnet** with zero downtime.
- Genuine `tsnet` caveats to keep in mind:
  - **DNS resolution inside `tsnet`:** When dialing a public hostname via
    `tsnet.Server.Dial`, DNS resolution runs through `tsnet`'s resolver (tailnet
    DNS / exit node) rather than the host's `net.Dialer.Control`. Literal
    non-public IPs and `localhost` are still checked before `tsnet`, and any
    direct fallback still enforces `blockPrivate` on resolved IPs.
  - **Brief route-settle window:** Immediately after `LocalClient.EditPrefs`
    updates `ExitNodeID`, `tsnet` installs the default route asynchronously;
    any dial that races that window and fails falls back safely to direct.
  - **`tsnet.Server.Dial` auto-starts a stopped server:** `internal/tailnet`
    guards `DialContext` behind a running+active check so a stopped node is
    never implicitly started by an outbound request.
  - **Traffic still uses the host's direct path during fallback:** Operators
    who require strict fail-closed egress should monitor `active_path` or run
    a host/container firewall instead of relying on fail-open fallback.

## Revisit when

Operators need a strict fail-closed option ("never fall back to direct"), or
per-provider exit-node routing (e.g. route only Anthropic through an exit node
while dialing OpenAI directly).
