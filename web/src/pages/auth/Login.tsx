import { useState } from "react";
import { Navigate, useLocation, useNavigate } from "react-router-dom";
import { ArrowRight, Loader2 } from "lucide-react";
import { toast } from "sonner";
import { z } from "zod";
import { Alert, AlertDescription } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import { Form, FormField } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { loginErrorDescription, selectAuthStatus, useAuthStore } from "@groot/shell/store/auth";
import { AuthFrame } from "./AuthFrame";

const schema = z.object({ token: z.string().trim().min(1, "Enter the admin token") });

/** Where to go after signing in: the protected page that sent us here, else the overview. */
function returnPath(state: unknown): string {
  const from = (state as { from?: { pathname?: unknown; search?: unknown } })?.from;
  if (!from || typeof from.pathname !== "string" || !from.pathname.startsWith("/")) return "/overview";
  if (from.pathname.startsWith("//") || from.pathname === "/login") return "/overview";
  return `${from.pathname}${typeof from.search === "string" ? from.search : ""}`;
}

export function Login() {
  const { login, checkAuth, needsToken, problem } = useAuthStore();
  const status = useAuthStore((s) => selectAuthStatus(s).status);
  const navigate = useNavigate();
  const location = useLocation();
  const [busy, setBusy] = useState(false);

  if (status === "signedIn") return <Navigate to={returnPath(location.state)} replace />;

  // No admin token is set and this browser is on the gateway's machine:
  // there is nothing to sign in to (after "Log out", say so plainly).
  if (needsToken === false) {
    return (
      <AuthFrame title="No sign-in needed" subtitle="This gateway has no admin token, and this browser is on the same machine.">
        <Button size="lg" className="mt-6 w-full" onClick={() => void checkAuth()}>
          Open the admin page
          <ArrowRight className="size-4" />
        </Button>
      </AuthFrame>
    );
  }

  const onSubmit = async ({ token }: z.infer<typeof schema>) => {
    if (busy) return;
    setBusy(true);
    try {
      await login(token.trim());
      navigate(returnPath(location.state), { replace: true });
    } catch (error) {
      toast.error("Sign-in failed", { description: loginErrorDescription(error, "Could not sign in") });
    } finally {
      setBusy(false);
    }
  };

  return (
    <AuthFrame title="Sign in" subtitle="Enter the gateway's admin token (TINY_AIGW_ADMIN_TOKEN).">
      {problem && (
        <Alert variant="destructive" className="mt-6">
          <AlertDescription>{problem}</AlertDescription>
        </Alert>
      )}
      <Form schema={schema} defaultValues={{ token: "" }} onSubmit={onSubmit} className="mt-6 space-y-4">
        <FormField name="token" label="Admin token" hint="It is kept in this browser until you log out.">
          <Input type="password" autoComplete="current-password" autoFocus />
        </FormField>
        <Button type="submit" size="lg" className="w-full" disabled={busy} aria-busy={busy}>
          {busy ? "Signing in…" : "Sign in"}
          {busy ? <Loader2 className="size-4 animate-spin" /> : <ArrowRight className="size-4" />}
        </Button>
      </Form>
    </AuthFrame>
  );
}
