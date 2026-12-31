# 0057. A provider the catalog does not know is priced by the model's maker

- Status: Accepted (amends 0027 and 0055)
- Date: 2026-12-31
- Learn: [09 Usage and cost](../../learn/09-usage-and-cost.md#where-the-price-comes-from)

## Context

A list price is looked up in the models.dev catalog by the gateway's
provider name and the upstream model name (ADR-0027). That works for
`anthropic`, `openai`, `groq` and every other provider models.dev lists
under the same name.

A **reseller** is a provider that sells other companies' models under its
own name. `exe-dev` is one: one URL for `claude-sonnet-5-6`,
`gpt-6.1-terra`, `xai/grok-4.5` and `fireworks/glm-5p3-flash`. models.dev
has no `exe-dev`, so every request through it was recorded with cost 0 and
`price_source = none`. Such requests slip past every budget (the problem
ADR-0042 describes for retired models), and `GET /v1/models` could not say
what these models cost or how large their context is.

The reseller reports no cost in its responses, and a model reached by its
dynamic name (`exe-dev/claude-sonnet-5-6`) has no configured model to put a
price on.

End-to-end testing also showed that this provider answers
`/v1/messages/count_tokens` for its Claude models, while the gateway
estimated instead (ADR-0055 chose that to keep the change small).

## Decision

1. `pricing.Table.Lookup` (and `Info`) first look under the provider's own
   name, as before. If the catalog has **no model at all** for that
   provider name, they guess the company that makes the model from its
   name and look there:

   | Upstream name | Looked up as |
   | --- | --- |
   | `vendor/model`, vendor is a catalog provider (`anthropic/`, `openai/`, `xai/`, ...) | `vendor` / `model` |
   | `fireworks/model` | `fireworks-ai` / `accounts/fireworks/models/model` |
   | `claude-*` | `anthropic` |
   | `gpt-*`, `chatgpt-*`, `o1`, `o3-mini`, ... | `openai` |
   | `gemini-*` | `google` |
   | `grok-*` | `xai` |

   The cost is still recorded with `price_source = models.dev`: it is a
   list price from that catalog.
2. A provider the catalog does know is never priced this way. If
   `openrouter` does not list a model, Anthropic's price for a model of the
   same name would be a wrong figure presented as a known one.
3. `POST /v1/messages/count_tokens` goes by the model's wire format, not the
   provider's kind: a `quirks.messages_models` model is counted by the
   provider. If the provider answers 404 (it has no such endpoint), the
   gateway estimates, as before. This replaces the last sentence of
   ADR-0055's second consequence.

## Alternatives considered

- **A provider setting, "price this provider like X"**: explicit, but a
  reseller sells several makers' models, so one value is not enough, and
  it is one more thing to fill in before costs are right.
- **Configure a price per model**: already possible and still wins over
  the catalog. It does not cover dynamic `provider/model` names, and it is
  work for every model the reseller adds.
- **A new price source (`maker`)**: says the price is a guess. Rejected
  for now: every `models.dev` price is already a list price that the real
  bill can differ from, and a new value touches the store, the UI filters
  and the docs for little gain.
- **Leave it at $0**: honest about not knowing, but budgets and the
  Overview then ignore real spend.

## Consequences

- Requests to a custom-named provider serving well-known models now have
  a cost, and count against budgets. An owner whose such provider is free
  (a local proxy to a subscription, say) sees list-price costs that were
  $0 before.
- The reseller may charge more or less than the maker's list price. The
  recorded cost is an estimate; a configured price on a model overrides
  it.
- The maker table is short and by hand. A model whose name matches none
  of it (`llama-3` on a custom provider) stays unpriced.
- `models.json` was rebuilt in the same change so that the built-in copy
  knows `claude-sonnet-5-6` and `claude-opus-5-6`.

## Revisit when

- A reseller reports its own cost in responses: read it, as for
  OpenRouter, and this guess no longer applies to it.
- The maker table needs more than a handful of entries.
