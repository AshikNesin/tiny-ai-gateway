# 0037. Shared rules live in the package that owns them, not in main or the HTTP layer

- Status: Accepted (amended by 0048)
- Date: 2026-12-13
- Learn: [05](../../learn/05-config-and-snapshots.md#one-way-in-a-deep-module)

## Context

An end-to-end pass over the gateway (CLI, API, admin page against
`mockllm`) and a read of the code found the same rules written in several
places:

- Loading the stored configuration (rows, then `File`, then a snapshot
  built with the stored keys) was done in `server/state.go` four times and
  twice more in `cmd/tiny-ai-gateway/main.go`. `check` compiled with no
  keys, the others with the keys table.
- `server.CreateKey` lived in the HTTP package only so that `main` could
  reach it. Key status (active, revoked, expired) and the retention rule
  ("a body never outlives its request row") were in `main`, which has no
  tests.
- The gateway's own error bodies in Anthropic's shape were written twice,
  and had drifted: the Anthropic passthrough answered 503 with `api_error`,
  `/v1/messages` with `overloaded_error`.
- The list of `fallback_on` class names was typed out in `adminconfig.go`,
  and `config.Build` accepted any string, so `rate_limit` (for
  `rate_limited`) turned fallback off without a word.

## Decision

Each shared rule gets one home, in the package that owns the concept, and
every caller goes through it:

| Rule | Home |
| --- | --- |
| Load, check, import the stored configuration | `config.Load`, `config.Compile`, `config.Import` (`internal/config/stored.go`) |
| Create a virtual key | `auth.Create` (`internal/auth/create.go`) |
| Key status | `db.KeyRecord.Status` |
| Retention | `db.Prune` |
| Error bodies per wire format | `internal/edge/errors.go` (OpenAI, Anthropic, Gemini) |
| Failure classes a route may fall back on | `schema.FallbackClasses`, enforced by `config.Build` |
| One upstream attempt: send, classify, tell the breaker | `Server.send` (`internal/server/send.go`), added the same day |
| Ending a unified request (log, then error in the client's format if nothing was sent) | `call.settle` |

`cmd/tiny-ai-gateway` keeps flag parsing and wiring only. Behaviour changes
that follow: a `fallback_on` typo is now a config error; the Anthropic
passthrough uses the same error types as `/v1/messages` (503 is
`overloaded_error`).

## Alternatives considered

- **A new `store` package** wrapping `*db.DB` with the config operations.
  It would add a type and a package for three functions; `internal/config`
  already imports `db` and already owns `File` and `Build`.
- **Leave it, add tests for each copy.** Tests would pin the copies but not
  stop the next one; the drift in the error types shows how copies diverge.
- **Accept unknown `fallback_on` names and log a warning.** A warning at
  start is easy to miss; the config is otherwise strict (unknown YAML
  fields are already refused).

## Consequences

- One test of `config.Import` covers the CLI and first-start import.
- A stored configuration with a misspelled `fallback_on` no longer loads.
  The error names the route and the six valid names, so the fix is one
  edit and `config import -replace`.
- `main.go` is shorter and has nothing in it worth testing.

## Revisit when

`server.State` grows more callers outside the HTTP layer; then the
snapshot-holding part may deserve its own package too.
