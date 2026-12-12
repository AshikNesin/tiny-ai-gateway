# 0033. A request opens in a panel that slides in from the right

- Status: Accepted (amends 0031)
- Date: 2026-12-12
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "Reading a request"

## Context

ADR-0031 opened a request's detail under its row, inside the table. With
real agent traffic that was cramped: the panes were as wide as half the
table, long prompts wrapped every few words, and the rows below were
pushed far down the page. The owner asked for the detail to slide in from
the right instead.

## Decision

Clicking a row opens a panel that slides in from the right edge, over the
list (`RequestSheet` in `web/src/components/RequestDetail.tsx`):

- It is **not modal**. The list stays usable: clicking another row shows
  that request in the panel, clicking the open row again closes it, and the
  open row is marked. Esc or the close button closes it.
- It is about 56rem wide; **Expand** widens it to the whole window. The
  request and response sit one above the other when narrow and side by
  side when wide. A **container query** (`@container`, `@4xl:`) decides
  this from the panel's own width, not the window's.
- The header holds the model, the HTTP status, the log id, `k`/`j`
  (newer, older), Expand, Share and close. The body scrolls.
- One request is open at a time; the full-screen dialog is gone (Expand
  replaces it).

Built on Radix's Dialog primitive (already a dependency through the groot
kit) with `modal={false}`; the groot kit has no side panel component.

## Alternatives considered

- **Keep rows opening in place.** Lets several be open at once, but each
  is narrow, and the list moves.
- **A modal side panel with a dimmed backdrop.** Simpler focus handling,
  but then looking at the next request means closing and reopening.
- **A second route (`/requests/:id`).** Good for links, but leaves the
  list; `?id=` already gives a link.

## Consequences

- Comparing two requests side by side is no longer possible; `j`/`k`
  flips between them quickly instead.
- Refreshing still pauses while a request is open.

## Revisit when

The owner wants to compare requests side by side, or the panel needs to
stay open across pages.
