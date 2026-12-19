# 0047. Remove the playground

- Status: Accepted (supersedes 0035)
- Date: 2026-12-19
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md)

## Context

The playground (ADR-0035) let the owner chat with a model from the admin
page, as a built-in identity or as a chosen key. It was the largest single
page of the UI and needed its own admin route, identity and request mode. In
practice models are tried from the real tools, and the Models page's Test
button checks that a model answers.

## Decision

Remove the playground page and `POST /admin/api/playground/chat`. Old links
to `/admin/playground` land on Requests. Request rows with mode `playground`
written before stay readable.

## Alternatives considered

- **Keep it.** About 600 lines of UI and a second way into the unified
  handler to maintain for a feature that duplicates the tools.

## Consequences

- Trying a conversation means using a real client (or `curl`, shown on the
  Overview page).
- One identity and one request mode fewer.

## Revisit when

The owner misses it, for example to compare models side by side.
