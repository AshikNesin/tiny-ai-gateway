# learn/

This folder teaches everything in tiny-ai-gateway from first principles. It
assumes you can read Go and know what an HTTP request is. It assumes nothing
about proxies, streaming, rate limiting or LLM APIs.

The rule (ADR-0015): nothing is added to the codebase without its explanation
being added here.

## How to use it

Read the chapters in order the first time. Each one has the same shape:

1. **The problem.** What goes wrong without this.
2. **The idea.** The concept, built up from things you already know.
3. **A worked example.** Concrete bytes, numbers or code.
4. **In this codebase.** The package, the milestone that builds it, the ADR.
5. **Try it.** An experiment you can run yourself.
6. **Check yourself.** Questions. If you cannot answer one, reread or ask.

Chapters were written before the code they describe and updated when the
code landed. A chapter marked *built* matches code you can read; each one's
"In this codebase" section names the files.

## Chapters

| # | Chapter | You will be able to explain | Built in | Status |
| --- | --- | --- | --- | --- |
| 00 | [Start here](00-start-here.md) | What a gateway is and the path one request takes | all | built |
| 01 | [HTTP and proxies](01-http-and-proxies.md) | How Go serves and makes HTTP requests, and what a reverse proxy does | M1 | built |
| 02 | [LLM APIs](02-llm-apis.md) | How OpenAI, Anthropic and Gemini differ on the wire | M1, M4, M6 | built |
| 03 | [Streaming and SSE](03-streaming-and-sse.md) | How tokens stream, and how to forward them without buffering | M0, M3, M5 | built |
| 04 | [Translation](04-translation.md) | Passthrough versus unified mode, and why a canonical schema | M2, M4 | built |
| 05 | [Config and snapshots](05-config-and-snapshots.md) | How config reloads without locks or half-applied changes | M2 | built |
| 06 | [Auth and virtual keys](06-auth-and-virtual-keys.md) | How a key is made, stored and checked, and why SHA-256 is enough | M2 | built |
| 07 | [Reliability](07-reliability.md) | What to retry, when to stop, how a circuit breaker works | M7 | built |
| 08 | [Rate limiting](08-rate-limiting.md) | Token buckets, GCRA, and reserve-then-settle | M8 | built |
| 09 | [Usage and cost](09-usage-and-cost.md) | Where token counts come from and how they reach SQLite | M3 | built |
| 10 | [Observability](10-observability.md) | Logs, metrics, traces, and why recording must never block | M3, M9 | built |
| 11 | [Performance and memory](11-performance-and-memory.md) | What uses memory in a gateway and how to measure it honestly | M0, M11 | built |
| 12 | [Security](12-security.md) | SSRF, header handling, limits and redaction | M2, M11 | built |
| 13 | [Testing](13-testing.md) | Golden files, fuzzing and SDK conformance | M3 onward | built |
| 14 | [The admin UI](14-the-admin-ui.md) | How a single-page app is built, embedded in a Go binary and kept fresh | after v1 | built |
| 15 | [Coding agents as clients](15-coding-agents.md) | What an agent must know about a model, and how the gateway tells pi | after v1 | built |
| 16 | [Agent workers](16-agent-workers.md) | How a signed-in CLI is bridged to the gateway through an outbound ACP worker, and why its price is `plan` | after v1 | built |

Also here:

- [glossary.md](glossary.md): every term, defined once.
- [journal.md](journal.md): a dated log of each working session. Read the
  latest entry to see where things stand.
- [research/](research/2026-11-25-ai-gateway-first-principles.md): the
  original research document this design grew from. The chapters point into it
  for depth.

## Where the other documents fit

| Document | Answers |
| --- | --- |
| [docs/PRD.md](../docs/PRD.md) | What are we building, for whom, and what counts as done? |
| [docs/DESIGN.md](../docs/DESIGN.md) | How is it built? |
| [docs/adr/](../docs/adr/README.md) | Why this choice and not another? |
| `learn/` | What do I need to understand to follow the above? |
