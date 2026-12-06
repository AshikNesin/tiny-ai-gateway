# 0005. Passthrough first, translation second

- Status: Accepted
- Date: 2026-12-06
- Learn: [04 Translation](../../learn/04-translation.md)

## Context

The first goal is that all of the owner's AI traffic flows through the
gateway. Translation between provider formats is the hardest part of a gateway
and the slowest to get right. The research placed native passthrough routes at
milestone 11 of 12.

But the owner's tools already speak provider-native APIs (Claude Code speaks
Anthropic Messages). For those, the gateway only needs to swap the key and
record usage.

## Decision

Build passthrough routes (`/openai/*`, `/anthropic/*`, `/gemini/*`,
`/p/{provider}/*`) at milestone M2, before any translation. A passthrough
request is forwarded as received with only authentication replaced; the
gateway reads `model` and `stream` from the body and taps usage from the
response.

Unified translation follows from M4.

## Alternatives considered

- **Translation first (the research's order).** Delays real use by months and
  means the gateway is tested only against mocks while the hard parts are
  built.
- **Passthrough only, forever.** Much simpler, but gives up "one API for all
  providers" and cross-provider fallback, which are core goals.

## Consequences

- The gateway carries real traffic early, so keys, logging, reload and
  operations are exercised for months before v1.
- New provider features work on day one through passthrough, even if unified
  mode does not understand them yet.
- Passthrough cannot fall back across providers, cannot emulate capabilities,
  and returns provider-shaped errors.
- Usage extraction needs a small parser per provider family at M3, earlier
  than the full adapters.

## Revisit when

Never as an ordering question once M2 ships. Passthrough stays as a permanent
feature.

## Later notes

- 2026-12-06: `/p/{provider}/*` became `/{provider}/*` ([ADR-0018](0018-simple-to-point-at.md)). The decision itself is unchanged.
