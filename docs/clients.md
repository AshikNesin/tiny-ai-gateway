# Connecting clients & agents

Send your virtual key as `Authorization: Bearer tgw_...` or `x-api-key: tgw_...`. Add an optional `X-App-Name: my-tool` header to break down spend by app when sharing a key.

For interactive, pre-filled setup snippets (including OpenCode, Kilo Code, Hermes, GitHub Copilot in VS Code, Cline, Roo Code, and Aider), open **`/backstage/connect`** in the admin UI.

## Endpoints

| Client API | Base URL | Endpoints |
| --- | --- | --- |
| OpenAI-compatible SDKs & agents | `http://localhost:8080/v1` | `POST /v1/chat/completions`, `POST /v1/embeddings`, `GET /v1/models` |
| Anthropic SDKs & Claude Code | `http://localhost:8080` *(no `/v1`)* | `POST /v1/messages`, `POST /v1/messages/count_tokens` |
| Native passthrough (untranslated) | `http://localhost:8080/anthropic`, `/openai/v1`, `/gemini`, `/{provider}` | Any upstream provider path |

## Model naming

- **`provider/model`** reaches any enabled provider from either API (e.g. `anthropic/claude-sonnet-4-5`, `openai/gpt-5`, `gemini/gemini-2.5-flash`, `openrouter/meta-llama/llama-3.3-70b-instruct`).
- **Aliases & routes** defined in the UI or [gateway.example.yaml](../gateway.example.yaml) work anywhere (e.g. `sonnet` or a fallback route `smart`).
- **Bare names** on `/v1/messages` pass through to Anthropic unchanged so Claude Code's built-in model IDs keep working; on `/v1/chat/completions`, bare names must match a configured model or route.
- `GET /v1/models` returns the models and routes allowed for the calling key.

## Claude Code

Merge into `~/.claude/settings.json` (generated automatically on `/backstage/connect`):

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "http://localhost:8080",
    "ANTHROPIC_AUTH_TOKEN": "tgw_...",
    "ANTHROPIC_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_OPUS_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_SONNET_MODEL": "anthropic/claude-sonnet-4-5",
    "ANTHROPIC_DEFAULT_HAIKU_MODEL": "anthropic/claude-sonnet-4-5"
  }
}
```

Any `provider/model` or route works in those slots (e.g. `openai/gpt-5`). For non-Claude models that reject Anthropic beta headers, also set `"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1"`.

## Pi CLI & Pi Roam

First-class integrations discover all models, context windows, thinking levels, and pricing from `/v1/models` and support Tailnet auto-discovery and keyless auth:

```bash
# Pi CLI extension
pi install git:github.com/AshikNesin/tiny-ai-gateway
export TINY_AIGW_BASE_URL=http://localhost:8080
export TINY_AIGW_API_KEY=tgw_...   # omit for keyless Tailnet, or run /login tiny-ai-gateway
pi --model tiny-ai-gateway/anthropic/claude-sonnet-4-5

# Pi Roam native plugin
pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway
```

See [integrations/pi/README.md](../integrations/pi/README.md) and [integrations/pi-roam/README.md](../integrations/pi-roam/README.md) for details.

## OpenAI SDK, Anthropic SDK & curl

```python
# OpenAI SDK (calling Anthropic through the unified endpoint)
from openai import OpenAI
client = OpenAI(base_url="http://localhost:8080/v1", api_key="tgw_...")
resp = client.chat.completions.create(
    model="anthropic/claude-sonnet-4-5",
    messages=[{"role": "user", "content": "Say hi"}],
)
```

```python
# Anthropic SDK (calling OpenAI through the unified endpoint)
import anthropic
client = anthropic.Anthropic(base_url="http://localhost:8080", api_key="tgw_...")
msg = client.messages.create(
    model="openai/gpt-5",
    max_tokens=200,
    messages=[{"role": "user", "content": "Say hi"}],
)
```

```bash
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer tgw_..." \
  -H "Content-Type: application/json" \
  -d '{"model":"anthropic/claude-sonnet-4-5","messages":[{"role":"user","content":"Say hi"}]}'
```

*(Note: Codex CLI requires OpenAI's stateful Responses API, which is available via `/openai/v1` native passthrough rather than the unified endpoint; see [ADR-0029](adr/0029-connect-page.md).)*
