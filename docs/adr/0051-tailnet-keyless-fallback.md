# 0051. Ignore blank or invalid API keys on the keyless tailnet listener

- Status: Accepted (amends 0045)
- Date: 2026-12-24
- Learn: [06 Auth and virtual keys](../../learn/06-auth-and-virtual-keys.md)

## Context

ADR-0045 ruled that any request presenting an API key is checked as that key
and never falls back to keyless tailnet access.

In practice, many OpenAI- and Anthropic-compatible SDKs, CLIs, and editors
refuse to send a request unless the API key field is non-empty, so users put
a placeholder such as `"unused"`, `"ollama"`, or `"sk-local"`, or send an
empty `Authorization: Bearer ` header. Under ADR-0045's strict rule, every
such client failed with 401 on the tailnet listener even when keyless access
was enabled.

## Decision

On the **tailnet listener**, when **keyless access is enabled**:

1. If the request carries a **valid** virtual key (`tgw_...`), authenticate as
   that virtual key (preserving per-key budgets, allowlists, and logs).
2. If the request carries **no key, a blank key, or an invalid/unrecognized
   key**, ignore the presented key and authenticate as the keyless `Tailnet`
   caller.
3. **Allow shared tailnet nodes** (machines shared into or out of the
   tailnet, such as cloud VMs) as long as `WhoIs` identifies the peer and
   its IP passes the allow and deny lists in Settings > Tailnet. If `WhoIs`
   returns no DNS name, fall back to `ComputedName`, `Hostinfo.Hostname()`,
   or the peer's Tailscale IP for the request log's `client` column.

Unchanged rules:

- When keyless access is **off**, any missing or invalid key on the tailnet
  listener is still rejected with 401.
- The **public listener** (`:8080`) always requires a valid virtual key.

## Alternatives considered

- **Only ignore keys that do not start with `tgw_`.** Still breaks when a
  user leaves a stale or revoked `tgw_...` key in a tool's config on their
  own tailnet machine. The owner explicitly wants any wrong or blank key on
  the tailnet to run keyless.
- **Keep ADR-0045's strict rule and require every client to strip auth
  headers.** Works only for clients you control; off-the-shelf SDKs and GUI
  apps require a dummy key.

## Consequences

- Any OpenAI- or Anthropic-compatible client works over the tailnet with a
  blank or placeholder API key (`"unused"`, `"dummy"`, etc.).
- A valid `tgw_...` key still overrides the `Tailnet` caller when per-app
  limits or budgets are desired.
- A mistyped `tgw_...` key on a keyless tailnet machine runs under `Tailnet`
  instead of returning 401; its requests appear under the `Tailnet` caller
  in the request log.

## Revisit when

Multi-user tailnets need strict separation between a revoked per-user key
and the shared `Tailnet` caller.
