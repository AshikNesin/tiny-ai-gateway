# 0011. Logging and usage never block a request

- Status: Accepted
- Date: 2026-12-06
- Learn: [10 Observability](../../learn/10-observability.md)

## Context

The gateway records every request. If recording is done inline, then a slow
disk, a locked SQLite file or a blocked stdout pipe delays or fails LLM
requests. The thing that watches the system would become the thing that breaks
it.

## Decision

1. The request handler builds one record and hands it to a bounded channel
   with a non-blocking send (`select` with `default`).
2. One background goroutine batches records (every second or 500 records) and
   writes them to stdout and SQLite in one transaction.
3. If the channel is full, the log record is dropped and a counter is
   incremented.
4. Spend is never dropped. The handler adds cost to per-key in-memory totals
   with an atomic add, which cannot block or fail. The writer persists the
   totals.
5. On shutdown the queue is drained with a deadline.

## Alternatives considered

- **Write synchronously.** Simple and lossless, but couples request latency to
  disk latency and makes SQLite's single-writer lock a global bottleneck.
- **Unbounded queue.** Never drops, but a stalled sink makes memory grow until
  the process is killed, losing everything.
- **Blocking send on a bounded queue.** Applies backpressure to requests,
  which is exactly the coupling we are avoiding.
- **An external log pipeline (Kafka, a collector).** More moving parts than a
  single-operator gateway needs.

## Consequences

- Under a stalled sink, requests keep flowing and some log rows are lost. The
  drop counter makes the loss visible.
- A crash loses at most one batch window of request rows and spend.
- There is exactly one SQLite writer, which matches SQLite's model.

## Revisit when

Lost log rows become a real problem. Then add a local write-ahead file before
considering synchronous writes.
