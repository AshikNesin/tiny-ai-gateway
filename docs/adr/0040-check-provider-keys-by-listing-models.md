# 0040. A provider's key is checked by listing its models; key allowlists are picked

- Status: Accepted
- Date: 2026-12-13
- Learn: [14](../../learn/14-the-admin-ui.md#checking-a-providers-key), [06](../../learn/06-auth-and-virtual-keys.md#changing-a-key)

## Context

Two places on the admin page let a mistake pass until the first request:

- A provider saved with a wrong key looked fine. The first chat request
  failed with 401, often from an app, far from the form.
- A key's models list was a comma-separated text box. ADR-0038 refuses an
  unknown provider, but you still had to know and type every route, model
  and `provider/*` name.

ADR-0039 added `GET /admin/api/config/providers/{name}/models`, which asks
the provider for its model list with the provider's key.

## Decision

- **The model list is the key check.** It needs the key, costs nothing
  (no tokens), and the answer (the models) is what you want next anyway.
  No separate "verify key" endpoint.
- The Providers table has a **Key** column: "✓ 87 models", or the
  provider's own error ("401: Incorrect API key provided: [the key]"),
  with a button to check again. The check runs when the page opens and is
  cached by the page for five minutes, shared with "Add models".
- After **adding** a provider, the dialog moves straight to "Pick models
  for <provider>", which shows the key result and the list. "Skip" closes
  it. Saving a provider clears its cached check, so a fixed key is
  checked again.
- Error messages from the provider have the key replaced by `[the key]`
  before they leave the gateway: OpenAI echoes the key it was given.
- A gateway key's **models list is picked**: routes, models and
  `provider/*` from the config, and a provider's own models after typing
  `openai/`. Typing still works. A `provider/...` name with an unknown
  provider cannot be added, so the ADR-0038 error is now rare.

## Alternatives

- **A dedicated check (a one-token chat request).** Proves the key can
  chat, but costs money, needs a model name, and says nothing the model
  list does not for a key that is simply wrong.
- **Refuse to save a provider whose key fails.** A local server may be
  down while you set it up, and a key in an environment variable may be
  set later. Saving and saying what failed is more useful.
- **Check only on demand.** Fewer upstream calls, but the point is to see
  a broken key without thinking to look.

## Consequences

- Opening the Providers page makes one request per provider (then none
  for five minutes). It is never on the request path (ADR-0011).
- A provider without a list endpoint shows as failed even when chat
  works. The error says what it answered, and "Add models" still offers
  models.dev's list and typed names.
