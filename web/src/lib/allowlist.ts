import type { ConfigAll } from "./types";

/**
 * Whether a key's allowlist lets it use a model name. A copy of the
 * gateway's own check (internal/server/call.go `allows`), close enough for
 * the page to mark names a key will be refused; the gateway still decides.
 * An empty or missing list means no allowlist: everything is allowed.
 */
export function keyAllows(cfg: ConfigAll | undefined, allow: string[] | null, name: string): boolean {
  if (!allow?.length) return true;
  const set = new Set(allow);
  const one = (n: string) => {
    if (set.has(n) || set.has("*")) return true;
    const slash = n.indexOf("/");
    return slash > 0 && set.has(`${n.slice(0, slash)}/*`);
  };
  return sameModel(cfg, name).some(one);
}

/** The names that refer to the same model: a configured name, its provider/upstream name and the bare upstream name. */
function sameModel(cfg: ConfigAll | undefined, name: string): string[] {
  const names = [name];
  if (!cfg) return names;
  const m = cfg.models.find((x) => x.name === name);
  if (m) {
    const up = m.upstream_model || m.name;
    names.push(`${m.provider}/${up}`, up);
  }
  const slash = name.indexOf("/");
  const p = name.slice(0, slash);
  const up = name.slice(slash + 1);
  if (slash > 0 && up && cfg.providers.some((x) => x.name === p)) {
    names.push(up);
    const known = cfg.models.find((x) => x.provider === p && (x.upstream_model || x.name) === up);
    if (known) names.push(known.name);
  }
  return names;
}
