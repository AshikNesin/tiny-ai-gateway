# 0004. OpenAI Chat Completions is the canonical schema

- Status: Accepted
- Date: 2026-12-06
- Learn: [04 Translation](../../learn/04-translation.md)

## Context

Unified mode lets a client that speaks one API reach providers that speak
others. With N client formats and M provider formats, translating every pair
directly takes N x M converters. A shared internal shape takes N + M.

The internal shape has to be chosen.

## Decision

The internal (canonical) request, response and stream-event types follow
OpenAI Chat Completions, written as our own Go types in `internal/schema`,
with explicit extensions for things OpenAI cannot express (Anthropic cache
breakpoints, thinking blocks with signatures). Each provider is an adapter
between canonical types and its wire format. Each client-facing format is an
edge encoder and decoder.

## Alternatives considered

- **Pairwise translators.** Fewer layers for two formats, but the count grows
  as N x M and every new provider touches every edge.
- **Invent a neutral schema.** Cleaner in theory. In practice every client and
  most providers already speak the OpenAI shape, so a neutral schema would add
  a conversion to the most common path for no gain.
- **Anthropic Messages as canonical.** Richer content-block model, but far
  fewer clients and providers speak it natively.
- **Pass raw JSON maps around.** No types to maintain, but every adapter then
  re-parses and re-validates, and mistakes surface at runtime.

## Consequences

- For OpenAI-compatible providers the adapter is nearly identity.
- Features that only one provider has travel in `Extensions` and are ignored
  by adapters that do not know them.
- Some things do not translate (Anthropic thinking signatures across turns
  for an OpenAI-shaped client). These are documented limits, not bugs to
  paper over with stored state.

## Revisit when

A second edge format (Anthropic-compatible) is added and the canonical types
turn out to lose information that edge needs.

## Later note (2026-12-06)

The second edge format arrived (ADR-0019). The canonical types needed three
small fields (`Format`, `Beta`, and an event `Name` for forwarded events)
and no change of shape. What they lose, Anthropic-only features such as
cache control and signed thinking, is avoided by forwarding the client's
body untouched whenever the provider speaks the client's format.
