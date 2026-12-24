import { useConfig, useProviderModels } from "./api";
import type { ConfigAll } from "./types";

/**
 * The gateway's base URL. The page is served by the gateway itself, under
 * /backstage/ (ADR-0026, ADR-0052), so its own origin is the address clients use, also
 * behind a reverse proxy.
 */
export function baseURL(): string {
  return location.origin;
}

/** A model name that works right now, for the setup snippets. */
export function exampleModel(cfg: ConfigAll | undefined): string {
  const first = modelChoices(cfg)[0];
  if (first) return first;
  if (cfg?.providers.length) return `${cfg.providers[0].name}/<model>`;
  return "<provider>/<model>";
}

/**
 * exampleModel, but when the configuration names no model it asks the first
 * provider for its list, so snippets show a real name instead of <model>.
 */
export function useExampleModel(): string {
  const { data: cfg } = useConfig();
  const guess = exampleModel(cfg);
  const provider = cfg?.providers.length && guess.endsWith("/<model>") ? cfg.providers[0].name : "";
  const first = useProviderModels(provider).data?.models[0]?.id;
  return provider && first ? `${provider}/${first}` : guess;
}

/**
 * Model names that work as they are, best first: routes, configured models,
 * what apps sent lately, then every provider/model the pricing catalog knows
 * for an enabled provider. The last two need no config, so even a fresh
 * install offers a real name.
 */
export function modelChoices(cfg: ConfigAll | undefined): string[] {
  if (!cfg) return [];
  const catalog = Object.entries(cfg.provider_models ?? {}).flatMap(([p, ms]) => ms.map((m) => `${p}/${m}`));
  return [
    ...new Set([
      ...cfg.routes.map((r) => r.name),
      ...cfg.models.map((m) => m.name),
      ...(cfg.used_models ?? []),
      ...catalog,
    ]),
  ];
}
