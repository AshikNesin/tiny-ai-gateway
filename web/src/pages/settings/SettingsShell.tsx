import { Link, Outlet, useLocation } from "react-router-dom";
import type { LucideIcon } from "lucide-react";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { isNavActive } from "@groot/shell/lib/shell-config";

/** One page under Settings: `/settings/<id>`, a row in the settings menu. */
export interface SettingsPage {
  id: string;
  label: string;
  icon: LucideIcon;
  /** Menu heading; pages with the same group are listed together, in order. */
  group: string;
}

function grouped(pages: SettingsPage[]) {
  const groups = new Map<string, SettingsPage[]>();
  for (const p of pages) groups.set(p.group, [...(groups.get(p.group) ?? []), p]);
  return [...groups];
}

/**
 * Settings: a grouped menu on the left and the chosen page on the right.
 * Below `lg` the menu becomes one scrolling row above the page. Each page
 * brings its own title (`PageLayout`), so this adds none.
 */
export function SettingsShell({ pages }: { pages: SettingsPage[] }) {
  const { pathname } = useLocation();

  return (
    <div className="mx-auto flex max-w-7xl flex-col gap-6 lg:flex-row lg:gap-10">
      <aside className="lg:sticky lg:top-20 lg:h-[calc(100dvh-6.5rem)] lg:w-52 lg:shrink-0 lg:overflow-y-auto">
        <nav
          aria-label="Settings"
          className="-mx-4 flex gap-1 overflow-x-auto border-b border-border px-4 pb-3 sm:-mx-6 sm:px-6 lg:mx-0 lg:flex-col lg:gap-5 lg:border-b-0 lg:px-0 lg:pb-0"
        >
          {grouped(pages).map(([group, items]) => (
            <div key={group} className="contents lg:block">
              <Text variant="meta" className="hidden px-2 pb-1.5 lg:block">
                {group}
              </Text>
              <ul className="contents lg:flex lg:flex-col lg:gap-0.5">
                {items.map(({ id, label, icon: Icon }) => {
                  const current = isNavActive(pathname, `/settings/${id}`);
                  return (
                    <li key={id} className="shrink-0">
                      <Link
                        to={`/settings/${id}`}
                        aria-current={current ? "page" : undefined}
                        className={cn(
                          "group flex h-9 items-center gap-2 whitespace-nowrap rounded-xl px-2.5 text-sm outline-none focus-visible:ring-1 focus-visible:ring-ring lg:px-2",
                          current
                            ? "bg-muted font-medium text-foreground"
                            : "text-muted-foreground hover:bg-muted hover:text-foreground",
                        )}
                      >
                        <Icon
                          className={cn(
                            "size-4 shrink-0",
                            current ? "text-foreground" : "text-muted-foreground group-hover:text-foreground",
                          )}
                        />
                        {label}
                      </Link>
                    </li>
                  );
                })}
              </ul>
            </div>
          ))}
        </nav>
      </aside>

      {/* Pages centre themselves (PageContainer's mx-auto); here they sit against the menu. */}
      <div className="min-w-0 flex-1 [&>*]:!mx-0">
        <Outlet />
      </div>
    </div>
  );
}
