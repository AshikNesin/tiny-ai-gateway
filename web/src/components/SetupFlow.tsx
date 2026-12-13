import { Fragment } from "react";
import { Link } from "react-router-dom";
import { ChevronRight } from "lucide-react";
import { cn } from "@groot/ui/lib/utils";

const STEPS = [
  { id: "providers", label: "Provider", note: "where requests go" },
  { id: "models", label: "Model", note: "optional short name and price" },
  { id: "routes", label: "Route", note: "optional fallback chain" },
  { id: "keys", label: "Key", note: "what an app uses" },
] as const;

/**
 * One line at the top of Providers, Models and Routes: how the four ideas fit
 * together, with the current page highlighted and the others one click away.
 */
export function SetupFlow({ current }: { current: (typeof STEPS)[number]["id"] }) {
  return (
    <nav
      aria-label="How the pieces fit"
      className="flex flex-wrap items-center gap-x-1.5 gap-y-1 rounded-xl border bg-muted/30 px-3 py-2 text-xs text-muted-foreground"
    >
      {STEPS.map((s, i) => (
        <Fragment key={s.id}>
          {i > 0 && <ChevronRight className="size-3 shrink-0" aria-hidden />}
          <Link
            to={`/${s.id}`}
            aria-current={s.id === current ? "page" : undefined}
            className={cn("hover:text-foreground", s.id === current && "font-medium text-foreground")}
          >
            {s.label} <span className="hidden sm:inline">({s.note})</span>
          </Link>
        </Fragment>
      ))}
    </nav>
  );
}
