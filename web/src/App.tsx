import { lazy, Suspense, useEffect, useMemo, type ReactNode } from "react";
import { BrowserRouter, Navigate, Route, Routes, useNavigate } from "react-router-dom";
import {
  Activity,
  Boxes,
  GitFork,
  KeyRound,
  LayoutDashboard,
  List,
  MessagesSquare,
  Network,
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
import { useConfig } from "@/lib/api";

// Route-level code splitting: settings and the playground are off the main
// path, and the Requests page (query language, JSON viewer) is the heaviest one.
const Requests = lazy(() => import("@/pages/Requests").then((m) => ({ default: m.Requests })));
const Playground = lazy(() => import("@/pages/Playground").then((m) => ({ default: m.Playground })));
const GatewaySettingsPage = lazy(() =>
  import("@/pages/settings/GatewaySettings").then((m) => ({ default: m.GatewaySettingsPage })),
);

const pageFallback = (
  <div className="flex min-h-[50dvh] items-center justify-center">
    <LoadingSpinner size="md" />
  </div>
);

/** Every page with a place in the navigation: a route, a sidebar row or account-menu row, and a ⌘K entry. */
const PAGES: Array<NavDestination & { element: ReactNode; path?: string }> = [
  { label: "Overview", icon: LayoutDashboard, to: "/overview", primary: true, element: <Overview /> },
  { label: "Keys", icon: KeyRound, to: "/keys", primary: true, element: <Keys /> },
  { label: "Connect", icon: Plug, to: "/connect", primary: true, element: <Connect /> },
  { label: "Playground", icon: MessagesSquare, to: "/playground", primary: true, element: <Playground /> },
  { label: "Requests", icon: List, to: "/requests", primary: true, element: <Requests /> },
  { label: "Providers", icon: Server, to: "/providers", primary: true, element: <Providers /> },
  { label: "Models", icon: Boxes, to: "/models", primary: true, element: <Models /> },
  { label: "Routes", icon: GitFork, to: "/routes", primary: true, element: <RoutesPage /> },
  { label: "Status", icon: Activity, to: "/status", primary: true, element: <StatusPage /> },
  {
    label: "Settings",
    icon: SettingsIcon,
    to: "/settings",
    path: "/settings/*",
    fullPage: true,
    shortcut: "mod+,",
    element: <GatewaySettingsPage />,
  },
];

const SHELL_CONFIG: ShellConfig = {
  brand: { label: "tiny-ai-gateway", icon: Network, to: "/overview" },
  nav: PAGES,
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
  return <Layout commandGroups={groups} />;
}

/** Links to the old single-page admin (/#keys) still land on the right page. */
function Home() {
  const tab = window.location.hash.slice(1);
  const old: Record<string, string> = { usage: "overview", config: "status" };
  const to = PAGES.find((p) => p.to === `/${old[tab] ?? tab}`)?.to ?? "/overview";
  return <Navigate to={to} replace />;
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
                {PAGES.map((page) => (
                  <Route key={page.to} path={page.path ?? page.to} element={page.element} />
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
