# 0022. Provider keys: environment references, or pasted and stored encrypted

- Status: Accepted; amended by [0025](0025-master-key-required.md): the variable is now required to start
- Date: 2026-12-07
- Learn: [12 Security](../../learn/12-security.md)

## Context

With providers set up on the admin page (ADR-0021), the natural way to give a
provider its API key is to paste it into the page, as in a hosted gateway's
dashboard. Until now keys were never stored by the gateway: the config held a
reference such as `env:ANTHROPIC_API_KEY` and the value came from the
environment. Storing pasted keys in SQLite means the database file, and every
backup of it, would hold the keys that spend money.

## Decision

Both ways are supported, and a provider can mix them:

- **References**, as before: `env:NAME` or `file:/path`. Nothing secret is
  stored. This stays the default for the built-in providers.
- **Pasted keys** are encrypted before they are saved, and stored as an
  `enc:...` reference. The page never shows them again; it shows "stored
  (encrypted)", and keeps a key on edit by its position, never by its value.

Encryption is AES-256-GCM from Go's standard library. The key comes from the
`TINY_AIGW_SECRET_KEY` environment variable (any text; SHA-256 turns it into the
32 bytes AES-256 needs, so it should be long and random). Each value gets a
fresh random 12-byte nonce, stored in front of the ciphertext. GCM also
detects tampering: a changed byte fails to decrypt instead of producing a
wrong key.

Without `TINY_AIGW_SECRET_KEY` the page refuses pasted keys and says how to turn
it on; references keep working.

The variable is `TINY_AIGW_SECRET_KEY`, with the same `TINY_AIGW_` prefix as
every other setting. It has no command-line flag on purpose: a flag's value shows in the process list (`ps`) to every user of
the machine.

## Alternatives considered

- **References only.** Nothing secret in the database, but the operator has to
  set an environment variable and restart for every new provider, which is
  the opposite of what was asked.
- **Pasted keys stored in plain text.** Simplest, and the database is already
  private. But databases get copied into backups, bug reports and other
  machines, and a plain key in a copy is spendable by whoever has it.
- **A key file generated next to the database.** No setting needed, but a
  backup of the data directory would carry both the lock and the key.
- **An external secret manager** (Vault, a cloud KMS). The right answer for
  a team; a dependency and a service too many for one operator.

## Consequences

- A copy of the database alone does not reveal pasted keys; the master key
  must be kept separately (the deploy platform's secrets, a password
  manager).
- Losing or changing `TINY_AIGW_SECRET_KEY` makes stored keys unreadable. The
  gateway then refuses to start with a message naming the variable; paste
  the keys again or restore the old value. There is no key rotation command
  yet.
- An exported YAML file carries stored keys as ciphertext, which opens only
  with the same master key.
- The encryption protects data at rest, not a running gateway: a process
  that can read its memory or environment can read the keys.

## Revisit when

The master key needs rotating, or the gateway runs where an external secret
manager is already available.
