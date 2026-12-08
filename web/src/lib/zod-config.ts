// The gateway serves the admin UI with a strict Content-Security-Policy (no
// eval; internal/server/spa.go). Zod would otherwise probe for eval with
// `new Function`, which the browser reports as a violation even though Zod
// catches it. main.tsx imports this module first, before any schema exists.
import { z } from "zod";

z.config({ jitless: true });
