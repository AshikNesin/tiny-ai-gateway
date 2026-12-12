# 0031. The Requests page is a log explorer: a time window on the server, a query language in the browser

- Status: Accepted (how a request opens amended by 0033)
- Date: 2026-12-12
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "Reading a request"

## Context

The Requests page showed the newest 200 rows with two dropdowns (key,
outcome) and opened a request in a dialog. Using it next to Cloudflare's AI
Gateway logs, the owner found it slower to work with:

- No time window. "What happened this morning?" meant scrolling, and 200
  rows is often less than a day.
- No way to ask for "the slow ones" or "the big prompts": only errors or
  not.
- A dialog hides the list, so comparing two requests meant opening and
  closing it in turn.
- The stored bodies showed as plain indented text: a 200 KB agent prompt
  is a wall, and finding `usage` in a stream of 400 events meant reading
  all of them.

## Decision

The page becomes a small log explorer, modelled on Cloudflare's AI Gateway
logs:

- **Time window on the server.** `GET /api/requests` takes `since` (`15m`,
  `24h`, `7d`, the same format as `/api/usage`). Without it, the newest rows
  of all time, as before. The page asks for up to 1,000 rows (the server's
  cap) in the chosen window; the default window is the last 24 hours.
- **A query language in the browser** (`web/src/lib/logQuery.ts`):
  `word`, `field:text`, `field>n` (`<`, `>=`, `<=`, `=`), `-word` or `NOT`
  to exclude, quotes for spaces. It filters the rows already fetched. The
  query, key and window live in the URL, so a filtered view is a link.
- **Rows open in place.** Clicking a row opens its detail under it; several
  can be open. An Expand button shows one full screen, where `j`/`k` step
  through the list. A Share button copies `/admin/requests?id=…`.
- **Bodies as JSON trees** (`web/src/components/JsonView.tsx`), written by
  hand: foldable, coloured by type, with a filter that keeps only matching
  branches. A streamed response is shown as `{ "streamed_data": [...] }`,
  one entry per event.
- Totals over the rows on screen (count, errors, tokens, cost, median and
  95th-percentile duration) sit above the table, and follow the search.

## Alternatives considered

- **Send the query to the server and turn it into SQL.** Exact over any
  window, but a parser in Go, a mapping to columns, and care against
  injection, for a list that is at most a thousand rows. The browser
  filters a thousand rows in well under a millisecond. Revisit below.
- **A JSON viewer library** (react-json-view and similar). They work, but
  each is bigger than our whole viewer, styles itself outside the theme,
  and is a dependency to audit (ADR-0013). A foldable tree is about 150
  lines.
- **Keep the dialog as the only detail view.** Simpler, but it hides the
  list, which is the point of a log page. The dialog stays, as Expand.
- **Facet sidebar with counts per model, key, status.** Useful, but the
  hover filters on each cell and the quick queries give most of that with
  no extra panel; not worth the space yet.

## Consequences

- A query only sees the rows fetched: in a busy window it searches the
  newest 1,000, and the totals say "newest 1,000 only" when the cap is hit.
  Narrowing the window or the key (both server-side) fixes that.
- Old links with `?show=errors` still work: they become `status:error`.
- A shared link opens only if the request is inside the window the page
  loads; otherwise the page says so.
- The detail fetches the body once per request (React Query caches it), so
  opening many rows costs one request each, as the dialog did.

## Revisit when

A window routinely holds more than 1,000 requests and the owner searches
for something older than the newest 1,000: then move the query to the
server (`q=` on `/api/requests`) and keep the same language.
