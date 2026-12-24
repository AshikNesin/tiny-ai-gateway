import { useState } from "react";
import { Link } from "react-router-dom";
import { Globe, Network, Settings as SettingsIcon } from "lucide-react";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { ConnectAgents } from "@/components/ConnectAgents";
import { useConfig, useTailnet } from "@/lib/api";
import { baseURL, modelChoices, useExampleModel } from "@/lib/snippets";

/** What the snippets show in place of a key: the gateway keeps only hashes, so it has none to show. */
export const KEY_PLACEHOLDER = "<your-gateway-key>";

/** Placeholder key for SDKs that require a non-empty string when keyless Tailnet is on (ADR-0051). */
const KEYLESS_PLACEHOLDER = "unused";

/**
 * Setup steps for coding agents and other apps. When the embedded tailnet node
 * is running, Connect lets the user switch between the tailnet address (with
 * keyless status) and the current address, updating every recipe live.
 */
export function Connect() {
  const { data: cfg } = useConfig();
  const { data: tn } = useTailnet();
  const [model, setModel] = useState<string | null>(null);
  const [endpointChoice, setEndpointChoice] = useState<"tailnet" | "origin" | null>(null);

  const names = modelChoices(cfg);
  const example = useExampleModel();
  const shownModel = model ?? example;

  const st = tn?.status;
  const tailnetRunning = st?.state === "running" && Boolean(st.name);
  const tailnetBase = tailnetRunning ? `${st!.https ? "https" : "http"}://${st!.name}` : "";
  const originBase = baseURL();
  const sameAsOrigin = tailnetRunning && tailnetBase === originBase;

  const endpoint: "tailnet" | "origin" =
    endpointChoice ?? (tailnetRunning ? "tailnet" : "origin");
  const usingTailnet = tailnetRunning && endpoint === "tailnet";
  const activeBase = usingTailnet ? tailnetBase : originBase;
  const keyless = usingTailnet && Boolean(cfg?.settings.tailnet?.keyless);
  const activeKey = keyless ? KEYLESS_PLACEHOLDER : KEY_PLACEHOLDER;

  return (
    <PageLayout
      title="Connect"
      description="Point a coding agent or app at this gateway. Pick one, then copy each step."
      maxWidth="4xl"
      actions={
        // Full width on a phone, so the picker wraps below the title instead of squeezing it.
        <div className="flex w-[calc(100vw-2rem)] items-center gap-2 sm:w-auto">
          <Label htmlFor="connect-model" className="text-muted-foreground">
            Model
          </Label>
          <Input
            id="connect-model"
            value={shownModel}
            onChange={(e) => setModel(e.target.value)}
            list="connect-models"
            autoComplete="off"
            spellCheck={false}
            className="min-w-0 flex-1 font-mono text-xs sm:w-64 sm:flex-none"
          />
          <datalist id="connect-models">
            {names.map((n) => (
              <option key={n} value={n} />
            ))}
          </datalist>
        </div>
      }
    >
      {tailnetRunning ? (
        <div className="flex flex-col gap-3 rounded-xl border bg-card p-3.5 sm:flex-row sm:items-center sm:justify-between">
          <div className="flex flex-wrap items-center gap-2">
            {!sameAsOrigin && (
              <div className="inline-flex rounded-lg border bg-muted/40 p-0.5 text-xs">
                <button
                  type="button"
                  onClick={() => setEndpointChoice("tailnet")}
                  className={cn(
                    "inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-medium transition-colors",
                    usingTailnet
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  <Network className="size-3.5" />
                  Tailnet
                </button>
                <button
                  type="button"
                  onClick={() => setEndpointChoice("origin")}
                  className={cn(
                    "inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-medium transition-colors",
                    !usingTailnet
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                >
                  <Globe className="size-3.5" />
                  This address
                </button>
              </div>
            )}
            <span className="font-mono text-xs text-foreground">{activeBase}</span>
            {usingTailnet && (
              <StatusBadge
                status={keyless ? "success" : "cancelled"}
                label={keyless ? "keyless on" : "key required"}
              />
            )}
          </div>
          <Link
            to="/settings/tailnet"
            className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          >
            <SettingsIcon className="size-3.5" />
            Tailnet settings
          </Link>
        </div>
      ) : tn?.available ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-dashed px-3.5 py-2.5 text-xs text-muted-foreground">
          <span className="inline-flex items-center gap-1.5">
            <Network className="size-3.5" />
            Want keyless access from all your devices? Enable Tailnet to connect without managing keys.
          </span>
          <Link to="/settings/tailnet" className="font-medium text-primary hover:underline">
            Set up Tailnet →
          </Link>
        </div>
      ) : null}

      <Text variant="meta" className="block">
        {keyless ? (
          <>
            Keyless Tailnet is active on <span className="font-mono">{activeBase}</span> — no gateway key is needed
            (blank or placeholder keys are ignored). You can still paste a key from{" "}
            <Link to="/keys" className="text-primary hover:underline">
              Keys
            </Link>{" "}
            for per-app limits.
          </>
        ) : (
          <>
            Replace <span className="font-mono">{KEY_PLACEHOLDER}</span> with a key from the{" "}
            <Link to="/keys" className="text-primary hover:underline">
              Keys
            </Link>{" "}
            page
            {usingTailnet && (
              <>
                , or turn on keyless access in{" "}
                <Link to="/settings/tailnet" className="text-primary hover:underline">
                  Tailnet settings
                </Link>
              </>
            )}
            .
          </>
        )}
      </Text>

      <ConnectAgents
        apiKey={activeKey}
        model={shownModel}
        baseUrl={activeBase}
        viaTailnet={usingTailnet}
        keyless={keyless}
      />
    </PageLayout>
  );
}
