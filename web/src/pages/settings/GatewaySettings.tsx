import { useEffect, useState } from "react";
import { Download, Gauge, Loader2, Palette } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@groot/ui/card";
import { Checkbox } from "@groot/ui/checkbox";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { SkeletonCard } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { ThemeSettings } from "@groot/shell/components/ThemeSettings";
import { useAction } from "@groot/shell/lib/feedback";
import { Settings, type SettingsSection } from "@groot/shell/pages/settings/Settings";
import { numberOrUndefined } from "@/components/ConfigDialog";
import { configChanged, gw, useConfig } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import type { Settings as GatewaySettingsFile } from "@/lib/types";

const MB = 1024 * 1024;
const text = (v: number | undefined) => (v ? String(v) : "");

/** Form values: every box is text; empty means "the default". */
function draftOf(s: GatewaySettingsFile) {
  const kl = s.defaults.key_limits ?? {};
  return {
    auto: s.auto_providers !== false,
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
        auto_providers: d.auto ? undefined : false,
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
          <label className="flex items-center gap-2 text-sm">
            <Checkbox checked={draft.auto} onCheckedChange={(v) => setDraft({ ...draft, auto: v === true })} />
            Turn on each built-in provider whose key variable is set
          </label>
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

const SECTIONS: SettingsSection[] = [
  {
    id: "limits",
    label: "Limits",
    group: "Gateway",
    icon: Gauge,
    description: "Default limits for keys, request size and how long the request log is kept.",
    keywords: ["rate", "rpm", "tpm", "retention", "body", "providers"],
    element: <LimitsSettings />,
  },
  {
    id: "backup",
    label: "Backup",
    group: "Gateway",
    icon: Download,
    description: "Save the configuration to a file.",
    keywords: ["export", "yaml", "import"],
    element: <BackupSettings />,
  },
  {
    id: "appearance",
    label: "Appearance",
    group: "Personal",
    icon: Palette,
    description: "How the admin page looks on this device.",
    keywords: ["theme", "dark", "light", "system"],
    items: [{ label: "Theme", description: "Light, dark or system" }],
    element: <ThemeSettings />,
  },
];

export function GatewaySettingsPage() {
  return <Settings sections={SECTIONS} />;
}
