import { writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig, type Plugin } from "vite";
import { grootAliases } from "./vite.groot";

const root = path.dirname(fileURLToPath(import.meta.url));
const outDir = path.resolve(root, "dist");
// The gateway, which the dev server proxies the admin API to.
const backend = process.env.TINY_AIGW_URL ?? "http://127.0.0.1:8080";

/** Keep dist/.gitkeep after a build: go:embed (web/embed.go) needs a match even before the UI is built. */
function keepGitkeep(): Plugin {
  return {
    name: "keep-gitkeep",
    closeBundle() {
      writeFileSync(path.join(outDir, ".gitkeep"), "");
    },
  };
}

export default defineConfig({
  // The gateway serves the UI under /backstage/ (ADR-0026, ADR-0052), so every asset URL
  // in the build starts with it.
  base: "/backstage/",
  plugins: [react(), tailwindcss(), keepGitkeep()],
  resolve: {
    // Same aliases as groot, pointed at the vendored copies (vite.groot.ts,
    // synced from groot-go).
    alias: grootAliases(root),
  },
  build: {
    outDir,
    emptyOutDir: true,
    // The main chunk is mostly the groot kit (Radix, motion, react-query, zod),
    // the same as in groot and release-hub.
    chunkSizeWarningLimit: 700,
    rollupOptions: {
      output: {
        manualChunks(id) {
          if (
            /node_modules\/(react|react-dom|react-router|react-router-dom|scheduler)\//.test(id)
          ) {
            return "react-vendor";
          }
        },
      },
    },
  },
  server: {
    port: 5173,
    // Everything that is not the SPA goes to Go. changeOrigin stays false so
    // the Go side sees the browser's Host (localhost) and its loopback check passes.
    // Not groot-go's GO_ROUTES: the gateway's admin API and metrics live
    // under /backstage (ADR-0026, ADR-0052).
    proxy: Object.fromEntries(
      ["/backstage/api", "/backstage/metrics", "/health"].map((p) => [p, { target: backend }]),
    ),
  },
});
