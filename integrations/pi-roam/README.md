# tiny-ai-gateway

A [Pi Roam](https://pi.dev) plugin that adds [tiny-ai-gateway](https://github.com/AshikNesin/tiny-ai-gateway) as a native model provider. Every model your virtual key or Tailnet caller may use is discovered automatically from `GET /v1/models` with its context window, output limit, reasoning support, image input, and pricing.

## Why a plugin instead of Compatible endpoint?

Pi Roam's built-in **Compatible endpoint** (`pi.providers.compatible`) does not call `GET /v1/models` — it starts with no models and expects every model to be added manually in Settings or `models.json`. It also requires typing an API key, which conflicts with tiny-ai-gateway's keyless Tailnet listener (ADR-0045).

This plugin implements `pi.providers.model-provider` directly so Pi Roam:

- **Auto-discovers your gateway** on your Tailnet (via `tailscale status --json` or MagicDNS `tiny-ai-gateway`), `TINY_AIGW_BASE_URL`, or `127.0.0.1:8080`, prefills its URL, and detects whether keyless Tailnet access is enabled.
- **Auto-discovers models** from `GET /v1/models` on connect, every 4 hours, and on **Refresh models**.
- **Supports both Virtual key (`tgw_...`) and Keyless (Tailnet)** authentication.
- **Routes each model cleanly:** Anthropic-format models go through `/v1/messages` (preserving prompt caching and signed thinking blocks), and all others go through `/v1/chat/completions` with `include_reasoning: true`.

## Install

From the repository:

```bash
pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway
```

Or from a local checkout:

```bash
pi-roam plugin install ./integrations/pi-roam
```

## Connect

1. Open Pi Roam → **Global → Settings → + New → Model provider → tiny-ai-gateway**.
2. Enter your gateway URL (for example `https://tiny-ai-gateway.tail8073d.ts.net` or `http://localhost:8080`).
3. Choose **Virtual key (`tgw_...`)** and paste a key, or choose **Keyless (Tailnet)** for keyless access over your tailnet.
4. Click **Make**. Pi Roam fetches `GET /v1/models` immediately and lists all available models.

## Develop

```bash
cd integrations/pi-roam
pnpm install --ignore-scripts
pnpm run check
pnpm test
```
