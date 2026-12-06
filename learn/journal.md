# Journal

A dated log of every working session: what was done, why, what was learned,
and what comes next. Newest entry first. If you want to know where the project
stands, read the top entry.

Entry shape:

```
## YYYY-MM-DD: short title
**Asked:** what the owner asked for.
**Done:** what changed, with file paths.
**Decisions:** ADRs written or changed, with one line of reasoning each.
**Learned:** anything surprising.
**Not done / open:** what was left, and why.
**Next:** the next concrete step.
```

---

## 2026-12-06: Design phase. PRD, design doc, ADRs, learn/ course

**Asked:** Design an AI gateway to be built from scratch in Go, self-hosted,
to power all of the owner's AI inference. Use release-hub as the reference for
codebase style. Use the owner's earlier research document as input. Produce a
design doc (shown as an artifact) and a PRD. Keep a `learn/` directory with
full context, plus ADRs, so that everything can be understood from first
principles.

**Inputs read:**

- The owner's research, "AI Gateway: First-Principles Design" (25 Nov 2026),
  now stored at `learn/research/2026-11-25-ai-gateway-first-principles.md`.
- release-hub: `AGENTS.md`, `go.mod`, `Makefile`, `Dockerfile`,
  `cmd/srv/main.go`, `srv/server.go`, `srv/routes.go`, `db/db.go`,
  `db/sqlc.yaml`, `web/embed.go`.

**What release-hub contributes:** standard-library `http.ServeMux` with method
patterns and one route table; an `Options` struct passed to `New`; flags with
environment overrides; `modernc.org/sqlite` in WAL mode with pragmas on the
DSN; numbered SQL migrations embedded in the binary; sqlc; a React UI embedded
with `go:embed`; a multi-stage Dockerfile with `CGO_ENABLED=0`; `/health`.

**Done:**

- `docs/PRD.md`: problem, users, goals with measures, non-goals, user stories,
  34 prioritised requirements, release plan, risks, open questions.
- `docs/DESIGN.md`: architecture, request lifecycle, API surface, provider
  abstraction, streaming, config and state, data model, auth, reliability,
  rate limits, usage and observability, security, code layout, a 12-milestone
  build plan, testing, performance targets.
- `docs/adr/0001` to `0015`, with an index and a template.
- `learn/`: an index, 14 chapters (00 to 13), a glossary, this journal.
- `README.md`, `AGENTS.md`, `.gitignore`.
- A shareable design-doc artifact with an architecture diagram and a request
  sequence diagram.

No code was written. That was deliberate: the ask was for the design.

**Decisions:** all fifteen ADRs. The ones that shape the most:

- ADR-0002, Go and `net/http`: provider latency is seconds, so Go's overhead
  is invisible, and the standard library keeps the concepts in view.
- ADR-0003, one binary and SQLite: one operator, one server; this removes
  Redis and Postgres.
- ADR-0005, passthrough first: all real traffic can use the gateway at M2,
  months before translation is finished.
- ADR-0006, YAML for topology and SQLite for keys, compiled into one immutable
  snapshot. Marked Proposed: release-hub keeps everything in SQLite, and the
  owner may prefer that.

**Where this departs from the research** (full table in DESIGN.md section 19):
passthrough moved from milestone 11 to M2; usage moved up to M3; Bedrock,
Vertex and Azure moved after v1; org/team/key collapsed to keys only; keys
moved from YAML to SQLite; Redis dropped; a small admin UI added at M10.

**Learned:**

- The research is written for a general-purpose gateway. Most of the
  simplification came from taking "one operator, one server" seriously.
- Passthrough needs usage extraction before the full adapters exist, so the
  SSE reader is built in M3, earlier than the research planned, and reused in
  M5.

**Not done / open:** the six open questions in PRD section 11 and four
technical ones in DESIGN section 20. Chief among them: which providers and
tools matter on day one; whether topology should live in YAML or in SQLite;
and who writes the core code (the research recommends the owner writes the
interfaces and parsers by hand).

**Next:** the owner reviews the PRD and design and answers the open questions.
Then M0: `cmd/mockllm` and the benchmark harness, with learn chapter 11
updated from *planned* to *built* and the first measured baseline recorded
here.
