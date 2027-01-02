# 0058. The admin page loads the Quickfix feedback widget from rocket.ashiknesin.com

- Status: Accepted
- Date: 2027-01-02
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md#a-strict-content-security-policy)

## Context

The owner wants a feedback button inside the admin UI so the people who use
the gateway can report a bug or suggest a change without leaving the page.
Quickfix is a hosted widget: its script is loaded from
`https://rocket.ashiknesin.com` and posts feedback back to the same origin
under `/x/io.nesin.quickfix/api/v1/`. The admin page is served with a strict
Content-Security-Policy, so neither the script nor its API calls load until
the policy names that origin.

The widget runs in a page that also holds the operator's admin token in
`localStorage`. It only sends its own form fields to its own origin and its
network calls use `credentials: "omit"`; the admin token is not sent to it.
Still, a third-party script in the admin page is code the gateway does not
control, and the owner accepted that trade-off for feedback.

## Decision

`web/index.html` includes the Quickfix `<script>` tag (app id
`01a2d5ce-fd63-73e7-8caf-7d1fb2f35623`, `async`), so both the Vite dev server
and the built page embedded in the binary load it. The CSP in
`internal/gateway/spa.go` is widened by exactly what the widget needs:

    default-src 'self'; script-src 'self' https://rocket.ashiknesin.com;
    style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:;
    connect-src 'self' https://rocket.ashiknesin.com; frame-ancestors 'none'

`script-src` allows the widget script; `connect-src` allows its API calls
(and keeps `'self'` for the admin API); `blob:` in `img-src` lets it preview
images picked in the browser. `default-src 'self'` and
`frame-ancestors 'none'` stay as they were.

## Alternatives considered

- **Loosen the policy to `https:` or `*`**: would let any site's script run
  in the admin page. Rejected; only this one origin is named.
- **Do not load the widget**: the owner asked for it explicitly.

## Consequences

The gateway now depends on rocket.ashiknesin.com being reachable for the
feedback button to appear; if it is not, the rest of the admin page works as
before. Any page loaded by the widget must keep to that one origin.

## Revisit when

- The widget is removed or hosted elsewhere: drop the tag and its origins.
- A different third-party script is added: it gets its own ADR and origin.
