# tiny-ai-gateway

A self-hosted AI gateway in one Go binary and one SQLite file, built for a single operator running apps and coding agents on a small server. Your clients hold revocable virtual keys (`tgw_...`) instead of real provider keys; the gateway routes or translates requests across OpenAI, Anthropic, Gemini, OpenRouter, and OpenAI-compatible servers, streams responses without buffering, enforces limits and budgets, retries failures, and logs tokens, latency, and cost.

[![Watch the 60-second demo of tiny-ai-gateway](docs/screenshots/demo-poster.png)](docs/screenshots/demo.webm)

*Click to watch the 60-second 1080p product demo ([`demo.webm`](docs/screenshots/demo.webm)): overview & healthy providers, creating a budgeted virtual key, Connect recipes, and live streamed requests updating spend in real time.*

<details>
<summary>Admin UI screenshots: Overview, Requests, Keys, and Connect</summary>

#### Overview dashboard (`/backstage/overview`)
![Overview dashboard showing requests, error rate, tokens, spend, and per-model breakdown](docs/screenshots/overview.png)

#### Request explorer (`/backstage/requests`)
![Live searchable request log showing models, providers, tokens, cost, latency, keys, and app tags](docs/screenshots/requests.png)

#### Virtual keys & budgets (`/backstage/keys`)
![Virtual keys table showing model allowlists, rate limits, monthly spend bars, and body logging toggle](docs/screenshots/keys.png)

#### Agent setup recipes (`/backstage/connect`)
![Connect page with ready-to-paste setup steps for Claude Code, Pi CLI, Pi Roam, OpenCode, and other agents](docs/screenshots/connect.png)

</details>

## Features

- **Virtual keys (`tgw_...`)** — SHA-256 hashed at rest, revocable per app (changes apply within ~1 second without restart), with optional model allowlists, RPM/TPM/concurrency limits, monthly USD budgets, and expiry.
- **Unified API & provider translation** — Accepts both OpenAI (`/v1/chat/completions`, `/v1/embeddings`, `/v1/models`) and Anthropic (`/v1/messages`, `/v1/messages/count_tokens`) wire formats and translates to any configured provider via `provider/model` names.
- **Native passthrough** — `/{provider}/*` (`/anthropic`, `/openai/v1`, `/gemini`, `/openrouter`, or any custom provider) forwards provider-specific endpoints (such as OpenAI Responses) untouched while swapping auth and recording usage and cost.
- **Zero-config providers + custom endpoints** — Setting `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, or `OPENROUTER_API_KEY` enables those providers automatically. Add Ollama or any OpenAI-compatible server in the UI or YAML; provider keys pasted in the UI are encrypted at rest with AES-GCM (`TINY_AIGW_SECRET_KEY`).
- **Non-blocking streaming** — Hand-written SSE parser flushes tokens immediately; SQLite writes, request logs, and metrics run asynchronously off the request path.
- **Retries, fallbacks & circuit breaking** — Named routes support ordered deployments and fallback chains; 429, 5xx, and 529 errors before the first byte are retried or failed over, and repeatedly failing deployments or rate-limited keys pause automatically.
- **Usage, cost & observability** — Stores per-request tokens, cost (provider-reported → custom model price → embedded [models.dev](https://models.dev) catalog), TTFT, `X-App-Name` tag, and outcome in SQLite. Emits one JSON line per request to stdout (`-log-requests`) and Prometheus metrics at `/backstage/metrics`. Prompts and responses are never logged unless explicitly enabled per key.
- **Embedded admin UI (`/backstage/`)** — React UI bundled into the Go binary for overview/spend, live searchable requests, providers, models, routes, keys, agent Connect recipes, status, and settings. Live changes take effect without restarting.
- **Optional Tailnet access (`tsnet`)** — Embeds a Tailscale node directly (no `tailscaled` needed). Optional keyless mode lets machines on your tailnet (including shared nodes, controlled by IP/CIDR allow and deny lists) call without managing keys; valid `tgw_...` keys still apply per-key limits while blank or invalid placeholder keys fall back to the `Tailnet` caller ([ADR-0051](docs/adr/0051-tailnet-keyless-fallback.md)).

## Quick start

### 1. Build or pull

Building from source requires Go 1.27+, Node 22, and pnpm (`corepack enable`). `make build` builds the admin UI into `web/dist` and embeds it into `bin/tiny-ai-gateway`:

```bash
make build
```

Or build the container image (multi-stage distroless, no local toolchain required):

```bash
docker build -t tiny-ai-gateway .
```

### 2. Run

```bash
export TINY_AIGW_SECRET_KEY=$(openssl rand -base64 32)   # required; keep a copy
export ANTHROPIC_API_KEY=sk-ant-...                      # and/or OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
./bin/tiny-ai-gateway serve
```

With Docker:

```bash
docker run -p 8080:8080 -v aigw:/data \
  -e TINY_AIGW_SECRET_KEY="$(openssl rand -base64 32)" \
  -e TINY_AIGW_ADMIN_TOKEN="$(openssl rand -base64 24)" \
  -e ANTHROPIC_API_KEY=sk-ant-... \
  tiny-ai-gateway
```

Keep both generated secrets across restarts: `TINY_AIGW_SECRET_KEY` decrypts provider keys stored in SQLite, and `TINY_AIGW_ADMIN_TOKEN` signs you in to the admin UI. On PaaS platforms (such as Coolify), mount a persistent volume at `/data`, expose port `8080`, and pass those variables as secrets.

### 3. Open `/backstage/`

Open `http://127.0.0.1:8080/backstage/` (`GET /` redirects there; sign in with `TINY_AIGW_ADMIN_TOKEN` if running in Docker or remotely). The built-in checklist walks through verifying a provider, creating a virtual key (`tgw_...`), and sending your first request.

No API keys handy? Run `make lab` to start the gateway against the built-in mock provider (`bin/mockllm` + [examples/lab.yaml](examples/lab.yaml)).

### Environment variables

Every CLI flag has a `TINY_AIGW_*` equivalent (`./bin/tiny-ai-gateway help` lists all commands and flags).

| Variable | Default | Description |
| --- | --- | --- |
| `TINY_AIGW_SECRET_KEY` | *(required)* | Encrypts provider keys saved via the admin UI. `serve` refuses to start without it. |
| `TINY_AIGW_ADMIN_TOKEN` | *(empty)* | Password for `/backstage/`. When unset, `/backstage/` answers localhost only; set it in Docker or on a remote host. |
| `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY` | *(none)* | Setting any of these enables that built-in provider automatically (`GOOGLE_API_KEY` also works for Gemini). |
| `TINY_AIGW_ADDR` | `:8080` | HTTP listen address for LLM traffic and `/backstage/`. |
| `TINY_AIGW_DB` | `data/gateway.db` (`/data/gateway.db` in Docker) | Path to the SQLite database file. |
| `TINY_AIGW_CONFIG` | `gateway.yaml` (`/config/gateway.yaml` in Docker) | Optional YAML file imported once into an empty database on first start. |
| `TINY_AIGW_LOG_REQUESTS` | `true` | Print one JSON summary line per request to stdout. |
| `TINY_AIGW_PRICING_REFRESH` | `0` (off) | Optional refresh interval (e.g. `24h`) to update the built-in `models.dev` price catalog. |
| `TINY_AIGW_TAILSCALE` | `false` | `1` forces the embedded `tsnet` node on regardless of UI settings. |
| `TINY_AIGW_TAILSCALE_HOSTNAME` | `tiny-ai-gateway` | Machine name on your tailnet. |
| `TINY_AIGW_TAILSCALE_DIR` | `<db-dir>/tailscale` | State directory for the tailnet node identity (keep on persistent storage). |
| `TS_AUTHKEY` | *(none)* | Tailscale auth key to join without opening a login URL. |

## Connecting clients

Send your virtual key as `Authorization: Bearer tgw_...` or `x-api-key: tgw_...`. Add an optional `X-App-Name: my-tool` header to break down spend by app when sharing a key.

| Client API | Base URL | Endpoints |
| --- | --- | --- |
| OpenAI-compatible SDKs & agents | `http://localhost:8080/v1` | `POST /v1/chat/completions`, `POST /v1/embeddings`, `GET /v1/models` |
| Anthropic SDKs & Claude Code | `http://localhost:8080` *(no `/v1`)* | `POST /v1/messages`, `POST /v1/messages/count_tokens` |
| Native passthrough (untranslated) | `http://localhost:8080/anthropic`, `/openai/v1`, `/gemini`, `/{provider}` | Any upstream provider path |

### Model naming

- **`provider/model`** reaches any enabled provider from either API (e.g. `anthropic/claude-sonnet-4-5`, `openai/gpt-5`, `gemini/gemini-2.5-flash`, `openrouter/meta-llama/llama-3.3-70b-instruct`).
- **Aliases & routes** defined in the UI or [gateway.example.yaml](gateway.example.yaml) work anywhere (e.g. `sonnet` or a fallback route `smart`).
- **Bare names** on `/v1/messages` pass through to Anthropic unchanged so Claude Code's built-in model IDs keep working; on `/v1/chat/completions`, bare names must match a configured model or route.
- `GET /v1/models` returns the models and routes allowed for the calling key.

### Claude Code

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

### Pi CLI & Pi Roam

First-class integrations discover all models, context windows, thinking levels, and pricing from `/v1/models` and support Tailnet auto-discovery and keyless auth:

```bash
# Pi CLI extension (integrations/pi/README.md)
pi install git:github.com/AshikNesin/tiny-ai-gateway
export TINY_AIGW_BASE_URL=http://localhost:8080
export TINY_AIGW_API_KEY=tgw_...   # omit for keyless Tailnet, or run /login tiny-ai-gateway
pi --model tiny-ai-gateway/anthropic/claude-sonnet-4-5

# Pi Roam native plugin (integrations/pi-roam/README.md)
pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway
```

See [integrations/pi/README.md](integrations/pi/README.md) and [integrations/pi-roam/README.md](integrations/pi-roam/README.md) for details.

### OpenAI SDK, Anthropic SDK & curl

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

The **Connect** page (`/backstage/connect`) also includes pre-filled recipes for OpenCode, Kilo Code, Hermes, GitHub Copilot (VS Code), Cline, Roo Code, Aider, and generic OpenAI/Anthropic clients. *(Codex CLI requires OpenAI's stateful Responses API, which is available via `/openai/v1` passthrough rather than the unified endpoint; see [ADR-0029](docs/adr/0029-connect-page.md).)*

## Operations

### CLI management

Management commands operate on an existing SQLite database (`-db` / `TINY_AIGW_DB`) and never create an empty one by mistake. Changes are picked up by a running gateway within ~1 second.

```bash
# Virtual keys
./bin/tiny-ai-gateway keys create -name laptop
./bin/tiny-ai-gateway keys create -name ci-bot -models anthropic/claude-sonnet-4-5 -budget 20 -rpm 60
./bin/tiny-ai-gateway keys list
./bin/tiny-ai-gateway keys revoke <id>
./bin/tiny-ai-gateway keys bodies <id> on   # opt in to temporary request/response body storage

# Configuration backup & validation (see gateway.example.yaml)
./bin/tiny-ai-gateway config export > gateway.yaml
./bin/tiny-ai-gateway config import -replace gateway.yaml
./bin/tiny-ai-gateway check -config gateway.yaml
```

In Docker, prefix with `docker exec <container> /tiny-ai-gateway ...`.

### Tailnet keyless access

Enable the embedded Tailscale node under **Settings → Tailnet** (or with `TINY_AIGW_TAILSCALE=1`). Once joined (via the login URL shown in Settings/logs or `TS_AUTHKEY`), the gateway serves at `http://tiny-ai-gateway/` and, when tailnet HTTPS certificates are enabled, `https://tiny-ai-gateway.<your-tailnet>.ts.net/`.

When keyless access is on, requests arriving over the tailnet listener with no key, a blank key, or an unrecognized placeholder key (e.g. `"unused"`) run under the built-in **Tailnet** caller with its own model allowlist, rate limits, monthly budget, and IP/CIDR allow/deny lists. Valid `tgw_...` keys still run as that key. The public `:8080` port always requires a valid virtual key.

### Troubleshooting

| Error | Fix |
| --- | --- |
| `did you mean /v1/chat/completions?` | OpenAI SDK base URL is missing `/v1` — use `http://HOST:8080/v1`. |
| `the path has /v1 twice` | Anthropic SDK / Claude Code base URL ends in `/v1` — remove it (`http://HOST:8080`). |
| `invalid API key` | Check the `tgw_...` key; newly created CLI keys take ~1s to load. |
| `monthly budget $N used up; resets DATE` | Increase the key's budget on `/backstage/keys` or wait for the reset date. |
| `... is paused after recent failures` | Circuit breaker tripped after repeated upstream errors; wait for recovery or configure a fallback route. |
| `403` on `/backstage/` (`answers only on localhost`) | Set `TINY_AIGW_ADMIN_TOKEN` and sign in when accessing from Docker or a remote host. |
| `keyless access from the tailnet is off` | Send a `tgw_...` key or enable keyless access under **Settings → Tailnet**. |
| `... is not on the tailnet allow list` / `deny list` | Update IP/CIDR rules under **Settings → Tailnet**, or send a `tgw_...` key. |

## Documentation

| Topic | Location |
| --- | --- |
| Product requirements & non-goals | [docs/PRD.md](docs/PRD.md) |
| Architecture & system design | [docs/DESIGN.md](docs/DESIGN.md) |
| Architecture Decision Records (ADRs) | [docs/adr/README.md](docs/adr/README.md) |
| First-principles engineering course (`learn/`) | [learn/README.md](learn/README.md) |
| Working session log & remaining gaps | [learn/journal.md](learn/journal.md) |
| Original design research | [learn/research/2026-11-25-ai-gateway-first-principles.md](learn/research/2026-11-25-ai-gateway-first-principles.md) |
| Contributing, code layout & `make lab` | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Example YAML configuration | [gateway.example.yaml](gateway.example.yaml) |
| Interactive project site (`make site-dev` / `make site`) | `website/` |
