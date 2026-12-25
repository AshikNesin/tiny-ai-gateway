import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { Download, ExternalLink, Loader2 } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import { StatusBadge } from "@groot/ui/status-badge";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@groot/ui/card";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@groot/ui/select";
import { Textarea } from "@groot/ui/textarea";
import { SkeletonCard } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { ThemeSettings } from "@groot/shell/components/ThemeSettings";
import { useAction } from "@groot/shell/lib/feedback";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { numberOrUndefined } from "@/components/ConfigDialog";
import { AllowlistPicker } from "@/components/AllowlistPicker";
import { CopyField } from "@/components/copy";
import { configChanged, gw, useConfig, useTailnet } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import type {
  ExitNodePeer,
  ExitNodeStatus,
  Settings as GatewaySettingsFile,
  TailnetSettings,
  TailnetStatus,
} from "@/lib/types";

const MB = 1024 * 1024;
const text = (v: number | undefined) => (v ? String(v) : "");

/** Form values: every box is text; empty means "the default". */
function draftOf(s: GatewaySettingsFile) {
  const kl = s.defaults.key_limits ?? {};
  return {
    rpm: text(kl.rpm),
    tpm: text(kl.tpm),
    concurrency: text(kl.concurrency),
    bodyMB: kl.max_body_bytes ? String(kl.max_body_bytes / MB) : "",
    retention: text(s.defaults.request_retention_days),
    bodyRetention: text(s.defaults.body_retention_days),
  };
}

function LimitsSettings() {
  const { data: cfg, isLoading } = useConfig();
  const [draft, setDraft] = useState<ReturnType<typeof draftOf> | null>(null);
  useEffect(() => {
    if (cfg) setDraft(draftOf(cfg.settings));
  }, [cfg]);

  const save = useAction(
    (d: ReturnType<typeof draftOf>) => {
      const s = cfg!.settings;
      const body = numberOrUndefined(d.bodyMB);
      return gw.saveSettings(cfg!.version, {
        ...s,
        defaults: {
          ...s.defaults,
          key_limits: {
            ...s.defaults.key_limits,
            rpm: numberOrUndefined(d.rpm) || undefined,
            tpm: numberOrUndefined(d.tpm) || undefined,
            concurrency: numberOrUndefined(d.concurrency) || undefined,
            max_body_bytes: body ? Math.round(body * MB) : undefined,
          },
          request_retention_days: numberOrUndefined(d.retention) || undefined,
          body_retention_days: numberOrUndefined(d.bodyRetention) || undefined,
        },
      });
    },
    {
      success: "Settings saved",
      errorTitle: "Could not save the settings",
      fallback: "Unable to save the settings",
      invalidate: configChanged,
    },
  );

  if (isLoading || !cfg || !draft) return <SkeletonCard description />;
  const set = (k: keyof typeof draft) => (e: React.ChangeEvent<HTMLInputElement>) =>
    setDraft({ ...draft, [k]: e.target.value });
  const box = (k: keyof typeof draft, label: string, placeholder: string) => (
    <Field label={label} htmlFor={k}>
      <Input id={k} inputMode="numeric" value={draft[k] as string} placeholder={placeholder} onChange={set(k)} />
    </Field>
  );

  return (
    <Card>
      <CardHeader>
        <CardTitle>Defaults</CardTitle>
        <CardDescription>Limits here apply to every key that does not set its own.</CardDescription>
      </CardHeader>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save.run(draft);
        }}
      >
        <CardContent className="space-y-4 pb-6">
          <div className="grid gap-4 sm:grid-cols-2">
            {box("rpm", "Requests / min per key", "unlimited")}
            {box("tpm", "Tokens / min per key", "unlimited")}
            {box("concurrency", "Concurrent requests per key", "unlimited")}
            {box("bodyMB", "Max request body (MB)", "25")}
            {box("retention", "Keep request log (days)", "30")}
            {box("bodyRetention", "Keep stored bodies (days)", "7")}
          </div>
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" disabled={save.isPending}>
            {save.isPending && <Loader2 className="animate-spin" />}
            Save
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}

function BackupSettings() {
  const { data: cfg } = useConfig();
  const download = useAction(() => gw.exportConfig(), {
    errorTitle: "Export failed",
    fallback: "Unable to export the configuration",
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>Export configuration</CardTitle>
        <CardDescription>
          Download the whole configuration as YAML. Load it into a gateway with{" "}
          <code className="font-mono">tiny-ai-gateway config import</code>. Stored keys stay encrypted
          in it: they open only with the same TINY_AIGW_SECRET_KEY.
        </CardDescription>
      </CardHeader>
      <CardContent>
        {cfg && (
          <Text variant="meta">
            Configuration version {cfg.version}
            {cfg.updated_at && `, changed ${formatDateTime(cfg.updated_at)}`}
            {cfg.imported_from ? `. First imported from ${cfg.imported_from}.` : "."}
          </Text>
        )}
      </CardContent>
      <CardFooter className="justify-end">
        <Button variant="outline" disabled={download.isPending} onClick={() => void download.run()}>
          <Download />
          Export
        </Button>
      </CardFooter>
    </Card>
  );
}

/** Settings › Limits and defaults. */
export function LimitsPage() {
  return (
    <PageLayout
      title="Limits and defaults"
      description="Default limits for keys, request size and how long the request log is kept."
      maxWidth="4xl"
    >
      <LimitsSettings />
    </PageLayout>
  );
}

/** Settings › Backup. */
export function BackupPage() {
  return (
    <PageLayout title="Backup" description="Save the configuration to a file." maxWidth="4xl">
      <BackupSettings />
    </PageLayout>
  );
}

/** Settings › Appearance. */
export function AppearancePage() {
  return (
    <PageLayout title="Appearance" description="How the admin page looks on this device." maxWidth="4xl">
      <ThemeSettings />
    </PageLayout>
  );
}

/** The tailnet form: lists are one entry per line or comma; numbers are text. */
function tailnetDraft(t: TailnetSettings | undefined) {
  return {
    enabled: !!t?.enabled,
    keyless: !!t?.keyless,
    log_bodies: !!t?.log_bodies,
    allow: (t?.allow ?? []).join("\n"),
    deny: (t?.deny ?? []).join("\n"),
    models: (t?.models ?? []).join(", "),
    rpm: text(t?.rpm),
    tpm: text(t?.tpm),
    concurrency: text(t?.concurrency),
    budget: text(t?.budget_usd_month),
  };
}

const list = (v: string) =>
  v
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean);

function NodeState({ st }: { st?: TailnetStatus }) {
  switch (st?.state) {
    case "running":
      return <StatusBadge status="success" label="connected" />;
    case "needs_login":
      return <StatusBadge status="warning" label="waiting for login" />;
    case "starting":
      return <StatusBadge status="pending" label="starting" />;
    case "error":
      return <StatusBadge status="error" label="error" />;
    default:
      return <StatusBadge status="cancelled" label="off" />;
  }
}

function OutboundPathBadge({ en }: { en?: ExitNodeStatus }) {
  if (en?.active_path === "exit_node") {
    return <StatusBadge status="success" label="Exit node" />;
  }
  if (en?.status === "fallback_direct") {
    return <StatusBadge status="warning" label="Direct (fallback)" />;
  }
  return <StatusBadge status="cancelled" label="Direct" />;
}

const exitPeerValue = (p: ExitNodePeer) => p.dns_name || p.hostname || p.id;
const exitPeerLabel = (p: ExitNodePeer) => {
  const name = p.hostname || p.dns_name || p.id;
  const ip = p.ips?.[0];
  const state = p.online ? "online" : "offline";
  return ip ? `${name} (${ip}, ${state})` : `${name} (${state})`;
};
const isAutoExitValue = (v: string) => {
  const low = v.trim().toLowerCase();
  return low === "auto" || low === "auto:any" || low === "true";
};

/** What the node is: its name, tailnet and addresses, or how to log it in. */
function NodeCard() {
  const { data: tn } = useTailnet();
  const st = tn?.status;
  const en = tn?.exit_node;
  const url = st?.name ? `${st.https ? "https" : "http"}://${st.name}` : "";
  const activeNodeName = en?.active_node?.dns_name || en?.active_node?.hostname || en?.active_node?.id;
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          Node <NodeState st={st} />
        </CardTitle>
        <CardDescription>
          The gateway joins your tailnet as a machine of its own (tsnet), with its state in the data folder. It serves
          the same API there as on its public port.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-3 text-sm">
        {tn?.forced && (
          <Text variant="meta">
            On because TINY_AIGW_TAILSCALE is set (or -tailscale): the switch below cannot turn it off.
          </Text>
        )}
        {st?.state === "needs_login" && st.login_url && (
          <div className="space-y-1.5">
            <Text variant="meta">
              Open this link to add the gateway to your tailnet, or set TS_AUTHKEY to an auth key and restart.
            </Text>
            <a className="inline-flex items-center gap-1 font-mono underline" href={st.login_url} target="_blank" rel="noreferrer">
              {st.login_url} <ExternalLink className="size-3.5" />
            </a>
          </div>
        )}
        {st?.error && <p className="text-destructive">{st.error}</p>}
        {st?.name && (
          <dl className="grid grid-cols-[8rem_1fr] gap-y-1.5">
            <dt className="text-muted-foreground">Machine</dt>
            <dd className="font-mono">{st.name}</dd>
            <dt className="text-muted-foreground">Tailnet</dt>
            <dd>{st.tailnet}</dd>
            <dt className="text-muted-foreground">Addresses</dt>
            <dd className="font-mono">{(st.ips ?? []).join("  ")}</dd>
            <dt className="text-muted-foreground">HTTPS</dt>
            <dd>{st.https ? "on" : "off: turn on HTTPS certificates in the Tailscale admin console"}</dd>
            <dt className="text-muted-foreground">Outbound path</dt>
            <dd className="flex flex-wrap items-center gap-2">
              <OutboundPathBadge en={en} />
              {en?.active_path === "exit_node" && activeNodeName && (
                <span className="font-mono text-xs text-muted-foreground">{activeNodeName}</span>
              )}
            </dd>
          </dl>
        )}
        {url && st?.state === "running" && (
          <div className="space-y-2">
            <Field label="Base URL on the tailnet">
              <CopyField value={`${url}/v1`} what="Base URL" />
            </Field>
            <Link to="/connect" className="inline-flex items-center gap-1 text-xs text-primary hover:underline">
              Use this address on Connect →
            </Link>
          </div>
        )}
        {tn && (tn.spend_usd_month > 0 || tn.inflight > 0) && (
          <Text variant="meta">
            Keyless calls this month: ${tn.spend_usd_month.toFixed(4)}
            {tn.inflight > 0 && `, ${tn.inflight} running now`}
          </Text>
        )}
      </CardContent>
    </Card>
  );
}

/** Outbound Tailscale exit node configuration and live active path (ADR-0053). */
function ExitNodeCard() {
  const { data: cfg, isLoading } = useConfig();
  const { data: tn } = useTailnet();
  const savedExitNode = cfg?.settings.tailnet?.exit_node ?? "";
  const [draft, setDraft] = useState<string>(savedExitNode);
  const [customOpen, setCustomOpen] = useState(false);

  useEffect(() => {
    if (cfg) {
      setDraft(cfg.settings.tailnet?.exit_node ?? "");
      setCustomOpen(false);
    }
  }, [cfg?.version, cfg?.settings.tailnet?.exit_node]);

  const save = useAction(
    (exitNode: string) => {
      const cur = cfg!.settings.tailnet;
      return gw.saveTailnet(cfg!.version, {
        enabled: !!cur?.enabled,
        keyless: !!cur?.keyless,
        log_bodies: !!cur?.log_bodies,
        allow: cur?.allow ?? [],
        deny: cur?.deny ?? [],
        models: cur?.models ?? [],
        rpm: cur?.rpm,
        tpm: cur?.tpm,
        concurrency: cur?.concurrency,
        budget_usd_month: cur?.budget_usd_month,
        exit_node: exitNode.trim(),
      });
    },
    {
      success: "Exit node setting saved",
      errorTitle: "Could not save exit node setting",
      fallback: "Unable to save exit node setting",
      invalidate: configChanged,
    },
  );

  if (isLoading || !cfg) return <SkeletonCard description />;

  const en = tn?.exit_node;
  const available = en?.available ?? [];
  const forced = !!tn?.exit_node_forced;
  const trimmed = draft.trim();
  const matchesPeer = available.some((p) => exitPeerValue(p) === trimmed);
  const selectVal = customOpen
    ? "__custom__"
    : trimmed === ""
      ? "__off__"
      : isAutoExitValue(trimmed)
        ? "auto"
        : matchesPeer
          ? trimmed
          : "__custom__";

  const activeNode = en?.active_node;
  const activeNodeName = activeNode?.dns_name || activeNode?.hostname || activeNode?.id;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          Outbound exit node <OutboundPathBadge en={en} />
        </CardTitle>
        <CardDescription>
          Route outbound upstream LLM API traffic through a Tailscale exit node via the embedded tsnet node. If the
          tailnet or exit node is unavailable, requests automatically fall back to direct outbound. Loopback providers
          (localhost / 127.0.0.1) always dial directly.
        </CardDescription>
      </CardHeader>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save.run(draft);
        }}
      >
        <CardContent className="space-y-4 pb-6 text-sm">
          <dl className="grid grid-cols-[9rem_1fr] gap-y-1.5 rounded-lg border bg-muted/30 p-3">
            <dt className="text-muted-foreground">Active path</dt>
            <dd className="font-medium">
              {en?.active_path === "exit_node" ? "Exit node (via tsnet)" : "Direct outbound"}
            </dd>
            {en?.configured && (
              <>
                <dt className="text-muted-foreground">Configured</dt>
                <dd className="font-mono">{en.configured}</dd>
              </>
            )}
            {en?.active_path === "exit_node" && activeNode && (
              <>
                <dt className="text-muted-foreground">Active exit node</dt>
                <dd className="font-mono">
                  {activeNodeName}
                  {activeNode.ips?.length ? ` (${activeNode.ips.join(", ")})` : ""}
                </dd>
              </>
            )}
            {en?.status === "fallback_direct" && en.reason && (
              <>
                <dt className="text-muted-foreground">Fallback reason</dt>
                <dd className="text-amber-700 dark:text-amber-400">{en.reason}</dd>
              </>
            )}
          </dl>

          {forced && (
            <Text variant="meta">
              Overridden by TINY_AIGW_TAILSCALE_EXIT_NODE (or --tailscale-exit-node) to{" "}
              <code className="font-mono">{en?.configured}</code>. Unset the environment variable or flag to manage this
              setting here.
            </Text>
          )}

          <Field
            label="Exit node"
            htmlFor="tn-exit-node"
            hint={
              available.length > 0
                ? `${available.filter((p) => p.online).length} online of ${available.length} advertised exit node${available.length === 1 ? "" : "s"} discovered on your tailnet.`
                : "Start the tailnet node to discover advertised exit nodes, or pick Auto / Custom."
            }
          >
            <Select
              value={selectVal}
              disabled={forced}
              onValueChange={(next) => {
                if (next === "__off__") {
                  setCustomOpen(false);
                  setDraft("");
                } else if (next === "auto") {
                  setCustomOpen(false);
                  setDraft("auto");
                } else if (next === "__custom__") {
                  setCustomOpen(true);
                  if (trimmed === "" || isAutoExitValue(trimmed)) {
                    setDraft("");
                  }
                } else {
                  setCustomOpen(false);
                  setDraft(next);
                }
              }}
            >
              <SelectTrigger id="tn-exit-node">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="__off__">Off (direct outbound)</SelectItem>
                <SelectItem value="auto">Auto (first online exit node)</SelectItem>
                {available.map((p) => (
                  <SelectItem key={p.id || exitPeerValue(p)} value={exitPeerValue(p)}>
                    {exitPeerLabel(p)}
                  </SelectItem>
                ))}
                <SelectItem value="__custom__">Custom (hostname, DNS name, IP, or node ID)…</SelectItem>
              </SelectContent>
            </Select>
          </Field>

          {selectVal === "__custom__" && (
            <Field
              label="Custom exit node"
              htmlFor="tn-exit-node-custom"
              hint="Enter a peer hostname, MagicDNS name, Tailscale IP (100.x.y.z), or StableNodeID."
            >
              <Input
                id="tn-exit-node-custom"
                className="font-mono"
                disabled={forced}
                value={draft}
                placeholder="exit-nyc.tail1234.ts.net or 100.64.0.10"
                onChange={(e) => setDraft(e.target.value)}
              />
            </Field>
          )}
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" disabled={save.isPending || forced}>
            {save.isPending && <Loader2 className="animate-spin" />}
            Save
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}

function TailnetSettingsCard() {
  const { data: cfg, isLoading } = useConfig();
  const [draft, setDraft] = useState<ReturnType<typeof tailnetDraft> | null>(null);
  useEffect(() => {
    if (cfg) setDraft(tailnetDraft(cfg.settings.tailnet));
  }, [cfg]);

  const save = useAction(
    (d: ReturnType<typeof tailnetDraft>) =>
      gw.saveTailnet(cfg!.version, {
        enabled: d.enabled,
        keyless: d.keyless,
        exit_node: cfg!.settings.tailnet?.exit_node ?? "",
        log_bodies: d.log_bodies,
        allow: list(d.allow),
        deny: list(d.deny),
        models: list(d.models),
        rpm: numberOrUndefined(d.rpm) || undefined,
        tpm: numberOrUndefined(d.tpm) || undefined,
        concurrency: numberOrUndefined(d.concurrency) || undefined,
        budget_usd_month: numberOrUndefined(d.budget) || undefined,
      }),
    {
      success: "Tailnet settings saved",
      errorTitle: "Could not save the tailnet settings",
      fallback: "Unable to save the tailnet settings",
      invalidate: configChanged,
    },
  );

  if (isLoading || !cfg || !draft) return <SkeletonCard description />;
  const set = (k: keyof typeof draft) => (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
    setDraft({ ...draft, [k]: e.target.value });
  const box = (k: "rpm" | "tpm" | "concurrency" | "budget", label: string, placeholder: string) => (
    <Field label={label} htmlFor={`tn-${k}`}>
      <Input id={`tn-${k}`} inputMode="decimal" value={draft[k]} placeholder={placeholder} onChange={set(k)} />
    </Field>
  );
  const check = (k: "enabled" | "keyless" | "log_bodies", label: string, note: string) => (
    <label className="flex items-start gap-2 text-sm">
      <Checkbox className="mt-0.5" checked={draft[k]} onCheckedChange={(v) => setDraft({ ...draft, [k]: v === true })} />
      <span>
        {label}
        <span className="block text-muted-foreground">{note}</span>
      </span>
    </label>
  );

  return (
    <Card>
      <CardHeader>
        <CardTitle>Access</CardTitle>
        <CardDescription>
          Keyless calls run as the built-in caller Tailnet, with the limits below. A valid virtual key still runs as
          that key; when keyless is on, blank or unrecognized keys fall back to Tailnet. The public port always needs a
          key.
        </CardDescription>
      </CardHeader>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save.run(draft);
        }}
      >
        <CardContent className="space-y-5 pb-6">
          {check("enabled", "Join the tailnet", "Run the gateway's own tailnet node and serve the API there.")}
          {check(
            "keyless",
            "Let tailnet machines call without a key",
            "Any machine on the tailnet (including shared nodes) that passes the allow/deny lists below.",
          )}
          {check(
            "log_bodies",
            "Store prompts and responses",
            "Keep what keyless calls send and receive, like a key set to store bodies.",
          )}
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Allow" htmlFor="tn-allow" hint="IP addresses or CIDR prefixes, one per line. Empty: every machine.">
              <Textarea id="tn-allow" rows={3} className="font-mono" value={draft.allow} placeholder="100.64.0.0/10" onChange={set("allow")} />
            </Field>
            <Field label="Deny" htmlFor="tn-deny" hint="Wins over Allow.">
              <Textarea id="tn-deny" rows={3} className="font-mono" value={draft.deny} placeholder="100.101.102.103" onChange={set("deny")} />
            </Field>
          </div>
          <Field label="Models" hint="Nothing picked: every model.">
            <AllowlistPicker id="tn-models" value={draft.models} onChange={(v) => setDraft({ ...draft, models: v })} />
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            {box("rpm", "Requests / min", "gateway default")}
            {box("tpm", "Tokens / min", "gateway default")}
            {box("concurrency", "Concurrent requests", "gateway default")}
            {box("budget", "Monthly budget (USD)", "none")}
          </div>
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" disabled={save.isPending}>
            {save.isPending && <Loader2 className="animate-spin" />}
            Save
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}

/** Settings › Tailnet (ADR-0044, ADR-0045, ADR-0053). */
export function TailnetPage() {
  return (
    <PageLayout
      title="Tailnet"
      description="Serve the gateway on your Tailscale network, route outbound LLM traffic through an exit node, and let your own machines call without a key."
      maxWidth="4xl"
    >
      <div className="space-y-6">
        <NodeCard />
        <ExitNodeCard />
        <TailnetSettingsCard />
      </div>
    </PageLayout>
  );
}
