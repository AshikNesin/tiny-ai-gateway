# tiny-ai-gateway

A self-hosted AI gateway in **one Go binary** and **one SQLite file**.

Give your apps and coding agents revocable virtual keys (`tgw_...`) instead of real provider keys. Route or translate requests across OpenAI, Anthropic, Gemini, OpenRouter, and Ollama with non-blocking streaming, budgets, retries, and an embedded admin UI (`/backstage/`).

[![Watch the 60-second demo of tiny-ai-gateway](docs/screenshots/demo-poster.png)](docs/screenshots/demo.webm)

<details>
<summary>Admin UI screenshots</summary>

![Overview dashboard](docs/screenshots/overview.png)
![Live request explorer](docs/screenshots/requests.png)
![Virtual keys and budgets](docs/screenshots/keys.png)
![Agent setup recipes](docs/screenshots/connect.png)

</details>

## Highlights

- **Virtual keys & budgets** — Revocable `tgw_...` keys (SHA-256 hashed at rest) with model allowlists, RPM/TPM limits, and monthly USD caps.
- **Unified API & passthrough** — Accepts OpenAI (`/v1/chat/completions`) and Anthropic (`/v1/messages`) formats across any `provider/model`, plus native `/{provider}/*` passthrough.
- **Zero-config providers** — Set `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, or `OPENROUTER_API_KEY`, or add Ollama / any OpenAI-compatible server in the UI.
- **Non-blocking streaming & resilience** — Unbuffered SSE streaming, fallback routes, retries, circuit breaking, and async SQLite cost/TTFT logging.
- **Embedded admin UI (`/backstage/`)** — Spend overview, live searchable requests, key management, and copy-paste agent Connect recipes.
- **Optional Tailnet (`tsnet`)** — Built-in Tailscale node with optional keyless access, IP/CIDR rules, and outbound exit-node routing (with automatic direct fallback).
- **Antigravity workers** — Bridge a signed-in Antigravity CLI (`agy`) on your own machine through `tiny-ai-worker` over ACP, with revocable worker tokens and `plan` pricing (ADR-0054).

## Quick start

```bash
# Build (requires Go 1.27+, Node 22, pnpm)
make build

# Run
export TINY_AIGW_SECRET_KEY=$(openssl rand -base64 32)
export ANTHROPIC_API_KEY=sk-ant-...   # and/or OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
./bin/tiny-ai-gateway serve
```

Then open **`http://127.0.0.1:8080/backstage/`** to create a virtual key (`tgw_...`) and connect your first app.

- **Try with no API keys:** `make lab` (uses the built-in mock provider)
- **Docker:** `docker build -t tiny-ai-gateway .` — see [docs/operations.md](docs/operations.md) for container and PaaS setup.

## Connect a client

| Client API | Base URL |
| --- | --- |
| OpenAI SDKs & agents | `http://localhost:8080/v1` |
| Anthropic SDKs & Claude Code | `http://localhost:8080` *(no `/v1`)* |
| Native passthrough | `http://localhost:8080/{provider}` |

```bash
curl -s http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer tgw_..." \
  -H "Content-Type: application/json" \
  -d '{"model":"anthropic/claude-sonnet-4-5","messages":[{"role":"user","content":"Say hi"}]}'
```

Open **`/backstage/connect`** or see **[docs/clients.md](docs/clients.md)** for Claude Code, Pi CLI / Pi Roam, OpenAI & Anthropic SDKs, and model naming.

## Antigravity worker (optional)

If you have the Antigravity CLI signed in on a machine (`agy login`), run the
companion worker there. It dials **out** to the gateway (no inbound port or
tailnet route needed); auth stays with `agy login`.

```bash
# On the gateway: create a worker token (or use Providers in the admin UI)
./bin/tiny-ai-gateway workers create -name mac

# On the machine with the Antigravity CLI signed in:
./bin/tiny-ai-worker -gateway https://gw.example.com -token tgww_... -workspace ~/work
```

Then add an `agent_worker` provider on the admin Providers page (the model
picker suggests the worker's live models) and route a model to it. Call it
like any other model:

```bash
curl -s https://gw.example.com/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"antigravity/gemini-4-neon-medium","messages":[{"role":"user","content":"Say hi"}]}'
```

Worker models are priced as your agent plan (`price_source = "plan"`, cost
$0), not per token. By default the worker runs the CLI in ACP `default` mode
(normal answers); tool permissions are cancelled unless `-allow-tools`, and
read-only file reads are confined to `-workspace`. Use `-mode plan` only if
you want an implementation-plan artifact instead of an answer. For keyless
calls over the tailnet, add `<provider>/*` (for example `antigravity/*`) to
**Settings → Tailnet → Models**. See [docs/operations.md](docs/operations.md)
and [learn/16-agent-workers.md](learn/16-agent-workers.md).

## Docs

- **[Connecting clients & agents](docs/clients.md)** — Claude Code, Pi CLI/Roam, SDK examples, model naming
- **[Configuration & operations](docs/operations.md)** — env vars, Docker/PaaS deploy, CLI commands, Tailnet keyless access, troubleshooting
- **[Example config](gateway.example.yaml)** · **[PRD](docs/PRD.md)** · **[Design](docs/DESIGN.md)** · **[ADRs](docs/adr/README.md)**
- **[First-principles course (`learn/`)](learn/README.md)** · **[Contributing](CONTRIBUTING.md)**
