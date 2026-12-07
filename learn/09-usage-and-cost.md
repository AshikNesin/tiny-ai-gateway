# 09. Usage and cost

*Status: built (`internal/usage`, `internal/provider/tap.go`, `db/`).*

## The problem

The second goal of the gateway is to know what every request cost. That needs
three things: the token counts, a price, and somewhere durable to keep the
result. None of them may slow the request down.

## The idea

### What a token is

Models do not read characters. Text is cut into **tokens**, pieces of words;
in English one token is about four characters. Providers bill per token, with
separate prices for:

- **input** tokens: what you sent;
- **output** tokens: what the model wrote;
- **cached input** tokens: input the provider had already processed recently,
  billed at a discount;
- **reasoning** tokens: thinking the model did before answering, usually
  billed as output.

### Where the counts come from

The only trustworthy count is the provider's own, because it is what you are
billed for. Each provider puts it somewhere different:

| Provider | Non-streaming | Streaming |
| --- | --- | --- |
| OpenAI-compatible | `usage` in the response | A final extra chunk, only if `stream_options.include_usage` was set |
| Anthropic | `usage` in the response | `input_tokens` in `message_start`; cumulative `output_tokens` in `message_delta` |
| Gemini | `usageMetadata` | `usageMetadata` on events; the last one is authoritative |

In unified mode the adapter's decoder emits a `Usage` event. In passthrough a
small **tap** watches the bytes flowing past for that provider's usage event,
without changing them.

A cheap trick for OpenAI-compatible streams: almost no chunk carries usage, so
check for the bytes `"usage":{` before parsing anything. Nearly every chunk is
skipped with one byte search.

### When there is no count

If the client disconnects mid-stream, the final usage event never arrives. The
provider may still bill what it generated. The gateway estimates output tokens
from the bytes it forwarded and marks the record `usage_estimated`, so
estimates are never mistaken for facts.

### Cost

```
cost = input x input_price
     + cached_input x cached_price
     + (output + reasoning) x output_price
```

Prices are per million tokens and are stored with each model, set on the
admin page's Models tab. That tab also lists models that served traffic
without a price.
They are config, not code, because providers change them. Example with
made-up prices of $3 and $15 per million: 1,834 input and 612 output tokens
cost `1834 x 3 / 1e6 + 612 x 15 / 1e6` = $0.0055 + $0.0092 = $0.0147.

A retried request may be billed more than once (chapter 07). Each attempt that
reports usage is counted.

### Getting it to disk without slowing anyone down

The request is finished. Its record must reach SQLite. Writing it right there
in the handler would tie every request's latency to the disk. Instead
(chapter 10 has the general pattern):

```
handler ──non-blocking send──▶ bounded queue ──▶ one writer goroutine ──▶ SQLite
handler ──atomic add──────────▶ in-memory spend totals ───────┘ (persisted by the writer)
```

- The handler puts the record on a queue and returns. It never waits.
- **One** goroutine takes records off the queue, collects up to a second's
  worth, and writes them in a single transaction.

### Why SQLite and why one writer

SQLite is a database in a single file, linked into the program. There is no
server to run. Two properties shape how we use it:

- **One writer at a time.** If many goroutines wrote, they would queue on
  SQLite's lock. One writer goroutine never contends with itself.
- **WAL mode** (write-ahead log): writes are appended to a side file, and
  readers keep reading the main file. So the admin UI can query the request
  log while the writer inserts.

Batching matters because the cost of a SQLite write is dominated by the
commit. One transaction of 500 rows is far cheaper than 500 transactions of
one row.

### Spend is different from logs

If the queue is full, a log record can be dropped; a counter records the drop.
Money cannot be dropped. So cost is also added, at once, to a per-key total in
memory with an atomic add, which cannot block or fail. Budget checks read that
total. The writer saves the totals to the `spend` table.

On startup, totals are loaded from `spend`. A crash loses at most the last
batch window, about a second.

### Retention

The request log grows forever unless pruned. A daily job deletes rows older
than 30 days. The `spend` table has one row per key per month and is kept.

## In this codebase

- `internal/provider/*.go`: each adapter normalizes its provider's usage
  (Anthropic's input excludes cache reads; Gemini's output excludes thoughts).
- `internal/provider/tap.go`: `UsageTap`, which reads usage from passthrough
  responses of all three families without changing them.
- `internal/usage/usage.go`: `Cost`, and the `Recorder`: a bounded queue, one
  writer goroutine, one transaction per batch.
- `db/requests.go`, `db/migrations/001-base.sql`: the `requests` and `spend`
  tables. Queries are written by hand
  ([ADR-0016](../docs/adr/0016-hand-written-sql.md)).
- Decisions: [ADR-0003](../docs/adr/0003-single-binary-sqlite.md),
  [ADR-0011](../docs/adr/0011-non-blocking-observability.md).

## Try it

After a day of real traffic:

```bash
sqlite3 data/gateway.db "select key_id, round(sum(cost_usd),4), sum(input_tokens), sum(output_tokens)
                         from requests where ts >= date('now','start of month') group by key_id;"
```

Compare the month's total with the provider's own dashboard. They should
agree closely; if they do not, find out which requests differ. A cost of 0
means the model has no price set; `usage_estimated = 1` means
the provider sent no counts and the gateway estimated from bytes.

## Check yourself

1. Why use the provider's token count instead of counting tokens ourselves?
2. In an OpenAI-compatible stream, when does usage appear, and what must the
   gateway do to get it?
3. A client cancels halfway. What does the usage record contain?
4. Why one writer goroutine? Why batches?
5. Why may a log record be dropped but spend may not, and how is that
   achieved?

## Go deeper

Research document, sections 6.2, 11.4 and 14.
