# 0035. A playground on the admin page, running as its own identity

- Status: Superseded by 0047
- Date: 2026-12-13
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "The playground"

## Context

The owner wants to try a model by hand: write a system message and a
conversation, pick a model, set temperature and the like, and watch the
answer stream in, as provider consoles do. The gateway's chat route needs
a virtual key, but the gateway stores only key hashes, so the admin page
has no key it could send.

## Decision

A **Playground** page (`web/src/pages/Playground.tsx`) and one admin route,
`POST /admin/api/playground/chat` (`internal/server/playground.go`).

- The route takes an OpenAI Chat Completions body and runs it through
  `unifiedChat`, the same code as `/v1/chat/completions`: routing,
  fallbacks, retries, translation, streaming and the request log. What the
  playground shows is what an app would get.
- The admin token (or loopback, with none set) proves who is asking, so
  the call runs as a **built-in identity** instead of a virtual key: key id
  `playground`, every model, no rate limits or budget, the gateway's
  default body size limit. Real key ids are 8 base62 characters, so this
  id cannot collide with one.
- Requests are logged with mode `playground` and key `playground`, so they
  show on the Requests and Overview pages and count in spend like any
  other. Bodies are not stored (ADR-0028: storing is opt-in).
- The page reads the stream itself (`fetch` plus a small SSE reader in
  `web/src/lib/playground.ts`) and shows the reasoning a provider sends in
  a fold above the answer. Settings left empty are not sent, so each
  provider uses its own default. A Code tab shows the same request as
  Python, TypeScript or curl against `/v1`, with the key placeholder
  (ADR-0030). The page's work is kept in the browser's local storage.

## Alternatives considered

- **Ask for a virtual key on the page.** Honest about limits, but the
  owner has to paste a secret each time, and it would sit in the browser.
- **Create a hidden real key for the admin page.** A secret to store and
  rotate, and a row on the Keys page nobody made.
- **Reuse the "Test" button's code (`adminTestModel`).** That calls one
  deployment directly, without routing or streaming; the playground would
  then show something an app never sees.

## Consequences

- Anyone with the admin token can spend money on any model without key
  limits. They could already create a key with no limits, so this adds no
  power, only convenience.
- The admin side now streams long responses; it uses the same write
  timeouts as `/v1`.

## Revisit when

The playground needs tools, images or the Anthropic format, or several
models side by side.
