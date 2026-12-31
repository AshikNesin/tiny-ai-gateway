# 09. Usage and cost

*Status: built (`internal/gateway`, `internal/pricing`, `internal/llm/tap.go`, `db/`).*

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
cost = (input - cached_input - cache_write) x input_price
     + cached_input x cached_price
     + cache_write x cache_write_price
     + output x output_price                 (prices per million tokens)
```

`input` already counts the cached and cache-write tokens, so they are taken
out and charged at their own rates. `output` already counts reasoning tokens.
Example with made-up prices of $3 and $15 per million and no caching: 1,834
input and 612 output tokens cost `1834 x 3 / 1e6 + 612 x 15 / 1e6` =
$0.0055 + $0.0092 = $0.0147.

### Where the price comes from

A **list price** is the price a provider publishes for everyone. The real
charge can differ: a negotiated discount, a cheaper batch rate, a higher
rate for very long prompts. So the gateway takes the price from the first of
four places that has one ([ADR-0027](../docs/adr/0027-prices-from-models-dev.md))
and records which one it used as the request's **price source**:

| Order | `price_source` | Where | Why it is in this place |
| --- | --- | --- | --- |
| 1 | `provider` | A cost the provider put in the response (OpenRouter's `usage.cost`) | It is what was actually billed: the source of truth |
| 2 | `config` | A price on the model, set on the Models tab or in `gateway.yaml` | Your own figure, for a provider that reports no cost |
| 3 | `models.dev` | The list price from [models.dev](https://models.dev), an open catalog of model prices | The fallback: a good guess when nothing better is known |
| 4 | `none` | Nowhere | The cost stays $0, and the model is listed on the Models tab as having no price |

Worked example: a client sends `anthropic/claude-haiku-4-5` and nothing is
configured. Anthropic reports no cost and nothing is configured, so step 3 looks up
`anthropic/claude-haiku-4-5` in the catalog: $1 in, $5 out, $0.10 for cache
reads. With 2,000 input tokens (500 of them cache reads) and 300 output:
`1500 x 1 / 1e6 + 500 x 0.1 / 1e6 + 300 x 5 / 1e6` = $0.0015 + $0.00005 +
$0.0015 = $0.00305, recorded with `price_source = models.dev`.

Two details of the lookup. Providers often answer with a dated name
(`claude-haiku-4-5-20251001`), so if the exact name is missing the date is
removed and the name is tried again. And the gateway calls Google's provider
`gemini` while models.dev calls it `google`; that is the one name that is
translated.

A third detail is for a **reseller**: a provider that sells other
companies' models under its own name, such as `exe-dev`, which serves
`claude-sonnet-5-6`, `gpt-6.1-terra` and `xai/grok-4.5` from one URL.
models.dev has no provider called `exe-dev`, so the lookup above finds
nothing. When the catalog has no model at all for a provider's name, the
gateway guesses who makes the model from the model's name and uses that
company's list price
([ADR-0057](../docs/adr/0057-price-unknown-provider-by-model-maker.md)):
`claude-...` is Anthropic's, `gpt-...` is OpenAI's, `gemini-...` Google's,
`grok-...` xAI's, and a name like `xai/grok-4.5` says so itself. Worked
example: `exe-dev/claude-sonnet-5-6` with 11 input and 4 output tokens is
priced as `anthropic/claude-sonnet-5-6`, $2 in and $10 out:
`11 x 2 / 1e6 + 4 x 10 / 1e6` = $0.000062, still recorded as
`price_source = models.dev`. It is an estimate: the reseller may charge
more or less. A provider the catalog does know is never priced this way,
because another company's price for a model it does not list would be a
wrong number that looks like a known one.

OpenRouter with **BYOK** ("bring your own key": OpenRouter calls the
provider with your provider key) reports only its own fee as `cost`. The
provider's charge is in `cost_details.upstream_inference_cost`, so the
gateway adds the two.

**Where the catalog lives.** A copy of models.dev's prices is built into the
binary with `go:embed`, a Go directive that puts a file's bytes into the
program when it is compiled. So the gateway can price requests with no
network access, starting from its first request. `make prices` downloads a
fresh copy for the next build. If you want newer prices without rebuilding,
start the gateway with `-pricing-refresh 24h`: a background goroutine
downloads the catalog and swaps it in with an atomic pointer, so no request
ever waits for the download. Refresh is off by default, so the gateway makes
no outbound calls you did not ask for.

**A refresh never forgets a price.** models.dev removes a model once its
provider retires it, but providers keep serving it for months and your
configuration still names it. If a refresh simply replaced the table, that
model would suddenly have no price: its requests would be recorded as free
and a budget could not stop them. So both refreshes merge instead of
replace: `make prices` keeps every model the old `models.json` priced that
the download no longer lists, and the background refresh keeps every model
the running table priced (`Table.Keep`, ADR-0042). The December 2026
refresh kept 196 such models, among them `openai/gpt-5` and `openai/o3`. A
model both lists takes the new price.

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

A budget only sees priced requests. A request with `price_source = none`
adds $0, so a key with a $5 budget can use an unpriced model without limit.
The row still says `none` (not a real $0), which is how the Models tab finds
such models. `keys create -budget` prints a one-line reminder, and `check`
lists the configured models with no price that a key with a budget may use.

On startup, totals are loaded from `spend`. A crash loses at most the last
batch window, about a second.

### Which app

Spend per key answers "which key costs money". With one key shared by
several tools on a machine, you also want "which tool". The client can say
so in a header, `X-App-Name: my-script`
([ADR-0046](../docs/adr/0046-app-name-header.md)). The gateway does not
check it against anything: it is a label the caller chooses, useful for
grouping and useless for security, so it never decides access or limits.

Because anyone can send it, it is cleaned before it is stored:

- control characters (newlines, tabs, escape codes) are removed, so a value
  cannot break a log line or a terminal;
- spaces around it are trimmed;
- it is cut to 100 characters;
- an empty result means "not sent".

The result goes in the request's `app` column (migration
`006-app-and-client.sql`, which also adds `client`: the machine, for a
Tailnet caller from chapter 06). The Requests page filters by both, and the
Overview groups by `app` or `machine` as well as by key, model and provider.

**Worked example.** A script sends `X-App-Name: "  nightly-report\n"`. The
newline goes, the spaces go, and the row says `app = nightly-report`. A week
later `GET /backstage/api/usage?group=app&since=7d` shows its cost next to the
other tools that share the key, and requests without the header are grouped
as "(no X-App-Name)".

### Retention

The request log grows forever unless pruned. A daily job deletes rows older
than 30 days. The `spend` table has one row per key per month and is kept.

## In this codebase

- `internal/llm/*.go`: each adapter normalizes its provider's usage
  (Anthropic's input excludes cache reads; Gemini's output excludes thoughts).
- `internal/llm/tap.go`: `UsageTap`, which reads usage from passthrough
  responses of all three families without changing them.
- `internal/gateway/recorder.go`: `Cost`, and the `Recorder`: a bounded queue, one
  writer goroutine, one transaction per batch.
- `internal/gateway/call.go`: `Server.cost` picks the price source in the order
  above when a request finishes.
- `internal/pricing/pricing.go`: the models.dev catalog: `Parse`, `Lookup`,
  `Catalog` (atomic pointer, optional `Refresh`), `Table.Keep` (a refresh
  keeps retired models' prices), `Table.maker` (guesses who makes a model
  on a provider the catalog does not know). `models.json` is the built-in copy;
  `cmd/pricegen` (`make prices`) rebuilds it.
- `internal/llm/openai.go`: `reportedCost`, the provider's own cost
  (OpenRouter), read in unified mode and by the tap.
- `internal/gateway/call.go`: `appName`, which cleans `X-App-Name`.
- `internal/store/requests.go`, `internal/store/migrations/001-base.sql`: the `requests` and `spend`
  tables; `003-price-source.sql` adds `price_source`, `006-app-and-client.sql`
  adds `app` and `client`, and `UsageSummary` groups by them. Queries are written by hand
  ([ADR-0016](../docs/adr/0016-hand-written-sql.md)).
- Decisions: [ADR-0003](../docs/adr/0003-single-binary-sqlite.md),
  [ADR-0011](../docs/adr/0011-non-blocking-observability.md),
  [ADR-0027](../docs/adr/0027-prices-from-models-dev.md).

## Try it

After a day of real traffic:

```bash
sqlite3 data/gateway.db "select key_id, round(sum(cost_usd),4), sum(input_tokens), sum(output_tokens)
                         from requests where ts >= date('now','start of month') group by key_id;"
```

Compare the month's total with the provider's own dashboard. They should
agree closely; if they do not, find out which requests differ. A cost of 0
with `price_source = 'none'` means no price was found anywhere;
`usage_estimated = 1` means the provider sent no counts and the gateway
estimated from bytes.

See where your costs come from:

```bash
sqlite3 data/gateway.db "select price_source, count(*), round(sum(cost_usd),4)
                         from requests group by 1;"
```

Watch the price sources change. Send a request to an unconfigured model,
for example `anthropic/claude-haiku-4-5`: its row says `models.dev`. Add a
price for that model on the Models tab and send it again: now `config`. Send
an OpenRouter request: `provider`, even if you also gave that model a price.
Add a provider under a name of your own (say `mine`) that points at the
same Anthropic URL and send `mine/claude-haiku-4-5`: the row still says
`models.dev`, with Anthropic's price, because the catalog has no `mine` and
the model's name gives its maker away. Send `mine/some-model-nobody-makes`
and the row says `none`.
Ask `internal/pricing` directly:

```bash
grep -n '"claude-haiku-4-5"' internal/pricing/models.json   # every provider that lists it
make prices && git diff --stat internal/pricing/models.json # what changed since the last build
```

`make prices` ends by saying how many models it kept because models.dev no
longer lists them. To see the replace-everything behaviour it avoids, move
`models.json` away first (`mv internal/pricing/models.json /tmp/`), run
`make prices`, and look for `gpt-5"` in the new file: it is gone, and a
request to `openai/gpt-5` would cost $0. Put the old file back afterwards.

Label your traffic. Send two requests through the lab, one with
`-H 'X-App-Name: script-a'` and one with `-H $'X-App-Name: \tscript-b\r\n'`, then:

```bash
sqlite3 /tmp/lab.db "select app, count(*) from requests group by 1;"
```

The second is stored as `script-b`. Open Overview, group by App, and see the
two side by side.

## Check yourself

1. Why use the provider's token count instead of counting tokens ourselves?
2. In an OpenAI-compatible stream, when does usage appear, and what must the
   gateway do to get it?
3. A client cancels halfway. What does the usage record contain?
4. Why one writer goroutine? Why batches?
5. Why may a log record be dropped but spend may not, and how is that
   achieved?
6. A model has a configured price, and OpenRouter also reports a cost.
   Which one is recorded, and why? When would a models.dev price be wrong?
7. models.dev stops listing a model you still use. What would go wrong if a
   refresh replaced the whole price table, and what does the gateway do
   instead?
8. Why may `X-App-Name` group spend but never decide access?

## Go deeper

Research document, sections 6.2, 11.4 and 14.
