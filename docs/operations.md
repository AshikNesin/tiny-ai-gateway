# Configuration & operations

## Building & deploying

Building from source requires Go 1.27+, Node 22, and pnpm (`corepack enable`). `make build` builds the admin UI into `web/dist` and embeds it into `bin/tiny-ai-gateway`:

```bash
make build
```

Or build the multi-stage distroless container image (no local toolchain required):

```bash
docker build -t tiny-ai-gateway .
docker run -p 8080:8080 -v aigw:/data \
  -e TINY_AIGW_SECRET_KEY="$(openssl rand -base64 32)" \
  -e TINY_AIGW_ADMIN_TOKEN="$(openssl rand -base64 24)" \
  -e ANTHROPIC_API_KEY=sk-ant-... \
  tiny-ai-gateway
```

Keep both generated secrets across restarts: `TINY_AIGW_SECRET_KEY` decrypts provider keys stored in SQLite (AES-GCM), and `TINY_AIGW_ADMIN_TOKEN` signs you in to `/backstage/`. On PaaS platforms (such as Coolify), mount a persistent volume at `/data`, expose port `8080`, and pass those variables as secrets.

To try the gateway locally with no API keys, run `make lab` (starts `bin/mockllm` + [examples/lab.yaml](../examples/lab.yaml)).

## Environment variables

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
| `TINY_AIGW_PRICING_REFRESH` | `0` (off) | Optional refresh interval (e.g. `24h`) to update the built-in [models.dev](https://models.dev) price catalog. |
| `TINY_AIGW_TAILSCALE` | `false` | `1` forces the embedded `tsnet` node on regardless of UI settings. |
| `TINY_AIGW_TAILSCALE_HOSTNAME` | `tiny-ai-gateway` | Machine name on your tailnet. |
| `TINY_AIGW_TAILSCALE_DIR` | `<db-dir>/tailscale` | State directory for the tailnet node identity (keep on persistent storage). |
| `TINY_AIGW_TAILSCALE_EXIT_NODE` | *(empty — off)* | Route outbound upstream LLM traffic through a Tailscale exit node (`auto`, hostname, MagicDNS name, Tailscale IP, or `StableNodeID`). Falls back to direct outbound whenever unavailable. |
| `TS_AUTHKEY` | *(none)* | Tailscale auth key to join without opening a login URL. |

## CLI management

Management commands operate on an existing SQLite database (`-db` / `TINY_AIGW_DB`) and never create an empty one by mistake. Changes are picked up by a running gateway within ~1 second without restarting.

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

In Docker, prefix commands with `docker exec <container> /tiny-ai-gateway ...`.

## Observability & privacy

- **SQLite analytics**: stores per-request tokens, cost (provider-reported → custom model price → embedded `models.dev` catalog), TTFT, `X-App-Name` tag, and outcome asynchronously off the request path.
- **Logs & metrics**: emits one JSON summary line per request to stdout (`-log-requests`) and exposes Prometheus metrics at `/backstage/metrics`.
- **Privacy by default**: prompts and responses are never logged unless explicitly opted in per virtual key (or for keyless Tailnet calls).

## Tailnet keyless access

Enable the embedded Tailscale node (`tsnet`, no `tailscaled` needed) under **Settings → Tailnet** or with `TINY_AIGW_TAILSCALE=1`. Once joined (via the login URL shown in Settings/logs or `TS_AUTHKEY`), the gateway serves at `http://tiny-ai-gateway/` and, when tailnet HTTPS certificates are enabled, `https://tiny-ai-gateway.<your-tailnet>.ts.net/`.

When keyless access is enabled, requests arriving over the tailnet listener with no key, a blank key, or an unrecognized placeholder key (e.g. `"unused"`) run under the built-in **Tailnet** caller with its own model allowlist, rate limits, monthly budget, and IP/CIDR allow/deny lists ([ADR-0051](adr/0051-tailnet-keyless-fallback.md)). Valid `tgw_...` keys still apply per-key limits, and the public `:8080` port always requires a valid virtual key.

### Outbound Tailscale exit node

To route outbound upstream LLM traffic (Anthropic, OpenAI, Gemini, OpenRouter, and custom providers) through a Tailscale exit node via the embedded `tsnet` node, select one under **Settings → Tailnet** or set `TINY_AIGW_TAILSCALE_EXIT_NODE` (`--tailscale-exit-node`):

- `""` *(default)*: disabled (direct outbound).
- `auto` *(or `auto:any` / `true`)*: automatically selects the first online peer advertising itself as an exit node.
- Specific peer: hostname, MagicDNS name, Tailscale IP (`100.x.y.z` / `fd7a:...`), or `StableNodeID`.

Routing is **prefer-exit-node with automatic direct fallback** ([ADR-0053](adr/0053-tailscale-exit-node.md)): if the tailnet node is off/disconnected, no matching exit node is online, or dialing through `tsnet` fails at connection time, the gateway falls back to direct outbound so LLM requests continue succeeding, and displays the active path (`Exit node` vs `Direct (fallback)` + reason) under **Settings → Tailnet** and `GET /backstage/api/tailnet`. Loopback providers (`localhost`, `127.0.0.1`, `::1`) always dial directly.

## Troubleshooting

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
