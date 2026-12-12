# 0030. Connect asks for nothing: a key placeholder, a real model, official logos

- Status: Accepted (amends 0029)
- Date: 2026-12-12
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "Connecting an app"

## Context

ADR-0029 added the Connect page with two fields on top: paste a gateway
key, pick a model. Using it, the owner found both were friction:

- Pasting a key into the admin page just to copy it out again is a step
  with no payoff. The person reading the snippet knows their key.
- On an install with no routes or models configured, the model box showed
  `zai-coding-plan/<model>`: every snippet then needed a second edit.
- Generic icons made the agent grid slower to scan than the agents' own
  logos, which people recognise at a glance.

## Decision

- **No key field.** Snippets on the Connect page always say
  `<your-gateway-key>`; a line above the grid says to swap in a key from
  the Keys page. The "Key created" dialog still fills in the real secret,
  because it has it.
- **A real model by default.** `GET /api/config/all` gains two lists:
  `used_models` (what apps sent in the last 30 days, as a configured
  model's name or `provider/model`, most used first) and
  `provider_models` (per enabled provider, the models the pricing catalog
  from models.dev knows). The page picks the first of: routes, configured
  models, used models, catalog models. All of them are offered as
  suggestions in the model box, which stays a free text field.
- **Official logos**, as inline SVG components in
  `web/src/components/agent-logos.tsx`, drawn in `currentColor` where the
  mark allows so they follow the light and dark themes. Nothing is fetched
  from the agents' sites: the page works offline and the
  Content-Security-Policy stays as it is (`img-src 'self' data:`).

## Alternatives considered

- **Keep the key field but make it optional.** Still a field to read and
  skip on every visit, for a fill-in the reader can do in the target file.
- **Default to the first catalog model alphabetically without
  `used_models`.** Real, but often an old model; what the owner already
  sends is a better guess.
- **Load logos from each agent's website.** Always current, but breaks
  offline use and needs a wider CSP.
- **An icon library's brand icons.** lucide does not carry these marks.

## Consequences

- The snippets on the Connect page never contain a secret, so a
  screenshot of the page is safe to share.
- `api/config/all` does one more read of the request log (already done for
  `unpriced`; the result is shared).
- Logos are third-party trademarks shown to identify each agent; when an
  agent rebrands, its SVG in `agent-logos.tsx` needs replacing.

## Revisit when

An agent can read its config from a URL or a one-line command; then the
page can offer that instead of a file to edit.
