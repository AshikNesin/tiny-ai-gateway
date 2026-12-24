// TINY-AI-GATEWAY OVERRIDE of @groot/shell/store/auth (excluded from groot-go
// sync in .groot/boilerplate-sync.json), as release-hub overrides it. Same
// public surface as groot's store, so the vendored Layout, ProtectedRoute,
// query-client and useSignOut work unchanged. The vendored account pages
// (auth/Login, auth/Setup) also compile against it, but the gateway never
// routes to them: setup and loginWithPasskey only refuse.
//
// The gateway has no accounts and no sessions: the admin API wants the admin
// token (TINY_AIGW_ADMIN_TOKEN) as a Bearer header on every request, or no
// token at all when none is set and the browser is on the same machine
// (internal/server/admin.go, adminAuth). This store keeps the token in
// localStorage and asks GET /api/keys whether it is accepted.
import { create } from "zustand";
import { ApiError } from "@groot/shell/lib/api";
import { describeError } from "@groot/shell/lib/feedback";

/** The signed-in user: always the gateway's one admin. */
export interface SessionUser {
  id: number;
  email: string;
  name: string | null;
  /** Always true: the gateway's one user is its admin. */
  isAdmin: boolean;
}

export type AuthStatus =
  | { status: "unknown" }
  | { status: "signedOut" }
  | { status: "signedIn"; user: SessionUser };

interface AuthState {
  user: SessionUser | null;
  isAuthenticated: boolean;
  hasCheckedAuth: boolean;
  /** Bumped on every sign-in and sign-out (the query cache resets on it). */
  generation: number;
  /**
   * What the last check learned: false when the gateway answered without a
   * token (no admin token set, browser on the same machine), so there is
   * nothing to sign in to; null before the first check.
   */
  needsToken: boolean | null;
  /** Why the last check failed, worded for people; null when it did not. */
  problem: string | null;
  /** Sign in with the admin token. (groot's page passes a password too; it is not used.) */
  login: (token: string, password?: string) => Promise<SessionUser>;
  /** groot's first-run setup: the gateway has no accounts, so it always refuses. */
  setup: (values: { email: string; password: string; name?: string }) => Promise<SessionUser>;
  /** groot's passkey sign-in: the gateway has no passkeys, so it always refuses. */
  loginWithPasskey: () => Promise<SessionUser>;
  logout: () => Promise<void>;
  checkAuth: () => Promise<void>;
  clearAuth: () => void;
}

const TOKEN_KEY = "tinygw_token";

/** The admin token this browser remembers, or "" (also when storage is blocked). */
export function adminToken(): string {
  try {
    return localStorage.getItem(TOKEN_KEY) ?? "";
  } catch {
    return "";
  }
}

function rememberToken(token: string) {
  try {
    if (token) localStorage.setItem(TOKEN_KEY, token);
    else localStorage.removeItem(TOKEN_KEY);
  } catch {
    // Storage blocked: the token lasts until the page is reloaded.
  }
}

/** Sign-in failure wording: a 401 always means the token was wrong. */
export function loginErrorDescription(error: unknown, fallback: string): string {
  if (error instanceof ApiError && error.status === 401) return "That token was not accepted.";
  return describeError(error, fallback);
}

export function selectAuthStatus(state: Pick<AuthState, "user" | "hasCheckedAuth">): AuthStatus {
  if (state.user) return { status: "signedIn", user: state.user };
  return state.hasCheckedAuth ? { status: "signedOut" } : { status: "unknown" };
}

const ADMIN: SessionUser = { id: 1, email: "", name: "admin", isAdmin: true };

const NO_ACCOUNTS = "The gateway has no accounts: sign in with the admin token.";

/**
 * Ask the gateway whether `token` opens the admin API. Resolves on success,
 * throws the gateway's refusal as an ApiError otherwise. It uses fetch
 * directly, not src/lib/api.ts, so the two modules do not import each other.
 */
async function probe(token: string): Promise<void> {
  const res = await fetch("/backstage/api/keys", {
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  });
  if (res.ok) return;
  const body = (await res.json().catch(() => ({}))) as { error?: unknown };
  const fromServer = typeof body.error === "string";
  throw new ApiError({
    status: res.status,
    code: `HTTP_${res.status}`,
    message: fromServer ? (body.error as string) : res.statusText,
    url: "/backstage/api/keys",
    fromServer,
  });
}

export const useAuthStore = create<AuthState>((set, get) => {
  const change = (user: SessionUser | null, extra: Partial<AuthState> = {}) =>
    set((s) => ({
      ...extra,
      user,
      isAuthenticated: user !== null,
      hasCheckedAuth: true,
      generation: s.generation + 1,
    }));

  return {
    user: null,
    isAuthenticated: false,
    hasCheckedAuth: false,
    generation: 0,
    needsToken: null,
    problem: null,

    login: async (token) => {
      await probe(token); // throws when refused; the old token stays
      rememberToken(token);
      change(ADMIN, { needsToken: token !== "", problem: null });
      return ADMIN;
    },

    setup: () => Promise.reject(new Error(NO_ACCOUNTS)),

    loginWithPasskey: () => Promise.reject(new Error(NO_ACCOUNTS)),

    logout: async () => {
      rememberToken("");
      change(null);
    },

    checkAuth: async () => {
      const startedAt = get().generation;
      const token = adminToken();
      try {
        await probe(token);
        if (get().generation !== startedAt) return;
        change(ADMIN, { needsToken: token !== "", problem: null });
      } catch (error) {
        if (get().generation !== startedAt) return;
        // 401: the gateway has a token and this browser does not know it.
        const unauthorized = error instanceof ApiError && error.status === 401;
        change(null, {
          needsToken: true,
          problem: unauthorized ? null : describeError(error, "The gateway did not answer."),
        });
      }
    },

    clearAuth: () => change(null),
  };
});
