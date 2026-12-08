# 0025. The gateway does not start without `TINY_AIGW_SECRET_KEY`

- Status: Accepted
- Date: 2026-12-08
- Learn: [12 Security](../../learn/12-security.md)
- Amends: [0022](0022-provider-keys-at-rest.md)

## Context

ADR-0022 made the master key optional: without `TINY_AIGW_SECRET_KEY` the
gateway ran, but the admin page refused pasted provider keys and asked for
the variable and a restart. The end-to-end run (journal, 2026-12-07) found
that the one step a new user could not finish from the page. Two ways out
were considered; the owner chose to require the key.

## Decision

`tiny-ai-gateway serve` checks `TINY_AIGW_SECRET_KEY` before it opens the
database or a port. When it is missing or empty, the gateway exits with a
message that says what the key is for and how to make one
(`openssl rand -base64 32`).

The variable stays an environment variable only, with no flag, as ADR-0022
decided (a flag's value is visible in the process list). The other commands
(`check`, `keys`, `config`) do not require it; they need it only when they
read a stored key, and say so then.

With the key always present, pasting a provider key on the admin page
always works, so the page no longer has a "cannot store keys" mode, and the
admin API no longer reports `can_store_keys`.

## Alternatives considered

- **Optional, as in ADR-0022.** Fewer steps to the first start, but the
  first pasted key needs a restart, and the gateway behaves differently
  depending on a setting the user may not know about.
- **Generate a key file next to the database on the first run.** Built and
  then dropped: no setup, but the data folder would hold the encrypted keys
  and the key that opens them side by side, so a copy of the folder would
  reveal every pasted key. ADR-0022 rejected it for that reason, and it
  stays rejected.

## Consequences

- Every way of running the gateway sets one more variable: the quick start,
  the labs in `learn/`, `docker run -e`, the deploy platform.
- An existing install that never set the variable stops starting after this
  change; the message says what to set. Installs without stored keys can use
  any new value.
- The page behaves the same everywhere: a pasted key is always encrypted.
- Losing the variable still loses the pasted keys (ADR-0022). Keep a copy in
  a password manager or the platform's secret store.

## Revisit when

The gateway gets a key rotation command, or runs where a secret manager is
available.
