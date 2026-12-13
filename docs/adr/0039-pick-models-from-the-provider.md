# 0039. New models are picked from the provider's own list

- Status: Accepted
- Date: 2026-12-13
- Learn: [14](../../learn/14-the-admin-ui.md#picking-a-model)

## Context

Adding a model on the Models page meant typing its exact upstream name
(`gpt-4.1-mini`, `claude-haiku-4-5-20251001`) after a trip to the
provider's docs, one model per dialog. The gateway already had a key for
the provider and a list of models with prices (models.dev), but the form
used neither.

## Decision

- `GET /admin/api/config/providers/{name}/models` asks the provider for
  its model list with the provider's first key (`provider.ListModels`:
  `GET /models` for OpenAI-compatible, `/v1/models` for Anthropic,
  `/v1beta/models` for Gemini), with a 10 second limit. Each model comes
  with its models.dev list price when known.
- When the provider cannot be asked (no key, a bad key, a server without
  a list endpoint) the answer is models.dev's list for that provider, and
  `error` says why. The page shows that sentence.
- The "Add models" dialog is a searchable checklist over that list. Any
  other name can still be typed and added. Several models can be added at
  once; each gets its own name, prefixed with the provider when the name
  is taken, so adding never replaces an existing model.
- Prices are not copied into the configuration. An empty price already
  falls back to models.dev at request time (ADR-0027), and a copy would
  go stale when prices change.

## Alternatives

- **models.dev only.** No upstream call, but it misses fine-tunes, local
  servers (Ollama, vLLM) and models newer than the catalog, and lists
  models a key cannot use.
- **Provider only.** Exact, but a fresh provider with a wrong key would
  show an empty list and no help.
- **A typeahead on the old text box, one model at a time.** Smaller, but
  setting up a provider usually means adding a handful of models.

## Consequences

- Opening the dialog makes one request to the provider, cached for five
  minutes by the page. It is never on the request path (ADR-0011).
- A multi-model add is several saves in a row, each on the version the
  last one returned. If one fails, the ones before it stay, and the
  dialog says which were added.
