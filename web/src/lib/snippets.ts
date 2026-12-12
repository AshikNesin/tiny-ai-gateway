import type { ConfigAll } from "./types";

/**
 * The gateway's base URL. The page is served by the gateway itself, under
 * /admin/ (ADR-0026), so its own origin is the address clients use, also
 * behind a reverse proxy.
 */
export function baseURL(): string {
  return location.origin;
}

/** A model name that works right now, for the setup snippets. */
export function exampleModel(cfg: ConfigAll | undefined): string {
  if (cfg?.routes.length) return cfg.routes[0].name;
  if (cfg?.models.length) return cfg.models[0].name;
  if (cfg?.providers.length) return `${cfg.providers[0].name}/<model>`;
  return "<provider>/<model>";
}
