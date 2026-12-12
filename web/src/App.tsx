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
const Requests = lazy(() => import("@/pages/Requests").then((m) => ({ default: m.Requests })));
const Playground = lazy(() => import("@/pages/Playground").then((m) => ({ default: m.Playground })));
const settingsPage = (name: "LimitsPage" | "BackupPage" | "AppearancePage") =>
  lazy(() => import("@/pages/settings/GatewaySettings").then((m) => ({ default: m[name] })));
const LimitsPage = settingsPage("LimitsPage");
const BackupPage = settingsPage("BackupPage");
const AppearancePage = settingsPage("AppearancePage");

const pageFallback = (
  <div className="flex min-h-[50dvh] items-center justify-center">
    <LoadingSpinner size="md" />
  </div>
);

/** The pages in the top navbar. */
const MAIN: Array<NavDestination & { element: ReactNode }> = [
  { label: "Overview", icon: LayoutDashboard, to: "/overview", primary: true, element: <Overview /> },
  { label: "Requests", icon: List, to: "/requests", primary: true, element: <Requests /> },
];

/** Everything else lives under Settings (`/settings/<id>`), grouped in its menu. */
const SETTINGS: Array<SettingsPage & { element: ReactNode }> = [
  { id: "keys", label: "Keys", icon: KeyRound, group: "Access", element: <Keys /> },
  { id: "connect", label: "Connect", icon: Plug, group: "Access", element: <Connect /> },
  { id: "playground", label: "Playground", icon: MessagesSquare, group: "Access", element: <Playground /> },
  { id: "providers", label: "Providers", icon: Server, group: "Routing", element: <Providers /> },
  { id: "models", label: "Models", icon: Boxes, group: "Routing", element: <Models /> },
  { id: "routes", label: "Routes", icon: GitFork, group: "Routing", element: <RoutesPage /> },
  { id: "status", label: "Status", icon: Activity, group: "Gateway", element: <StatusPage /> },
  { id: "limits", label: "Limits", icon: Gauge, group: "Gateway", element: <LimitsPage /> },
  { id: "backup", label: "Backup", icon: Download, group: "Gateway", element: <BackupPage /> },
  { id: "appearance", label: "Appearance", icon: Palette, group: "Personal", element: <AppearancePage /> },
];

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
      ...cfg.routes.map((r) => ({ name: r.name, kind: "route", to: "/settings/routes" })),
      ...cfg.models.map((m) => ({ name: m.name, kind: "model", to: "/settings/models" })),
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

/** Pages that moved from `/keys` to `/settings/keys`: keep old links and bookmarks working. */
function MovedToSettings({ id }: { id: string }) {
  const { search } = useLocation();
  return <Navigate to={`/settings/${id}${search}`} replace />;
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
                {SETTINGS.map((page) => (
                  <Route key={page.id} path={`/${page.id}`} element={<MovedToSettings id={page.id} />} />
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
