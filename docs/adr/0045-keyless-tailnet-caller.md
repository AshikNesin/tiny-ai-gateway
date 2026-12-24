# 0045. The tailnet's own machines may call without a key, as the caller "Tailnet"

- Status: Accepted (amended by 0051)
- Date: 2026-12-19
- Learn: [06 Auth and virtual keys](../../learn/06-auth-and-virtual-keys.md), section "Keyless calls from the tailnet"

## Context

Every app needs a gateway key (ADR-0007). On the owner's own machines that is
friction: a key in every tool's config, on every machine, rotated by hand.
Over the tailnet (ADR-0044) the gateway can ask the tailnet who is calling
(WhoIs: from a connection's address to the machine and its owner), which is
authentication the network already did.

Not every machine that can reach the node belongs to the owner. A machine
shared into the tailnet from another tailnet (Tailscale's node sharing) can
connect, and so can a machine the owner's tailnet shared out, when it is the
other side's.

## Decision

A request that arrives on the tailnet listener **with no key** is let in as
the built-in caller `Tailnet` (id `tailnet`) when all of these hold:

1. Keyless access is on (Settings > Tailnet; off by default).
2. The caller's address passes the allow and deny lists (IPs or CIDR
   prefixes; deny wins; an empty allow list allows every address).
3. WhoIs names a machine that is not shared in: `Node.Sharer` is zero and
   `Hostinfo.ShareeNode` is false.
4. The machine's name ends with this tailnet's MagicDNS suffix.

The Tailnet caller is like a key: its own models allowlist, requests and
tokens per minute, concurrency and monthly budget, each blank meaning the
gateway default (no budget). Its spend is kept under `tailnet`. The request
log's new `client` column holds the machine's short name, plus the owner's
login for a machine that is not tagged (`laptop (you@example.com)`), so usage
can be grouped by machine.

Rules that do not bend:

- A request that sends a key is checked as that key, on any listener, and
  never falls back to keyless when the key is wrong.
- The public listener (`:8080`) always needs a key, whatever the source
  address: only the tailnet listener marks a request as eligible.
- WhoIs answers are cached for 30 seconds per IP address. Timeouts are not
  cached.

## Alternatives considered

- **Tailscale application capabilities (ACL grants) instead of settings.**
  More precise, but configured in the Tailscale admin console, away from the
  rest of the gateway's settings; can be added later on top.
- **A key per machine, created automatically on first WhoIs.** Many keys to
  manage, and the same trust decision.
- **Trust the source address (100.64.0.0/10) on the public port.** Spoofable
  through a proxy and wrong for shared-in machines.

## Consequences

- Owner's machines need no key; usage still shows which machine called.
- A compromised machine on the tailnet can spend up to the Tailnet caller's
  budget. The budget and allowlist exist for that.
- Each new caller IP costs one local WhoIs call every 30 seconds.

## Revisit when

The tailnet has users other than the owner, or per-machine limits are needed.
