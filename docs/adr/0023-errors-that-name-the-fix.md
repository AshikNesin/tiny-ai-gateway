# 0023. A provider refusing the gateway's key is a 502, and errors name the fix

- Status: Accepted
- Date: 2026-12-07
- Learn: [06 Auth and virtual keys](../../learn/06-auth-and-virtual-keys.md#whose-key-failed)

## Context

An end-to-end run as a new user showed that most of the friction came from
error messages that were correct but did not say what to do:

- When a provider answered 401 or 403 (the provider key the operator
  configured is wrong or expired), unified routes passed that status on.
  A client SDK reads 401 as "your API key is wrong", so the app's developer
  looked at their gateway key, which was fine. Two keys exist on a gateway
  request; the status pointed at the wrong one.
- "unknown model nope" gave no hint of which names work.
- "malformed API key" did not say that a provider key had been sent where a
  gateway key belongs, which is the usual cause.
- "no available deployment for X" did not say that X had been paused after
  failures, or where to look.

## Decision

On unified routes (`/v1/chat/completions`, `/v1/messages`,
`/v1/embeddings`), a provider's 401 or 403 becomes **502 Bad Gateway** with a
message that names the provider and says to check its key on the admin page.
The type stays `upstream_auth`. The request log stores the same message.

Every error the gateway writes itself says what would work: unknown models
list the providers and the configured names, key errors say a gateway key
starts with `tgw_`, a paused route says it will be tried again and points at
the Status tab.

Passthrough routes are unchanged: they return the provider's own status and
body, because a native SDK on a passthrough route expects the provider's
behaviour exactly.

## Alternatives considered

- **Keep passing 401 through.** Faithful to the provider, but it blames the
  wrong key, and the client cannot fix it anyway: only the operator can.
- **500.** Says "the gateway broke", which is less true than 502 ("the
  server behind the gateway gave a bad answer") and makes SDKs retry less
  sensibly.
- **Keep messages short and put the help in the docs.** The person reading
  an error is often in a terminal or a log viewer, not in the docs.

## Consequences

- An app sees 502 for a misconfigured provider key, which SDKs treat as a
  server-side failure. The fix is on the operator's side, which is correct.
- Error messages are longer. They stay one line and never contain secrets
  or prompts.
- Tests check the wording of a few messages, so rewording them means
  updating tests.

## Revisit when

A client needs to tell "provider key refused" apart from other 502s by
status alone. The `type` field (`upstream_auth`) already does that.
