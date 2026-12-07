import { defineConfig } from 'astro/config';

// The site is static. When it is served from a sub-path (GitHub Pages serves
// a project at /<repo>/), set SITE_URL and SITE_BASE at build time:
//   SITE_URL=https://<user>.github.io SITE_BASE=/tiny-ai-gateway npm run build
export default defineConfig({
  site: process.env.SITE_URL,
  base: process.env.SITE_BASE || '/',
});
