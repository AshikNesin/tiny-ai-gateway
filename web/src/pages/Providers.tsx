import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { CircleCheck, CircleX, Loader2, Plus, RefreshCw, Server, X } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { Badge } from "@groot/ui/badge";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { Choice } from "@/components/Choice";
import { ConfigDialog } from "@/components/ConfigDialog";
import { ModelDialog } from "@/components/ModelDialog";
import { TableCard } from "@/components/TableCard";
import { configChanged, gw, keys as queryKeys, useConfig, useProviderModels } from "@/lib/api";
import type { ConfigAll, Provider, ProviderKeyInput } from "@/lib/types";

export function Providers() {
  const config = useConfig();
  const cfg = config.data;
  const [params, setParams] = useSearchParams();
  const [editing, setEditing] = useState<Provider | null>(null);
  // The provider whose models are being picked, and whether it was just added.
  const [picking, setPicking] = useState<{ name: string; added: boolean } | null>(null);
  const adding = params.has("add");

  const remove = useAction((name: string) => gw.remove(cfg!.version, "providers", name), {
    confirm: (name) => ({ title: `Delete ${name}?`, confirmLabel: "Delete", destructive: true }),
    success: "Provider deleted",
    errorTitle: "Could not delete the provider",
    fallback: "Unable to delete the provider",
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
          { header: "Name", cell: (p) => p.name, className: "font-medium" },
          { header: "API format", cell: (p) => p.kind },
          { header: "URL", cell: (p) => <span className="font-mono text-xs">{p.base_url}</span> },
          {
            header: "Keys",
            cell: (p) =>
              p.keys.map((k) => k.label + (k.weight && k.weight > 1 ? ` ×${k.weight}` : "")).join(", ") ||
              "none",
          },
          {
            header: "From",
            cell: (p) => (
              <Badge variant="outline">{p.source === "environment" ? "environment variable" : "saved"}</Badge>
            ),
          },
          { header: "Key", cell: (p) => <KeyCheck name={p.name} />, className: "whitespace-nowrap" },
          { header: "Used by", cell: (p) => p.used_by.join(", ") || "—" },
          {
            header: "",
            className: "text-right whitespace-nowrap",
            cell: (p) => (
              <>
                <Button variant="ghost" size="sm" onClick={() => setPicking({ name: p.name, added: false })}>
                  Add models
                </Button>
                <Button variant="ghost" size="sm" onClick={() => setEditing(p)}>
                  {p.source === "environment" ? "Customize" : "Edit"}
                </Button>
                {p.source === "saved" && !p.used_by.length && (
                  <Button variant="ghost" size="sm" onClick={() => void remove.run(p.name)}>
                    Delete
                  </Button>
                )}
              </>
            ),
          },
        ]}
      />
      {cfg && adding && (
        <ProviderDialog
          cfg={cfg}
          onSaved={(name) => setPicking({ name, added: true })}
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
                  title: `Pick models for ${picking.name}`,
                  description: `${picking.name} is saved. Pick the models apps may call, or skip and add them later.`,
                }
              : undefined
          }
          onClose={() => setPicking(null)}
        />
      )}
    </PageLayout>
  );
}

/**
 * Whether the provider's key works, found by asking for its model list (the
 * same request "Add models" makes, so the answer is shared and cached).
 */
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
        <span className="inline-flex items-center gap-1.5 text-success">
          <CircleCheck className="size-3.5" />
          {list.data!.models.length} models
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
    await gw.save(cfg.version, "providers", n, {
      provider: {
        kind,
        base_url: url.trim(),
        allow_private: priv,
        keys,
        quirks: provider?.quirks ?? {},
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
        </>
      )}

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
      {provider?.source === "environment" && (
        <Text variant="meta" className="block">
          With no keys listed, a built-in provider uses its usual environment variable.
        </Text>
      )}
    </ConfigDialog>
  );
}
