import { lazy, Suspense, useEffect, useMemo, type ReactNode } from "react";
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import {
  Activity,
  Boxes,
  Download,
  Gauge,
  GitFork,
  KeyRound,
  LayoutDashboard,
  List,
  MessagesSquare,
  Network,
  Palette,
  Waypoints,
  Plug,
  Server,
  Settings as SettingsIcon,
} from "lucide-react";
import { GrootUIProvider } from "@groot/ui/provider";
import { LoadingSpinner } from "@groot/ui/loading-spinner";
import { Layout } from "@groot/shell/components/Layout";
import { ProtectedRoute } from "@groot/shell/components/ProtectedRoute";
import type { CommandGroupEntry } from "@groot/shell/components/CommandPalette";
import { type NavDestination, type ShellConfig, ShellProvider } from "@groot/shell/lib/shell-config";
import { selectAuthStatus, useAuthStore } from "@groot/shell/store/auth";
import { Login } from "@/pages/auth/Login";
import { Overview } from "@/pages/Overview";
import { Keys } from "@/pages/Keys";
import { Connect } from "@/pages/Connect";
import { Providers } from "@/pages/Providers";
import { Models } from "@/pages/Models";
import { Routes as RoutesPage } from "@/pages/Routes";
import { StatusPage } from "@/pages/Status";
import { TopNav } from "@/components/TopNav";
import { SettingsShell, type SettingsPage } from "@/pages/settings/SettingsShell";
import { useConfig } from "@/lib/api";

// Route-level code splitting: settings and the playground are off the main
// path, and the Requests page (query language, JSON viewer) is the heaviest one.
// Each lazy page has its own Suspense (lazyPage), so a route change never
// blanks the whole screen.
const Requests = lazy(() => import("@/pages/Requests").then((m) => ({ default: m.Requests })));
const Playground = lazy(() => import("@/pages/Playground").then((m) => ({ default: m.Playground })));
const settingsPage = (name: "LimitsPage" | "BackupPage" | "AppearancePage") =>
  lazy(() => import("@/pages/settings/GatewaySettings").then((m) => ({ default: m[name] })));
const LimitsPage = settingsPage("LimitsPage");
const BackupPage = settingsPage("BackupPage");
const AppearancePage = settingsPage("AppearancePage");
const TailnetPage = lazy(() => import("@/pages/settings/TailnetSettings").then((m) => ({ default: m.TailnetPage })));

/**
 * Shown while a lazy page's code loads. It sits inside the layout, so the
 * header stays put and only the page area waits.
 */
const pageFallback = (
  <div className="flex justify-center py-16">
    <LoadingSpinner size="sm" />
  </div>
);
const lazyPage = (node: ReactNode) => <Suspense fallback={pageFallback}>{node}</Suspense>;

/** The pages in the top navbar, in the order a new user needs them. */
const MAIN: Array<NavDestination & { element: ReactNode }> = [
  { label: "Overview", icon: LayoutDashboard, to: "/overview", primary: true, element: <Overview /> },
  { label: "Requests", icon: List, to: "/requests", primary: true, element: lazyPage(<Requests />) },
  { label: "Providers", icon: Server, to: "/providers", primary: true, element: <Providers /> },
  { label: "Models", icon: Boxes, to: "/models", primary: true, element: <Models /> },
  { label: "Routes", icon: GitFork, to: "/routes", primary: true, element: <RoutesPage /> },
  { label: "Keys", icon: KeyRound, to: "/keys", primary: true, element: <Keys /> },
  { label: "Connect", icon: Plug, to: "/connect", primary: true, element: <Connect /> },
  { label: "Playground", icon: MessagesSquare, to: "/playground", primary: true, element: lazyPage(<Playground />) },
  { label: "Status", icon: Activity, to: "/status", primary: true, element: <StatusPage /> },
];

/** True settings live under the Settings button (`/settings/<id>`). */
const SETTINGS: Array<SettingsPage & { element: ReactNode }> = [
  { id: "limits", label: "Limits and defaults", icon: Gauge, group: "Gateway", element: lazyPage(<LimitsPage />) },
  { id: "tailnet", label: "Tailnet", icon: Waypoints, group: "Gateway", element: lazyPage(<TailnetPage />) },
  { id: "backup", label: "Backup", icon: Download, group: "Gateway", element: lazyPage(<BackupPage />) },
  { id: "appearance", label: "Appearance", icon: Palette, group: "Personal", element: lazyPage(<AppearancePage />) },
];

/** Pages that once lived under Settings: `/settings/keys` now redirects to `/keys`. */
const MOVED_OUT = ["keys", "connect", "playground", "providers", "models", "routes", "status"];

/** Every destination is a ⌘K command; Settings also answers ⌘,. */
const NAV: NavDestination[] = [
  ...MAIN,
  { label: "Settings", icon: SettingsIcon, to: "/settings", shortcut: "mod+," },
  ...SETTINGS.map(({ id, label, icon }) => ({ label, icon, to: `/settings/${id}` })),
];

const SHELL_CONFIG: ShellConfig = {
  brand: { label: "tiny-ai-gateway", icon: Network, to: "/overview" },
  nav: NAV,
};

/** The shell layout plus a ⌘K group that jumps to any model or route. */
function AppLayout() {
  const navigate = useNavigate();
  const signedIn = useAuthStore((s) => selectAuthStatus(s).status === "signedIn");
  const { data: cfg } = useConfig();
  const groups = useMemo<CommandGroupEntry[]>(() => {
    if (!signedIn || !cfg) return [];
    const names = [
      ...cfg.routes.map((r) => ({ name: r.name, kind: "route", to: "/routes" })),
      ...cfg.models.map((m) => ({ name: m.name, kind: "model", to: "/models" })),
    ];
    if (!names.length) return [];
    return [
      {
        heading: "Models and routes",
        items: names.map((n) => ({
          id: `${n.kind}:${n.name}`,
          label: n.name,
          icon: n.kind === "route" ? GitFork : Boxes,
          description: n.kind,
          action: `Open ${n.kind}s`,
          onSelect: () => navigate(n.to),
        })),
      },
    ];
  }, [cfg, navigate, signedIn]);
  return <Layout header={<TopNav items={MAIN} />} commandGroups={groups} />;
}

/** Links to the old single-page admin (/#keys) still land on the right page. */
function Home() {
  const tab = window.location.hash.slice(1);
  const old: Record<string, string> = { usage: "overview", config: "status" };
  const id = old[tab] ?? tab;
  const to = MAIN.find((p) => p.to === `/${id}`)?.to ?? (SETTINGS.some((p) => p.id === id) ? `/settings/${id}` : "/overview");
  return <Navigate to={to} replace />;
}

/** Old links and bookmarks keep working: `/settings/keys?add=1` lands on `/keys?add=1`. */
function Moved({ to }: { to: string }) {
  const { search } = useLocation();
  return <Navigate to={`${to}${search}`} replace />;
}

export default function App() {
  const checkAuth = useAuthStore((state) => state.checkAuth);
  useEffect(() => {
    void checkAuth();
  }, [checkAuth]);

  return (
    <BrowserRouter basename="/admin">
      <GrootUIProvider>
        <ShellProvider config={SHELL_CONFIG}>
          <Suspense fallback={pageFallback}>
            <Routes>
              <Route path="/login" element={<Login />} />
              <Route
                path="/"
                element={
                  <ProtectedRoute>
                    <AppLayout />
                  </ProtectedRoute>
                }
              >
                <Route index element={<Home />} />
                {MAIN.map((page) => (
                  <Route key={page.to} path={page.to} element={page.element} />
                ))}
                <Route path="/settings" element={<SettingsShell pages={SETTINGS} />}>
                  <Route index element={<Navigate to={SETTINGS[0].id} replace />} />
                  {SETTINGS.map((page) => (
                    <Route key={page.id} path={page.id} element={page.element} />
                  ))}
                  <Route path="*" element={<Navigate to={SETTINGS[0].id} replace />} />
                </Route>
                {MOVED_OUT.map((id) => (
                  <Route key={id} path={`/settings/${id}`} element={<Moved to={`/${id}`} />} />
                ))}
                {SETTINGS.map((page) => (
                  <Route key={page.id} path={`/${page.id}`} element={<Moved to={`/settings/${page.id}`} />} />
                ))}
              </Route>
              <Route path="*" element={<Navigate to="/" replace />} />
            </Routes>
          </Suspense>
        </ShellProvider>
      </GrootUIProvider>
    </BrowserRouter>
  );
}
