# 0046. Clients may name themselves with X-App-Name

- Status: Accepted
- Date: 2026-12-19
- Learn: [09 Usage and cost](../../learn/09-usage-and-cost.md), section "Which app"

## Context

The request log says which key made a request. One key is often shared by
several tools on one machine (Claude Code, a script, an editor), and the
owner wants to know which tool spent what without a key per tool.

## Decision

A client may send `X-App-Name`. The gateway strips control characters, trims
spaces, keeps at most 100 characters (runes) and stores it in the request
log's new `app` column (migration 006). The admin page shows it, filters by
it (`app:` in the Requests query, `?app=` on the API) and groups usage by it.
It is a label only: no limit, permission or price depends on it.

Only this header is read. No `User-Agent` parsing and no fallbacks to other
headers.

## Alternatives considered

- **Parse `User-Agent`.** Every SDK sets one, but they name the SDK, not the
  tool, and change with every release.
- **A key per tool.** Works today, and stays the way to give tools different
  limits; too heavy just to label traffic.
- **Accept several headers (`X-Title`, `HTTP-Referer` as OpenRouter does).**
  More to explain for little gain.

## Consequences

- Tools that can set headers get per-app usage at no cost; others show as
  "(no X-App-Name)".
- The value is client-chosen: it is not proof of which app called.

## Revisit when

A popular tool sets a different standard header for the same purpose.
