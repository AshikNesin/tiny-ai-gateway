# Architecture decision records

An ADR (architecture decision record) is one short file per decision. It says
what the situation was, what was chosen, what was rejected, and what would
make the decision worth revisiting. Reading the ADRs in order tells you why
the code looks the way it does.

Rules:

- One decision per file, numbered in the order decided. Copy `template.md`.
- An accepted ADR is not edited to change its meaning. To change a decision,
  write a new ADR and mark the old one `Superseded by NNNN`.
- If you cannot write the "alternatives" section, the decision is not
  understood yet.

| # | Decision | Status |
| --- | --- | --- |
| [0001](0001-record-architecture-decisions.md) | Record architecture decisions as ADRs | Accepted |
| [0002](0002-go-and-net-http.md) | Go with standard-library `net/http` | Accepted |
| [0003](0003-single-binary-sqlite.md) | One binary with SQLite; no Redis or Postgres | Accepted |
| [0004](0004-canonical-schema.md) | OpenAI Chat Completions is the canonical schema | Accepted |
| [0005](0005-passthrough-first.md) | Passthrough first, translation second | Accepted |
| [0006](0006-config-and-snapshot.md) | YAML for topology, SQLite for runtime state, one immutable snapshot | Proposed |
| [0007](0007-virtual-keys.md) | Virtual keys are prefixed, random and stored as SHA-256 | Accepted |
| [0008](0008-streaming-loop-and-sse-parser.md) | Hand-written SSE parser and a single-loop stream | Accepted |
| [0009](0009-retries-and-breakers.md) | Retries only before the commit point; breakers per deployment | Accepted |
| [0010](0010-rate-limiting.md) | In-memory GCRA with reserve-then-settle | Accepted |
| [0011](0011-non-blocking-observability.md) | Logging and usage never block a request | Accepted |
| [0012](0012-v1-scope-cuts.md) | Scope cuts for v1 | Proposed |
| [0013](0013-dependency-policy.md) | Standard library first; three allowed dependencies | Accepted |
| [0014](0014-two-listeners.md) | Separate data and admin listeners | Accepted |
| [0015](0015-learn-and-adrs-are-part-of-done.md) | A `learn/` chapter and ADRs are part of every milestone | Accepted |

"Proposed" marks the two decisions that most depend on the owner's
preferences. They are listed as open questions in the PRD.
