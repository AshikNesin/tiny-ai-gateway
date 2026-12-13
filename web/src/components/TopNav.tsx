import { useRef } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { ChevronDown, LogOut, Settings as SettingsIcon, SquareTerminal } from "lucide-react";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
  DropdownMenuTrigger,
} from "@groot/ui/dropdown-menu";
import { formatShortcut, useIsMac } from "@groot/ui/hotkeys";
import { cn } from "@groot/ui/lib/utils";
import { CommandPaletteTrigger } from "@groot/shell/components/CommandPalette";
import { useSignOut } from "@groot/shell/hooks/useSignOut";
import { isNavActive, type NavDestination, useShellConfig } from "@groot/shell/lib/shell-config";
import { useAuthStore } from "@groot/shell/store/auth";
import { useCommandPaletteStore } from "@groot/shell/store/command-palette";

const ICON_BTN =
  "inline-flex size-8 items-center justify-center rounded-xl text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring";

/**
 * The app's header: brand and the `primary` destinations on the left; search,
 * settings and the account menu on the right. It replaces the shell's sidebar
 * (`<Layout header={…}>`), so the pages get the whole width. Below `lg` the
 * destinations fold into one menu button named after the current page.
 */
export function TopNav({ items }: { items: NavDestination[] }) {
  const { brand } = useShellConfig();
  const { pathname } = useLocation();
  const BrandMark = brand.icon;
  const inSettings = isNavActive(pathname, "/settings");

  return (
    <header className="sticky top-0 z-30 border-b border-border bg-background/90 backdrop-blur supports-[backdrop-filter]:bg-background/75">
      <div className="flex h-14 items-center gap-1 px-4 sm:px-6 lg:px-8">
        <Link
          to={brand.to}
          className="mr-3 inline-flex items-center gap-2 rounded-xl text-sm font-semibold outline-none focus-visible:ring-1 focus-visible:ring-ring sm:mr-5"
        >
          <span className="flex size-7 items-center justify-center rounded-lg bg-foreground text-background">
            <BrandMark className="size-4" />
          </span>
          <span className="hidden sm:inline lg:hidden 2xl:inline">{brand.label}</span>
        </Link>

        <PageMenu items={items} pathname={pathname} />
        <nav aria-label="Main" className="hidden items-center gap-0.5 lg:flex">
          {items.map((item) => {
            const active = isNavActive(pathname, item.to);
            return (
              <Link
                key={item.to}
                to={item.to}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "inline-flex h-8 items-center rounded-xl px-2.5 text-sm whitespace-nowrap outline-none focus-visible:ring-1 focus-visible:ring-ring",
                  active ? "bg-muted font-medium text-foreground" : "text-muted-foreground hover:text-foreground",
                )}
              >
                {item.label}
              </Link>
            );
          })}
        </nav>

        <div className="ml-auto flex items-center gap-1">
          <CommandPaletteTrigger />
          <Link
            to="/settings"
            title="Settings: limits, backup, appearance"
            aria-current={inSettings ? "page" : undefined}
            className={cn(
              "inline-flex h-8 items-center gap-1.5 rounded-xl px-2 text-sm text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring",
              inSettings && "bg-muted text-foreground",
            )}
          >
            <SettingsIcon className="size-4" />
            Settings
          </Link>
          <AccountMenu />
        </div>
      </div>
    </header>
  );
}

/** Below `lg`: every destination in one menu, its button named after the current page. */
function PageMenu({ items, pathname }: { items: NavDestination[]; pathname: string }) {
  const navigate = useNavigate();
  const current = items.find((i) => isNavActive(pathname, i.to));
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          className="inline-flex h-8 items-center gap-1 rounded-xl bg-muted px-3 text-sm font-medium outline-none focus-visible:ring-1 focus-visible:ring-ring lg:hidden"
        >
          {current?.label ?? "Menu"}
          <ChevronDown className="size-3.5 text-muted-foreground" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" sideOffset={8} className="w-56">
        {items.map(({ to, label, icon: Icon }) => (
          <DropdownMenuItem key={to} className={cn("gap-2.5", current?.to === to && "font-medium")} onSelect={() => navigate(to)}>
            {Icon ? <Icon /> : null}
            <span>{label}</span>
          </DropdownMenuItem>
        ))}
        <DropdownMenuSeparator />
        <DropdownMenuItem className="gap-2.5" onSelect={() => navigate("/settings")}>
          <SettingsIcon />
          <span>Settings</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** The avatar button: command palette, settings and log out. */
function AccountMenu() {
  const navigate = useNavigate();
  const signOut = useSignOut();
  const setPaletteOpen = useCommandPaletteStore((s) => s.setOpen);
  const openingPalette = useRef(false);
  const user = useAuthStore((s) => s.user);
  const name = user?.name?.trim() || user?.email || "Admin";

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" aria-label="Account" title={name} className={cn(ICON_BTN, "ml-1")}>
          <span className="flex size-7 items-center justify-center rounded-full bg-muted text-xs font-semibold text-muted-foreground">
            {name[0]?.toUpperCase()}
          </span>
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        sideOffset={8}
        className="w-56"
        onCloseAutoFocus={(event) => {
          // The palette takes focus; handing it back to the trigger would pull it out of the dialog.
          if (openingPalette.current) {
            openingPalette.current = false;
            event.preventDefault();
          }
        }}
      >
        <DropdownMenuItem
          className="gap-2.5"
          onSelect={() => {
            openingPalette.current = true;
            setPaletteOpen(true);
          }}
        >
          <SquareTerminal />
          <span>Command palette</span>
          <Shortcut combo="mod+k" />
        </DropdownMenuItem>
        <DropdownMenuItem className="gap-2.5" onSelect={() => navigate("/settings")}>
          <SettingsIcon />
          <span>Settings</span>
          <Shortcut combo="mod+," />
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem className="gap-2.5" onSelect={signOut}>
          <LogOut />
          <span>Log out</span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function Shortcut({ combo }: { combo: string }) {
  const mac = useIsMac();
  return (
    <DropdownMenuShortcut aria-hidden className="font-normal">
      {formatShortcut(combo, mac).join(" ")}
    </DropdownMenuShortcut>
  );
}
