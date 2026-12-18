// The admin API client: one fetch wrapper, the calls the pages make, and the
// React Query hooks that cache them. Every page reads data through a hook
// here and changes it through `gw.*` inside the shell's useAction.
import { useQuery } from "@tanstack/react-query";
import { ApiError, NetworkError } from "@groot/shell/lib/api";
import { adminToken, useAuthStore } from "@groot/shell/store/auth";
import type {
  ConfigAll,
  CreatedKey,
  GatewayKey,
  ProviderModels,
  RequestBody,
  RequestRow,
  Status,
  TestResult,
  UsageRow,
  TailnetStatus,
} from "./types";

/** Where the admin API lives on the gateway (ADR-0026). Paths below start at /api. */
const ADMIN = "/admin";

/**
 * Call the admin API. Errors are the shell's ApiError, with the gateway's own
 * sentence (`{"error": "..."}`) as the message, so toasts show it verbatim.
 * A 401 means the remembered admin token stopped working: sign out.
 */
export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const token = adminToken();
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  if (token) headers.Authorization = `Bearer ${token}`;
  let res: Response;
  try {
    res = await fetch(ADMIN + path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (error) {
    throw new NetworkError(path, { cause: error });
  }
  const data = (await res.json().catch(() => undefined)) as unknown;
  if (res.ok) return data as T;
  const message = (data as { error?: unknown } | undefined)?.error;
  if (res.status === 401) useAuthStore.getState().clearAuth();
  throw new ApiError({
    status: res.status,
    code: `HTTP_${res.status}`,
    message: typeof message === "string" ? message : res.statusText,
    url: path,
    fromServer: typeof message === "string",
  });
}

const enc = encodeURIComponent;

/** Query keys: one per GET, so a change can refresh exactly what it touched. */
export const keys = {
  config: ["config"] as const,
  keys: ["keys"] as const,
  usage: (since: string, group: string) => ["usage", since, group] as const,
  requests: (limit: number, key = "", since = "") => ["requests", limit, key, since] as const,
  body: (id: string) => ["body", id] as const,
  status: ["status"] as const,
  providerModels: (name: string) => ["provider-models", name] as const,
};

/** Everything a configuration change invalidates. */
export const configChanged = [keys.config, keys.status];

/** Live pages refresh every 5 seconds while the tab is visible. */
const LIVE = { refetchInterval: 5_000, refetchIntervalInBackground: false };

export const useConfig = () =>
  useQuery({ queryKey: keys.config, queryFn: () => api<ConfigAll>("GET", "/api/config/all") });

export const useKeys = (live = false) =>
  useQuery({
    queryKey: keys.keys,
    queryFn: () => api<GatewayKey[]>("GET", "/api/keys"),
    ...(live ? LIVE : {}),
  });

export const useUsage = (since: string, group: string) =>
  useQuery({
    queryKey: keys.usage(since, group),
    queryFn: () =>
      api<{ rows: UsageRow[] }>("GET", `/api/usage?since=${enc(since)}&group=${enc(group)}`),
    placeholderData: (previous) => previous,
    ...LIVE,
  });

/**
 * The newest requests, for one key or all, within `since` (such as "24h";
 * empty for all time). `live` false pauses the refresh.
 */
export const useRequests = (limit: number, key = "", since = "", live = true) =>
  useQuery({
    queryKey: keys.requests(limit, key, since),
    queryFn: () =>
      api<RequestRow[]>(
        "GET",
        `/api/requests?limit=${limit}${key ? `&key=${enc(key)}` : ""}${since ? `&since=${enc(since)}` : ""}`,
      ),
    placeholderData: (previous) => previous,
    ...(live ? LIVE : {}),
  });

/** A request's stored bodies. They never change, so they are not refetched. */
export const useRequestBody = (id: string | null) =>
  useQuery({
    queryKey: keys.body(id ?? ""),
    queryFn: () => api<RequestBody>("GET", `/api/requests/${enc(id!)}/body`),
    enabled: id !== null,
    staleTime: Infinity,
  });

/**
 * The models a provider offers, asked of the provider itself (models.dev's
 * list when that fails). Kept for 5 minutes: the list rarely changes.
 */
export const useProviderModels = (name: string) =>
  useQuery({
    queryKey: keys.providerModels(name),
    queryFn: () => api<ProviderModels>("GET", `/api/config/providers/${enc(name)}/models`),
    enabled: name !== "",
    staleTime: 5 * 60_000,
  });

/** Whether tailscaled answers, for keyless tailnet access (ADR-0043). */
export const useTailnetStatus = () =>
  useQuery({ queryKey: ["tailnet"] as const, queryFn: () => api<TailnetStatus>("GET", "/api/tailnet") });

export const useStatus = () =>
  useQuery({ queryKey: keys.status, queryFn: () => api<Status>("GET", "/api/config"), ...LIVE });

/**
 * The changes. Configuration saves carry the version the page loaded: if the
 * configuration changed since (another tab, the CLI), the gateway answers 409
 * and overwrites nothing (ADR-0021).
 */
export const gw = {
  createKey: (body: {
    name: string;
    models: string[];
    rpm: number | null;
    tpm: number | null;
    budget_usd_month: number | null;
    log_bodies: boolean;
  }) => api<CreatedKey>("POST", "/api/keys", body),
  /** Name, allowlist, limits and budget; the secret stays the same. */
  updateKey: (
    id: string,
    body: { name: string; models: string[]; rpm: number | null; tpm: number | null; budget_usd_month: number | null },
  ) => api("PUT", `/api/keys/${enc(id)}`, body),
  revokeKey: (id: string) => api("DELETE", `/api/keys/${enc(id)}`),
  setLogBodies: (id: string, on: boolean) => api("PATCH", `/api/keys/${enc(id)}`, { log_bodies: on }),

  save: (version: number, kind: "providers" | "models" | "routes", name: string, body: object) =>
    api<{ version: number }>("PUT", `/api/config/${kind}/${enc(name)}`, { ...body, version }),
  remove: (version: number, kind: "providers" | "models" | "routes", name: string) =>
    api("DELETE", `/api/config/${kind}/${enc(name)}`, { version }),
  saveSettings: (version: number, settings: object) =>
    api("PUT", "/api/config/settings", { settings, version }),
  testModel: (name: string) => api<TestResult>("POST", `/api/config/models/${enc(name)}/test`, {}),

  /** The whole configuration as YAML, saved as a file. */
  exportConfig: async () => {
    const token = adminToken();
    const res = await fetch(ADMIN + "/api/config/export", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!res.ok) throw new Error(`Export failed: ${res.status} ${res.statusText}`);
    const a = document.createElement("a");
    a.href = URL.createObjectURL(await res.blob());
    a.download = "gateway.yaml";
    a.click();
    URL.revokeObjectURL(a.href);
  },
};
