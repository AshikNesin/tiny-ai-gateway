// Synced from groot-go: the vendored groot UI's import aliases and the
// routes the Vite dev server hands to the Go server. web/vite.config.ts
// uses both; keep the app's own settings there.
import path from "node:path";
import type { Alias } from "vite";

export function grootAliases(root: string): Alias[] {
  const v = (p: string) => path.resolve(root, "vendor/groot", p);
  return [
    { find: "@groot/ui", replacement: v("ui/src") },
    { find: "@groot/shell", replacement: v("shell/src") },
    { find: /^@groot\/jobs\/client$/, replacement: v("jobs/src/client/index.ts") },
    { find: "@groot/jobs", replacement: v("jobs/src") },
    { find: "@groot/core", replacement: v("core/src") },
    { find: "@", replacement: path.resolve(root, "src") },
  ];
}

/** Paths the Go server answers: the API, probes, MCP and OAuth. */
export const GO_ROUTES = ["/api", "/health", "/ready", "/mcp", "/oauth", "/.well-known"];
