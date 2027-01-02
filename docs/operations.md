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

### Removing the Quickfix feedback widget

The admin UI loads the Quickfix feedback widget from
`https://rocket.ashiknesin.com` so users can send feedback from the page
([ADR-0058](adr/0058-quickfix-feedback-widget.md)). If you self-host a fork
and do not want a third-party script in the admin page, remove it:

1. Delete the Quickfix `<script>` tag from `web/index.html`.
2. In `internal/gateway/spa.go`, restore `uiCSP` to
   `default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'`
   and update the matching assertion in `internal/gateway/spa_test.go`.
3. Rebuild the UI with `make web` (or `pnpm --dir web build`).

Nothing else depends on it, and the page works the same without it. Without
the widget, the admin page makes no requests to `rocket.ashiknesin.com`.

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

`tiny-ai-worker` has its own flags and `TINY_AIGW_WORKER_*` variables:

| Variable | Default | Description |
| --- | --- | --- |
| `TINY_AIGW_WORKER_GATEWAY` | *(required)* | Gateway base URL as the worker reaches it (e.g. `https://gw.example.com`). |
| `TINY_AIGW_WORKER_TOKEN` | *(required)* | Worker token (`tgww_...`) created on the gateway. |
| `TINY_AIGW_WORKER_NAME` | hostname | Worker label in the admin UI and request log. |
| `TINY_AIGW_WORKER_AGY` | `agy` | Path to the Antigravity CLI binary. |
| `TINY_AIGW_WORKER_WORKSPACE` | current directory | Directory ACP sessions run in; file reads are confined to it. |
| `TINY_AIGW_WORKER_MODE` | `default` | ACP mode: `default`, `plan`, `auto` or `accept-edits` (must be one the agent offers). `default` returns normal answers; `plan` returns an implementation-plan artifact instead. |
| `TINY_AIGW_WORKER_ALLOW_TOOLS` | `false` | Answer ACP tool permission requests with allow instead of cancelling them. |
| `TINY_AIGW_WORKER_CONCURRENCY` | `1` | Maximum jobs run at once. |
| `TINY_AIGW_WORKER_TIMEOUT` | `10m` | Per-job timeout. |
| `TINY_AIGW_WORKER_MODELS` | *(all)* | Optional comma-separated allowlist of agent model ids to advertise. |

## CLI management

Management commands operate on an existing SQLite database (`-db` / `TINY_AIGW_DB`) and never create an empty one by mistake. Changes are picked up by a running gateway within ~1 second without restarting.

```bash
# Virtual keys
./bin/tiny-ai-gateway keys create -name laptop
./bin/tiny-ai-gateway keys create -name ci-bot -models anthropic/claude-sonnet-4-5 -budget 20 -rpm 60
./bin/tiny-ai-gateway keys list
./bin/tiny-ai-gateway keys revoke <id>
./bin/tiny-ai-gateway keys bodies <id> on   # opt in to temporary request/response body storage

# Worker tokens for tiny-ai-worker (Antigravity CLI bridge)
./bin/tiny-ai-gateway workers create -name mac
./bin/tiny-ai-gateway workers list
./bin/tiny-ai-gateway workers revoke <id>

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

## Antigravity worker

`tiny-ai-worker` lets the gateway serve models behind the official Antigravity
CLI (`agy`) on a machine where you ran `agy login`. Auth belongs to the CLI;
the gateway never reads or copies its tokens. The worker dials out to the
gateway's `/backstage/workers/...` endpoints over HTTPS, so it needs no
inbound port, NAT rule or tailnet route.

1. On the gateway, create a worker token on **Providers → Antigravity workers**
   or with `./bin/tiny-ai-gateway workers create -name mac`. Store the printed
   `tgww_...` token; it cannot be shown again.
2. On the machine with `agy login` working, start the worker:

   ```bash
   ./bin/tiny-ai-worker -gateway https://gw.example.com -token tgww_... -workspace ~/work
   ```

   By default the worker runs the CLI in ACP `default` mode (normal answers);
   tool permission requests are cancelled unless `-allow-tools`, read-only
   file reads are confined to `-workspace` (1 MiB cap), one job runs at a
   time, and each job times out after 10 minutes. The worker exits with a
   clear message if `agy` is missing, not signed in, or its workspace does not
   exist.
3. On the admin **Providers** page, add a provider of kind `agent_worker`
   (preset "Antigravity worker"); it has no URL and no key. The model picker
   suggests the connected worker's live models.
4. Route a model to that provider and call it like any other model. Requests
   answer 503 naming the next step when no worker is online or all workers for
   the model are busy.

`-mode default` is the worker's default and returns ordinary answers. `-mode
plan` makes `agy` act as a planning agent: it writes an
`implementation_plan.md` under its own brain directory and returns a plan
artifact rather than answering the prompt directly. `auto` and `accept-edits`
are also agent modes; tool permission requests are still cancelled unless
`-allow-tools` is set.

For a keyless call over the tailnet, add the provider pattern (for example
`antigravity/*`) to **Settings → Tailnet → Models**: keyless calls run as the
built-in Tailnet caller and are rejected with a `permission_error` when its
model allowlist does not include the model.

```bash
curl -sS https://tiny-ai-gateway.<tailnet>.ts.net/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"antigravity/gemini-4-neon-medium","messages":[{"role":"user","content":"Say hi"}]}'
```

Worker models run on your agent subscription, so requests are recorded with
`price_source = "plan"` and cost 0 while token counts are kept when the agent
reports them. If a proxy in front of the gateway buffers SSE, exclude
`/backstage/workers/` from buffering.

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
