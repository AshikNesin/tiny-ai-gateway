# 0007. Virtual keys are prefixed, random and stored as SHA-256

- Status: Accepted
- Date: 2026-12-06
- Learn: [06 Auth and virtual keys](../../learn/06-auth-and-virtual-keys.md)

## Context

Clients must not hold provider keys. They hold a gateway-issued key instead.
That key is checked on every request, so the check must be fast, and the
stored form must be useless to someone who reads the database.

## Decision

- Format: `tgw_<keyid>_<secret>`. `keyid` is 8 base62 characters and public.
  `secret` is 32 bytes from `crypto/rand`, base62-encoded.
- Store `SHA-256(secret)` only. Show the full key once, at creation.
- Authenticate by looking up `keyid` in the snapshot map and comparing hashes
  with `subtle.ConstantTimeCompare`.

## Alternatives considered

- **bcrypt or Argon2.** These are deliberately slow to protect low-entropy
  human passwords against guessing. A 256-bit random secret cannot be guessed,
  so slowness buys nothing and would add milliseconds to every request.
- **Store keys in plain text.** A database leak would leak every key.
- **JWTs.** Self-contained and verifiable without lookup, but revocation needs
  a lookup anyway, tokens are long, and limits would have to be baked in or
  looked up regardless.
- **No public id; look up by hash.** Works, but then logs can only show a hash
  prefix. A separate public id is clearer in logs and UIs.
- **Plain `==` comparison.** Comparison time can reveal how many leading bytes
  matched. Constant-time comparison removes the question.

## Consequences

- Authentication is a map lookup and one hash: no I/O.
- A lost key cannot be recovered, only replaced.
- The `tgw_` prefix makes leaked keys findable by secret scanners.

## Revisit when

Keys need to be verified by a party other than the gateway.
