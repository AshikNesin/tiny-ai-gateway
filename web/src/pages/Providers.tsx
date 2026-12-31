import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { CircleCheck, CircleX, Loader2, MoreHorizontal, Plus, RefreshCw, Server, TriangleAlert, X } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@groot/ui/card";
import { Checkbox } from "@groot/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@groot/ui/dropdown-menu";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { Choice } from "@/components/Choice";
import { ConfigDialog } from "@/components/ConfigDialog";
import { ModelDialog } from "@/components/ModelDialog";
import { SetupFlow } from "@/components/SetupFlow";
import { TableCard } from "@/components/TableCard";
import {
  configChanged,
  gw,
  keys as queryKeys,
  useConfig,
  useProviderModels,
  useWorkerTokens,
  useWorkers,
} from "@/lib/api";
import { plural } from "@/lib/format";
import type { ConfigAll, Provider, ProviderKeyInput } from "@/lib/types";

export function Providers() {
  const config = useConfig();
  const cfg = config.data;
  const [params, setParams] = useSearchParams();
  const [editing, setEditing] = useState<Provider | null>(null);
  // The provider whose models are being picked, and whether it was just added.
  const [picking, setPicking] = useState<{ name: string; added: boolean } | null>(null);
  const adding = params.has("add");
  // A provider just added (and its models picked or skipped): say what comes next.
  const [ready, setReady] = useState<string | null>(null);

  const remove = useAction((name: string) => gw.remove(cfg!.version, "providers", name), {
    confirm: (name) => ({ title: `Delete ${name}?`, confirmLabel: "Delete", destructive: true }),
    success: "Provider deleted",
    errorTitle: "Could not delete the provider",
    fallback: "Unable to delete the provider",
    invalidate: configChanged,
  });

  // A built-in provider from its key variable is not deleted but turned
  // off: it is added to settings.disabled_providers.
  const turnOff = useAction((name: string) => gw.remove(cfg!.version, "providers", name), {
    confirm: (name) => ({
      title: `Turn off ${name}?`,
      description: `${name} stays off even though its key variable is set. You can turn it back on below.`,
      confirmLabel: "Turn off",
      destructive: true,
    }),
    success: "Provider turned off",
    errorTitle: "Could not turn off the provider",
    fallback: "Unable to turn off the provider",
    invalidate: configChanged,
  });

  const addButton = (
    <Button onClick={() => setParams({ add: "1" }, { replace: true })} disabled={!cfg}>
      <Plus />
      Add provider
    </Button>
  );

  return (
    <PageLayout
      title="Providers"
      description="Where requests go. Built-in providers (anthropic, openai, gemini, openrouter) turn on by themselves when their key variable is set; add any OpenAI-compatible server (Ollama, LM Studio, vLLM) by its URL."
      actions={addButton}
      maxWidth="6xl"
    >
      <SetupFlow current="providers" />
      {ready && (
        <Alert>
          <CircleCheck className="text-success" />
          <AlertTitle>{ready} is ready</AlertTitle>
          <AlertDescription>
            Apps can call any of its models as {ready}/model-name. Next, create a key for your app.
          </AlertDescription>
          <AlertAction className="flex gap-1">
            <Button size="sm" render={<Link to="/keys?add=1" />}>
              Create a key
            </Button>
            <Button variant="ghost" size="icon-sm" aria-label="Dismiss" onClick={() => setReady(null)}>
              <X />
            </Button>
          </AlertAction>
        </Alert>
      )}
      <TableCard
        rows={cfg?.providers}
        rowKey={(p) => p.name}
        isLoading={config.isLoading}
        error={config.error}
        onRetry={() => void config.refetch()}
        empty={{
          icon: Server,
          title: "No providers yet",
          description: "Add one, or start the gateway with a provider key such as ANTHROPIC_API_KEY set.",
          action: addButton,
        }}
        columns={[
          {
            header: "Name",
            cell: (p) => (
              <>
                <span className="font-medium">{p.name}</span>
                <span className="block text-xs text-muted-foreground">{p.kind}</span>
              </>
            ),
          },
          {
            header: "URL and keys",
            className: "max-w-72",
            cell: (p) =>
              p.kind === "agent_worker" ? (
                <>
                  <span className="block truncate font-mono text-xs">outbound worker connection</span>
                  <span className="block truncate text-xs text-muted-foreground">
                    workers dial out to this gateway; no URL or key
                  </span>
                </>
              ) : (
                <>
                  <span className="block truncate font-mono text-xs" title={p.base_url}>
                    {p.base_url}
                  </span>
                  <span className="block truncate text-xs text-muted-foreground">
                    {p.source === "environment" ? "from the environment: " : ""}
                    {p.keys.map((k) => k.label + (k.weight && k.weight > 1 ? ` ×${k.weight}` : "")).join(", ") ||
                      "no key"}
                  </span>
                </>
              ),
          },
          {
            header: "Status",
            cell: (p) =>
              p.kind === "agent_worker" ? (
                <WorkerStatus />
              ) : p.problem ? (
                <Problem text={p.problem} />
              ) : (
                <KeyCheck name={p.name} />
              ),
            className: "whitespace-nowrap",
          },
          { header: "Used by", cell: (p) => p.used_by.join(", ") || "—", className: "max-w-48 truncate" },
          {
            header: <span className="sr-only">Actions</span>,
            className: "w-10 text-right",
            cell: (p) => (
              <DropdownMenu>
                <DropdownMenuTrigger
                  render={<Button variant="ghost" size="icon-sm" aria-label={`Actions for ${p.name}`} />}
                >
                  <MoreHorizontal />
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem onSelect={() => setPicking({ name: p.name, added: false })}>
                    Add models
                  </DropdownMenuItem>
                  <DropdownMenuItem onSelect={() => setEditing(p)}>
                    {p.source === "environment" ? "Customize" : "Edit"}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    variant="destructive"
                    disabled={p.used_by.length > 0}
                    title={p.used_by.length ? `Used by ${p.used_by.join(", ")}` : undefined}
                    onSelect={() => void (p.source === "saved" ? remove : turnOff).run(p.name)}
                  >
                    {p.source === "saved" ? "Delete" : "Turn off"}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            ),
          },
        ]}
      />
      {cfg && <TurnedOff />}
      {cfg && <AutoProviders />}
      {cfg && <WorkersPanel />}
      {cfg && adding && (
        <ProviderDialog
          cfg={cfg}
          onSaved={(name) => {
            setReady(null);
            setPicking({ name, added: true });
          }}
          onClose={() => setParams({}, { replace: true })}
        />
      )}
      {cfg && editing && <ProviderDialog cfg={cfg} provider={editing} onClose={() => setEditing(null)} />}
      {cfg && picking && (
        <ModelDialog
          cfg={cfg}
          isNew
          provider={picking.name}
          intro={
            picking.added
              ? {
                  title: "Add short names and prices (optional)",
                  description: `${picking.name} is saved. Apps can call any ${picking.name}/model already; add one here only to give it a short name, a price or a place in a route.`,
                }
              : undefined
          }
          onClose={() => {
            if (picking.added) setReady(picking.name);
            setPicking(null);
          }}
        />
      )}
    </PageLayout>
  );
}

/** The gateway cannot use the provider at all, such as a key it cannot decrypt. */
function Problem({ text }: { text: string }) {
  return (
    <span className="inline-flex max-w-56 items-center gap-1.5 text-warning" title={text}>
      <TriangleAlert className="size-3.5 shrink-0" />
      <span className="truncate">{text}</span>
    </span>
  );
}

/**
 * Built-in providers the operator turned off (settings.disabled_providers).
 * Turning one back on removes it from that list; it comes back if its key
 * variable is set.
 */
function TurnedOff() {
  const { data: cfg } = useConfig();
  const turnOn = useAction(
    (name: string) =>
      gw.saveSettings(cfg!.version, {
        ...cfg!.settings,
        disabled_providers: (cfg!.settings.disabled_providers ?? []).filter((n) => n !== name),
      }),
    {
      success: "Provider turned back on",
      errorTitle: "Could not turn the provider back on",
      fallback: "Unable to turn the provider back on",
      invalidate: configChanged,
    },
  );
  const off = cfg?.settings.disabled_providers ?? [];
  if (!cfg || off.length === 0) return null;
  return (
    <div className="space-y-2 text-sm">
      <Text variant="meta" className="block">
        Turned off: these built-in providers stay off even when their key variable is set.
      </Text>
      <ul className="space-y-1">
        {off.map((name) => (
          <li key={name} className="flex items-center gap-3">
            <span className="font-medium">{name}</span>
            <span className="text-xs text-muted-foreground">{cfg.catalog.find((c) => c.name === name)?.env}</span>
            <Button size="sm" variant="outline" disabled={turnOn.isPending} onClick={() => void turnOn.run(name)}>
              Turn back on
            </Button>
          </li>
        ))}
      </ul>
    </div>
  );
}

/**
 * The switch for built-in providers: each one (anthropic, openai, …) whose key
 * variable is set turns on by itself unless this is off.
 */
function AutoProviders() {
  const { data: cfg } = useConfig();
  const toggle = useAction(
    (on: boolean) => gw.saveSettings(cfg!.version, { ...cfg!.settings, auto_providers: on ? undefined : false }),
    {
      success: "Saved",
      errorTitle: "Could not save the setting",
      fallback: "Unable to save the setting",
      invalidate: configChanged,
    },
  );
  if (!cfg) return null;
  const vars = cfg.catalog.map((c) => c.env).join(", ");
  return (
    <label className="flex items-start gap-2 text-sm">
      <Checkbox
        className="mt-0.5"
        checked={cfg.settings.auto_providers !== false}
        disabled={toggle.isPending}
        onCheckedChange={(v) => void toggle.run(v === true)}
      />
      <span>
        Turn on each built-in provider whose key variable is set
        <span className="block text-xs text-muted-foreground">{vars}</span>
      </span>
    </label>
  );
}

/**
 * Whether the provider's key works, found by asking for its model list (the
 * same request "Add models" makes, so the answer is shared and cached).
 */
/** A worker provider is healthy when at least one worker is connected. */
function WorkerStatus() {
  const workers = useWorkers();
  const list = workers.data ?? [];
  const connected = list.filter((w) => w.connected);
  if (workers.isLoading) {
    return (
      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
        <Loader2 className="size-3.5 animate-spin" />
        checking
      </span>
    );
  }
  if (connected.length === 0) {
    return (
      <span
        className="inline-flex items-center gap-1.5 text-destructive"
        title="Start tiny-ai-worker with -gateway and -token; it dials out to this gateway."
      >
        <CircleX className="size-3.5" />
        no worker online
      </span>
    );
  }
  const models = new Set(connected.flatMap((w) => w.models.map((m) => m.id)));
  return (
    <span
      className="inline-flex items-center gap-1.5 text-success"
      title={connected.map((w) => `${w.name}${w.tier ? ` (${w.tier})` : ""}`).join(", ")}
    >
      <CircleCheck className="size-3.5" />
      {plural(connected.length, "worker")} · {plural(models.size, "model")}
    </span>
  );
}

/** Workers that dial in, and the revocable tokens they authenticate with. */
function WorkersPanel() {
  const queryClient = useQueryClient();
  const workers = useWorkers();
  const tokens = useWorkerTokens();
  const [name, setName] = useState("");
  const [created, setCreated] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const revoke = useAction((id: string) => gw.revokeWorkerToken(id), {
    confirm: () => ({
      title: "Revoke this worker token?",
      description: "Any worker using it disconnects and cannot register again.",
      confirmLabel: "Revoke",
      destructive: true,
    }),
    success: "Worker token revoked",
    errorTitle: "Could not revoke the worker token",
    fallback: "Unable to revoke the worker token",
    invalidate: [queryKeys.workerTokens, queryKeys.workers],
  });
  const create = async () => {
    setBusy(true);
    setError(null);
    try {
      const out = await gw.createWorkerToken(name.trim());
      setCreated(out.token);
      setName("");
      await queryClient.invalidateQueries({ queryKey: queryKeys.workerTokens });
    } catch (e) {
      setError(e instanceof Error ? e.message : "Could not create the worker token");
    } finally {
      setBusy(false);
    }
  };
  const list = workers.data ?? [];
  const tokenList = tokens.data ?? [];
  return (
    <Card>
      <CardHeader>
        <CardTitle>Antigravity workers</CardTitle>
        <CardDescription>
          A worker (<span className="font-mono">tiny-ai-worker</span>) runs the Antigravity CLI on another machine and
          dials out to this gateway. Create a token for it, then start it with{" "}
          <span className="font-mono">TINY_AIGW_WORKER_TOKEN</span>. Worker models are priced as your agent plan, not
          per token.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-5">
        {created && (
          <Alert>
            <CircleCheck className="text-success" />
            <AlertTitle>Worker token created</AlertTitle>
            <AlertDescription>
              <span className="block break-all font-mono text-xs">{created}</span>
              Store it now: it cannot be shown again.
            </AlertDescription>
            <AlertAction>
              <Button variant="ghost" size="icon-sm" aria-label="Dismiss" onClick={() => setCreated(null)}>
                <X />
              </Button>
            </AlertAction>
          </Alert>
        )}
        {error && (
          <Alert variant="destructive">
            <TriangleAlert />
            <AlertTitle>Could not create the worker token</AlertTitle>
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <form
          className="flex flex-wrap items-end gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void create();
          }}
        >
          <Field label="Worker token name" htmlFor="worker-token-name" className="min-w-56 flex-1">
            <Input
              id="worker-token-name"
              value={name}
              placeholder="mac-mini"
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Button type="submit" disabled={busy || !name.trim()}>
            {busy ? <Loader2 className="animate-spin" /> : <Plus />}
            Create token
          </Button>
        </form>
        <div>
          <Text variant="meta" className="mb-2 block font-medium">
            Online workers
          </Text>
          {list.length === 0 ? (
            <Text variant="meta">No worker has connected yet.</Text>
          ) : (
            <div className="space-y-2">
              {list.map((w) => (
                <div key={w.id} className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm">
                  <div>
                    <span className="font-medium">{w.name}</span>
                    <span className="ml-2 text-xs text-muted-foreground">
                      {w.agent || "agent"}
                      {w.agent_version ? ` ${w.agent_version}` : ""}
                      {w.tier ? ` · ${w.tier}` : ""}
                    </span>
                    <span className="block text-xs text-muted-foreground">
                      {w.models.map((m) => m.id).join(", ")} · {w.active}/{w.limits.concurrency ?? 1} busy
                    </span>
                  </div>
                  <span className={w.connected ? "text-xs text-success" : "text-xs text-muted-foreground"}>
                    {w.connected ? "connected" : `offline since ${new Date(w.last_seen).toLocaleTimeString()}`}
                  </span>
                </div>
              ))}
            </div>
          )}
        </div>
        <div>
          <Text variant="meta" className="mb-2 block font-medium">
            Worker tokens
          </Text>
          {tokenList.length === 0 ? (
            <Text variant="meta">No worker tokens yet.</Text>
          ) : (
            <div className="space-y-2">
              {tokenList.map((t) => (
                <div key={t.id} className="flex items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm">
                  <div>
                    <span className="font-medium">{t.name || "(unnamed)"}</span>
                    <span className="ml-2 font-mono text-xs text-muted-foreground">{t.id}</span>
                    {t.revoked_at && <span className="ml-2 text-xs text-destructive">revoked</span>}
                  </div>
                  {!t.revoked_at && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => void revoke.run(t.id)}
                    >
                      Revoke
                    </Button>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      </CardContent>
    </Card>
  );
}

function KeyCheck({ name }: { name: string }) {
  const list = useProviderModels(name);
  if (list.isLoading) {
    return (
      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
        <Loader2 className="size-3.5 animate-spin" />
        checking
      </span>
    );
  }
  const ok = list.data?.source === "provider";
  const why = list.data?.error || list.error?.message || "";
  return (
    <span className="inline-flex items-center gap-1.5">
      {ok ? (
        <span className="inline-flex items-center gap-1.5 text-success" title="The key works: the provider listed its models">
          <CircleCheck className="size-3.5" />
          {plural(list.data!.models.length, "model")}
        </span>
      ) : (
        <span className="inline-flex max-w-56 items-center gap-1.5 text-destructive" title={why}>
          <CircleX className="size-3.5 shrink-0" />
          <span className="truncate">{why || "failed"}</span>
        </span>
      )}
      <button
        type="button"
        aria-label={`Check ${name} again`}
        title="Check again"
        className="rounded p-0.5 text-muted-foreground hover:text-foreground disabled:opacity-50"
        disabled={list.isFetching}
        onClick={() => void list.refetch()}
      >
        <RefreshCw className={list.isFetching ? "size-3 animate-spin" : "size-3"} />
      </button>
    </span>
  );
}

/**
 * A URL on this machine or a private network needs the private-network switch
 * (the SSRF guard, learn/12). Guess it from the URL.
 */
const looksPrivate = (u: string) =>
  /^https?:\/\/(localhost|127\.[\d.]+|10\.[\d.]+|192\.168\.[\d.]+|172\.(1[6-9]|2\d|3[01])\.[\d.]+|\[::1\]|host\.docker\.internal|[^/:]+\.local)(:\d+)?(\/|$)/i.test(
    u,
  );

interface Preset {
  id: string;
  label: string;
  name: string;
  kind: string;
  url: string;
  urlHint?: string;
  /** The built-in provider's key variable. */
  env?: string;
  priv?: boolean;
  /** A local server that usually needs no key. */
  noKey?: boolean;
}

const LABELS: Record<string, string> = {
  anthropic: "Anthropic",
  openai: "OpenAI",
  gemini: "Google Gemini",
  openrouter: "OpenRouter",
};

/** Presets for "Add provider": the built-in catalog plus common local servers. */
function presets(cfg: ConfigAll): Preset[] {
  return [
    ...cfg.catalog.map((c) => ({
      id: c.name,
      label: LABELS[c.name] ?? c.name,
      name: c.name,
      kind: c.kind,
      url: "",
      urlHint: c.base_url,
      env: c.env,
    })),
    {
      id: "ollama",
      label: "Ollama (on this machine)",
      name: "ollama",
      kind: "openai_compatible",
      url: "http://localhost:11434/v1",
      priv: true,
      noKey: true,
    },
    {
      id: "lmstudio",
      label: "LM Studio (on this machine)",
      name: "lmstudio",
      kind: "openai_compatible",
      url: "http://localhost:1234/v1",
      priv: true,
      noKey: true,
    },
    {
      id: "worker",
      label: "Antigravity worker (tiny-ai-worker)",
      name: "antigravity",
      kind: "agent_worker",
      url: "",
      noKey: true,
    },
    { id: "other", label: "Other OpenAI-compatible server", name: "", kind: "openai_compatible", url: "" },
  ];
}

/** One key line: a new key from a source, or an existing one kept by position. */
interface KeyLine {
  id: number;
  source: "paste" | "env" | "file" | "keep";
  value: string;
  weight: string;
  keep?: number;
}

const PLACEHOLDER = {
  paste: "paste the key (stored encrypted)",
  env: "NAME_OF_VARIABLE",
  file: "/run/secrets/key",
  keep: "",
};

let nextLine = 1;
const newLine = (source: KeyLine["source"], value = ""): KeyLine => ({
  id: nextLine++,
  source,
  value,
  weight: "1",
});

function ProviderDialog({
  cfg,
  provider,
  onSaved,
  onClose,
}: {
  cfg: ConfigAll;
  provider?: Provider;
  /** Called after a save, before the dialog closes. */
  onSaved?: (name: string) => void;
  onClose: () => void;
}) {
  const queryClient = useQueryClient();
  const list = presets(cfg);
  const isAdd = !provider;
  const [presetId, setPresetId] = useState("anthropic");
  const preset = isAdd ? list.find((p) => p.id === presetId) : undefined;
  const catalog = cfg.catalog.find((c) => c.name === (provider?.name ?? preset?.name));

  const firstLine = (p?: Preset) =>
    p?.noKey ? [] : [newLine("paste")];

  const [name, setName] = useState(provider?.name ?? preset?.name ?? "");
  const [kind, setKind] = useState(provider?.kind ?? preset?.kind ?? "openai_compatible");
  const [url, setUrl] = useState(provider?.base_url ?? preset?.url ?? "");
  const [priv, setPriv] = useState(provider?.allow_private ?? !!preset?.priv);
  // Models the provider serves in Anthropic's format (quirks.messages_models).
  const [messagesModels, setMessagesModels] = useState(
    ((provider?.quirks?.messages_models as string[] | undefined) ?? []).join(", "),
  );
  // A built-in provider needs only its key: its name, format and URL are
  // known. They stay one click away for a proxy or a second account.
  const [details, setDetails] = useState(!isAdd || !preset?.env);
  const [lines, setLines] = useState<KeyLine[]>(() =>
    provider
      ? provider.source === "saved"
        ? provider.keys.map((k, i) => ({ ...newLine("keep", k.label), weight: String(k.weight ?? 1), keep: i }))
        : []
      : firstLine(preset),
  );

  const choosePreset = (id: string) => {
    const p = list.find((x) => x.id === id)!;
    setPresetId(id);
    setName(p.name);
    setKind(p.kind);
    setUrl(p.url);
    setPriv(!!p.priv);
    setDetails(!p.env);
    setLines(firstLine(p));
  };
  const update = (id: number, change: Partial<KeyLine>) =>
    setLines((ls) => ls.map((l) => (l.id === id ? { ...l, ...change } : l)));

  const save = async () => {
    const n = name.trim();
    if (!n) throw new Error("A provider needs a name.");
    const keys: ProviderKeyInput[] = [];
    for (const l of lines) {
      const weight = Number(l.weight) > 1 ? Number(l.weight) : undefined;
      if (l.source === "keep") keys.push({ keep: l.keep, weight });
      else if (l.value.trim()) keys.push({ [l.source]: l.value.trim(), weight });
    }
    const workerKind = kind === "agent_worker";
    const quirks: Record<string, unknown> = { ...provider?.quirks };
    const anthropicFormat = messagesModels.split(",").map((m) => m.trim()).filter(Boolean);
    if (kind === "openai_compatible" && anthropicFormat.length > 0) quirks.messages_models = anthropicFormat;
    else delete quirks.messages_models;
    await gw.save(cfg.version, "providers", n, {
      provider: {
        kind,
        base_url: workerKind ? "" : url.trim(),
        allow_private: workerKind ? false : priv,
        keys: workerKind ? [] : keys,
        quirks,
        timeouts: provider?.timeouts ?? {},
      },
    });
    // The key or URL may have changed: check it again.
    await queryClient.resetQueries({ queryKey: queryKeys.providerModels(n) });
    onSaved?.(n);
  };

  let keyNote: string;
  if (preset?.noKey) keyNote = "A local server usually needs no key.";
  else keyNote = "A pasted key is encrypted with TINY_AIGW_SECRET_KEY before it is saved, and is never shown again.";
  if (catalog && !preset?.noKey) keyNote += ` With no key here, ${catalog.env} is used if it is set.`;

  const title = isAdd
    ? "Add provider"
    : `${provider.source === "environment" ? "Customize" : "Edit"} ${provider.name}`;

  return (
    <ConfigDialog open onOpenChange={(o) => !o && onClose()} title={title} saved="Provider saved" save={save}>
      {isAdd && (
        <Field label="Provider" htmlFor="preset">
          <Choice id="preset" value={presetId} onChange={choosePreset} options={list.map((p) => [p.id, p.label])} className="w-full" />
        </Field>
      )}
      {!details && (
        <Button type="button" variant="link" className="h-auto p-0" onClick={() => setDetails(true)}>
          Change name or URL
        </Button>
      )}
      {details && (
        <>
          <Field label="Name" htmlFor="pname" hint="Used in URLs and provider/model names.">
            <Input id="pname" value={name} disabled={!isAdd} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field label="API format" htmlFor="pkind">
            <Choice id="pkind" value={kind} onChange={setKind} options={cfg.provider_kinds} className="w-full" />
          </Field>
          {kind === "agent_worker" ? (
            <Text variant="meta" className="block">
              Worker providers have no upstream URL and no API key: a tiny-ai-worker dials out to this gateway and
              brings its own Antigravity CLI login.
            </Text>
          ) : (
            <>
              <Field label="Base URL" htmlFor="purl">
                <Input
                  id="purl"
                  value={url}
                  placeholder={preset?.urlHint || catalog?.base_url ? `${preset?.urlHint || catalog?.base_url} (default)` : "https://…"}
                  onChange={(e) => {
                    setUrl(e.target.value);
                    if (looksPrivate(e.target.value)) setPriv(true);
                  }}
                />
              </Field>
              <label className="flex items-center gap-2 text-sm">
                <Checkbox checked={priv} onCheckedChange={(v) => setPriv(v === true)} />
                The server is on this machine or a private network
              </label>
              {kind === "openai_compatible" && (
                <Field
                  label="Anthropic-format models"
                  htmlFor="pmessages"
                  hint="Models this provider serves only on /v1/messages, not /chat/completions: names, or a prefix ending in *, separated by commas. A name is listed in /v1/models; a prefix covers the rest. Usually empty."
                >
                  <Input
                    id="pmessages"
                    value={messagesModels}
                    placeholder="claude-sonnet-5-6, claude-*, anthropic/*"
                    onChange={(e) => setMessagesModels(e.target.value)}
                  />
                </Field>
              )}
            </>
          )}
        </>
      )}

      {kind !== "agent_worker" && (
      <Field label="API key" hint={keyNote}>
        <div className="space-y-2">
          {lines.map((l) => (
            <div key={l.id} className="flex items-center gap-2">
              {l.source === "keep" ? (
                <Text variant="meta" className="min-w-0 flex-1 truncate">
                  keep: {l.value}
                </Text>
              ) : (
                <>
                  <Choice
                    label="Key source"
                    value={l.source}
                    onChange={(v) => update(l.id, { source: v as KeyLine["source"] })}
                    options={[["paste", "paste key"], ["env", "environment variable"], ["file", "file"]]}
                    className="w-28 shrink-0 sm:w-40"
                  />
                  <Input
                    aria-label="Key"
                    className="min-w-0 flex-1"
                    type={l.source === "paste" ? "password" : "text"}
                    autoComplete="off"
                    value={l.value}
                    placeholder={PLACEHOLDER[l.source]}
                    onChange={(e) => update(l.id, { value: e.target.value })}
                  />
                </>
              )}
              {lines.length > 1 && (
                <Input
                  aria-label="Weight"
                  title="Weight: share of traffic when there are several keys"
                  className="w-16 shrink-0"
                  inputMode="numeric"
                  value={l.weight}
                  onChange={(e) => update(l.id, { weight: e.target.value })}
                />
              )}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                aria-label="Remove key"
                onClick={() => setLines((ls) => ls.filter((x) => x.id !== l.id))}
              >
                <X />
              </Button>
            </div>
          ))}
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => setLines((ls) => [...ls, newLine("paste")])}
          >
            <Plus />
            Add key
          </Button>
        </div>
      </Field>
      )}
      {provider?.source === "environment" && (
        <Text variant="meta" className="block">
          With no keys listed, a built-in provider uses its usual environment variable.
        </Text>
      )}
    </ConfigDialog>
  );
}
