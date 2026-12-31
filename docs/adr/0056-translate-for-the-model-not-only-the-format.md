# 0056. A translated request leaves out what the named model rejects

- Status: Accepted
- Date: 2026-12-31
- Learn: [04 Translation](../../learn/04-translation.md#when-the-model-not-the-format-says-no)

## Context

An adapter translates for a wire format (ADR-0004). End-to-end tests of
ADR-0055 against a real upstream showed that the format is not enough:
newer models of the same format reject parameters older ones take, with
a 400.

| Sent by the gateway | Rejected by | The provider's answer |
| --- | --- | --- |
| `temperature`, `top_p` | Claude 4.7 and later | `temperature is deprecated for this model` |
| `thinking: {type: enabled, budget_tokens}` (from `reasoning_effort`) | Claude 4.7 and later | use `thinking.type.adaptive` and `output_config.effort` |
| `tool_choice` `any` / `tool` (from `required` / a named function) | Opus and Sonnet 5.5+, Fable and Mythos 5.1+ | `not supported for this model` |
| `max_tokens` on `/chat/completions` | OpenAI o-series and gpt-5 and later, on any host | use `max_completion_tokens` |

Most OpenAI clients send `temperature`, and every Anthropic client sends
`max_tokens`, so `/v1/chat/completions` to a current Claude model and
`/v1/messages` to a current GPT model on a reseller both failed for
ordinary requests.

## Decision

When the gateway *builds* a request (client and provider formats differ),
it reads the upstream model name and leaves out or rewrites what that model
rejects. It never does this to a forwarded body (same format): that is the
client's own request, and the provider's error is the right answer.

- Claude, by family and version parsed from the name (`parseClaudeModel`
  in `internal/llm/anthropic.go`):
  - 4.7+: `temperature` and `top_p` are not sent;
  - 4.6+: `reasoning_effort` becomes `thinking: {type: adaptive}` and
    `output_config: {effort}` (`minimal` maps to `low`); older models keep
    the thinking budget;
  - where forcing a tool is rejected: `tool_choice` becomes `auto` and one
    sentence asking for the call is added to the system prompt.
- OpenAI (`needsMaxCompletionTokens` in `internal/llm/openai.go`): a model
  named `o<N>...` or `gpt-<N>...` with N of 5 or more gets
  `max_completion_tokens`, on any host. `api.openai.com` always does.

Everything left out or weakened is listed in `X-Gateway-Dropped-Params`,
as for any parameter a provider cannot honour: never silently.

## Alternatives considered

- **Pass the 400 on.** Honest, but the client cannot fix it: an OpenAI SDK
  has no way to send Anthropic's `output_config`, and many tools always
  send `temperature`.
- **Retry without the parameter after a 400.** Doubles latency, needs each
  provider's error text, and counts a failure against the provider's
  health for a request that was never going to work.
- **A capability flag per model in the configuration.** Exact, but most
  models are reached as `provider/model` with no configuration at all
  (ADR-0018), and the owner would have to know each model's rules.
- **Ask the provider's models endpoint for capabilities.** Not every host
  has one (a reseller's list holds ids only), and it would put a lookup
  on the request path.

## Consequences

- Ordinary OpenAI-format requests work against current Claude models, and
  Anthropic-format requests against current GPT models on a reseller.
- The rules are a table of name patterns that has to follow the vendors.
  A name the parser does not know gets the older request, which is what
  happened before.
- A forced tool call on the newest Claude models is now a strong request,
  not a guarantee; the header says so.
- Tests: `TestAnthropicRequestForNewerClaude`, `TestParseClaudeModel` and
  `TestNeedsMaxCompletionTokens` in `internal/llm/provider_test.go`.

## Revisit when

The table needs a third vendor or changes more than a few times a year:
then capabilities belong in the pricing catalogue (ADR-0027), which is
already refreshed from models.dev.
