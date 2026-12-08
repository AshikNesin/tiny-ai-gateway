import type { ConfigAll } from "./types";

/** The data port's base URL, as the gateway reported it at startup. */
export function baseURL(cfg: ConfigAll | undefined): string {
  return cfg?.public_url || `${location.protocol}//${location.hostname}:8080`;
}

/** A model name that works right now, for the snippets. */
export function exampleModel(cfg: ConfigAll | undefined): string {
  if (cfg?.routes.length) return cfg.routes[0].name;
  if (cfg?.models.length) return cfg.models[0].name;
  if (cfg?.providers.length) return `${cfg.providers[0].name}/<model>`;
  return "<provider>/<model>";
}

/** How to point a client at the gateway with `key`: label and text pairs. */
export function howToUse(cfg: ConfigAll | undefined, key: string): [string, string][] {
  const base = baseURL(cfg);
  const model = exampleModel(cfg);
  return [
    [
      "Try it from a terminal",
      `curl ${base}/v1/chat/completions \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model": "${model}", "messages": [{"role": "user", "content": "Hello"}]}'`,
    ],
    [
      "OpenAI SDKs and tools (any provider, with provider/model names or your routes)",
      `OPENAI_BASE_URL=${base}/v1\nOPENAI_API_KEY=${key}`,
    ],
    ["Claude Code and Anthropic SDKs", `ANTHROPIC_BASE_URL=${base}\nANTHROPIC_API_KEY=${key}`],
  ];
}
