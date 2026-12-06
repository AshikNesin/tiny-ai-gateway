# 0012. Scope cuts for v1

- Status: Accepted (2026-12-06, owner accepted the recommendation)
- Date: 2026-12-06

## Context

The research document describes a gateway for general use: five provider
families, organizations and teams, optional Redis, caching, plugins. This
gateway serves one operator. Everything built must also be learned and
maintained by that one person.

## Decision

v1 leaves out the following. Each is listed with the reason and what would
bring it back.

| Left out | Reason | Comes back when |
| --- | --- | --- |
| Bedrock, Vertex AI, Azure adapters | They add request signing, OAuth refresh and binary framing; three adapters already prove the abstraction | The owner needs a model only available there |
| Organizations and teams | One operator | Someone else gets access |
| Multiple instances, Redis | One server | Availability needs a second instance |
| Translating the Responses API | It is stateful; translation means storing conversations | Passthrough is not enough |
| Anthropic-compatible unified edge | A second edge format doubles the test surface | Claude-native tools must reach other providers (built after v1: ADR-0019) |
| Exact-match cache | Useful mainly for tests and evals | Repeated identical prompts show up in the log |
| Semantic cache | "Similar" prompts can have different answers | Probably never |
| Plugins, WASM, guardrails, PII redaction | No third parties write plugins; no untrusted input classes yet | A concrete need appears |
| Fetching image URLs for providers | The riskiest SSRF path | A provider that needs bytes is added |
| Latency-aware load balancing | Routes rarely have more than two deployments | A route gets three or more |
| OpenTelemetry traces | The request log answers the same questions for one service | The gateway is traced as part of a larger system |
| Storing prompts and responses | Privacy by default | Debugging needs it; then opt-in per key |

## Alternatives considered

- **Build the research's full v1.** Roughly doubles the work before first real
  use, for features with no current user.
- **Cut further (passthrough only).** Loses the unified API and fallback,
  which are core goals.

## Consequences

- v1 is smaller and reachable.
- The interfaces (`Adapter`, `StreamDecoder`, the snapshot) are designed so
  each cut item can be added without reshaping the core.

## Revisit when

Any "comes back when" condition above becomes true.
