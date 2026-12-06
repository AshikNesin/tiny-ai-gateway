# 02. LLM APIs

*Status: built (`internal/provider`).*

## The problem

"Send a chat message to a model" looks the same everywhere and is different
everywhere. The gateway has to know the differences exactly, because its job
is to hide them.

## The idea

Every chat API has the same five parts. Learn the parts once, then each
provider is a row in a table.

1. **Where and how you authenticate.**
2. **How the conversation is shaped**: the system prompt, user and assistant
   turns.
3. **How tools are called**: the model asks to run a function, you return the
   result.
4. **How the answer streams.**
5. **How usage and errors are reported.**

| Part | OpenAI Chat Completions | Anthropic Messages | Gemini (AI Studio) |
| --- | --- | --- | --- |
| Endpoint | `POST /v1/chat/completions` | `POST /v1/messages` | `POST /v1beta/models/{model}:generateContent` |
| Auth | `Authorization: Bearer` | `x-api-key` plus `anthropic-version` | `x-goog-api-key` |
| System prompt | A message with `role: system` | Top-level `system` field | `systemInstruction` |
| Assistant role name | `assistant` | `assistant` | `model` |
| Content | `content` string or parts | `content` blocks | `parts` |
| Tool call from the model | `message.tool_calls[]`, arguments as a JSON **string** | `tool_use` block, input as a JSON **object** | `functionCall` part, args as an object |
| Tool result back | A message with `role: tool` | A `tool_result` block inside a **user** message | `functionResponse` part |
| `max_tokens` | Optional | **Required** | Optional |
| Streaming | SSE, `data:` lines only | SSE with named events | SSE with `?alt=sse` |
| Usage fields | `prompt_tokens`, `completion_tokens` | `input_tokens`, `output_tokens` | `promptTokenCount`, `candidatesTokenCount` |
| Error body | `{"error":{"message","type","code"}}` | `{"type":"error","error":{...}}` | `{"error":{"code","message","status"}}` |
| Overload signal | 429, 503 | 429, **529** | 429 (`RESOURCE_EXHAUSTED`) |

Many other providers (OpenRouter, Groq, Together, DeepSeek, Mistral, Ollama,
vLLM) copy the OpenAI column. That is why the OpenAI shape is the common
language, and why one "OpenAI-compatible" adapter covers most of them.

## A worked example

The same request, "what is the weather in Chennai?", with one tool.

OpenAI shape:

```json
{
  "model": "gpt-4o",
  "messages": [
    {"role": "system", "content": "Be brief."},
    {"role": "user", "content": "Weather in Chennai?"}
  ],
  "tools": [{"type": "function", "function": {"name": "get_weather",
    "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}}]
}
```

Anthropic shape:

```json
{
  "model": "claude-sonnet-5-5",
  "max_tokens": 1024,
  "system": "Be brief.",
  "messages": [
    {"role": "user", "content": "Weather in Chennai?"}
  ],
  "tools": [{"name": "get_weather",
    "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}}}]
}
```

What moved: the system prompt left the message list; `max_tokens` appeared
because Anthropic requires it; the tool definition lost a wrapper and
`parameters` became `input_schema`.

Now the model's reply asking for the tool.

OpenAI: `"tool_calls":[{"id":"call_1","function":{"name":"get_weather","arguments":"{\"city\":\"Chennai\"}"}}]`

Anthropic: `"content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Chennai"}}]`

Look at the arguments. OpenAI sends a **string that contains JSON**. Anthropic
sends **JSON**. The text inside is identical; one is wrapped in quotes and
escaped. So the gateway never needs to understand tool arguments. It keeps
them as raw bytes and quotes or unquotes them.

## The traps

- **Role alternation.** Anthropic and Gemini require user and assistant turns
  to alternate. OpenAI allows several `tool` messages in a row. Translating
  means merging consecutive same-role messages into one.
- **Streaming tool calls.** OpenAI and Anthropic stream arguments as JSON
  *fragments*. Gemini sends each call *whole*. The translator handles both.
- **Usage in streams.** OpenAI only sends usage in a stream if you ask with
  `stream_options.include_usage`. The gateway always asks.
- **Stop reasons.** `end_turn`, `stop`, `STOP`; `max_tokens`, `length`,
  `MAX_TOKENS`; `tool_use`, `tool_calls`. Four meanings, many spellings.
- **Errors mid-stream.** After a 200, Anthropic can still send an `error`
  event inside the stream.

Providers change these shapes. Before writing an adapter, check the provider's
current documentation and record real responses as fixtures (chapter 13).

## In this codebase

- `internal/provider/openai.go`, `anthropic.go`, `gemini.go`: one file per
  dialect, each implementing the `Adapter` interface in `provider.go`.
- `internal/schema`: the common shape they all convert to and from.
- `internal/mockllm`: a fake server that speaks all three dialects. Reading
  it is a compact tour of the three wire formats.
- Decision: [ADR-0004](../docs/adr/0004-canonical-schema.md).

## Try it

Send the same one-line question to two providers with `curl -N` and
`"stream": true`, and save both outputs. Put them side by side and find:
where the text is, where the usage is, and how each says "I am finished".

No keys? The mock speaks all three formats:

```bash
curl -N localhost:9999/v1/messages -d '{"model":"mock_tokens3","stream":true}'
curl -N "localhost:9999/v1beta/models/mock_tokens3:streamGenerateContent?alt=sse" -d '{}'
curl -N localhost:9999/v1/chat/completions -d '{"model":"mock_tokens3","stream":true}'
```

## Check yourself

1. Why can one adapter serve OpenAI, OpenRouter, Groq and Ollama?
2. Where does the system prompt go in each of the three dialects?
3. Why does the gateway not need to parse tool-call arguments?
4. A client sends three `tool` messages in a row to an Anthropic model. What
   must the adapter do?
5. Why does the gateway add `stream_options.include_usage` to upstream
   requests even when the client did not?

## Go deeper

Research document, section 6.
