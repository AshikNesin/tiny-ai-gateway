import { useRef } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { LogOut, Settings as SettingsIcon, SquareTerminal } from "lucide-react";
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
 * (`<Layout header={…}>`), so the pages get the whole width.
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
          <span className="hidden sm:inline">{brand.label}</span>
        </Link>

        <nav aria-label="Main" className="flex items-center gap-1">
          {items.map((item) => {
            const active = isNavActive(pathname, item.to);
            return (
              <Link
                key={item.to}
                to={item.to}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "inline-flex h-8 items-center rounded-xl px-3 text-sm outline-none focus-visible:ring-1 focus-visible:ring-ring",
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
            aria-label="Settings"
            title="Settings"
            aria-current={inSettings ? "page" : undefined}
            className={cn(ICON_BTN, inSettings && "bg-muted text-foreground")}
          >
            <SettingsIcon className="size-4" />
          </Link>
          <AccountMenu />
        </div>
      </div>
    </header>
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
