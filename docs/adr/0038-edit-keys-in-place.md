# 0038. A key's settings can be edited in place; its allowlist is checked against the providers

- Status: Accepted
- Date: 2026-12-13
- Learn: [06](../../learn/06-auth-and-virtual-keys.md#changing-a-key)

## Context

A UI pass found two frictions on the Keys page:

- A key's name, models, limits and budget could not be changed. The only
  way was to revoke the key and create a new one, which means handing the
  new secret to every app that used the old one.
- A typo in the models list (`mok/*` for `mock/*`) was accepted. The key
  then got 403 on every request, and nothing said why.

## Decision

- `PUT /admin/api/keys/{id}` (and `auth.Update`) replaces a key's name,
  models, RPM, TPM and monthly budget. The id, the secret, the expiry and
  the body-storage switch stay as they are. The gateway picks the change
  up within about a second, like any key change.
- When a key is created or edited, each `provider/...` entry in its models
  list must name a configured provider (`Snapshot.CheckAllowlist`). Other
  entries are not checked: a route or model name may be added later, and
  refusing it would force an order on setup.

## Alternatives

- **Revoke and recreate only.** Simpler, and every change gets a new
  secret, but it breaks every app that holds the key for a settings
  change that is not about trust. Rotating a secret is a separate act.
- **Check every entry against routes and models.** Catches more typos but
  refuses keys made before their routes, and a route rename would leave
  keys that can no longer be saved.

## Consequences

- An edit never changes who holds the key, so it needs no new secret.
- The CLI (`keys create`) runs the same check when it can load the
  configuration; when it cannot, it skips the check rather than fail.
