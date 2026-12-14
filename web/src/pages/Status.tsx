import { Activity, Server } from "lucide-react";
import { StatTile } from "@groot/ui/stat-tile";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { TableCard } from "@/components/TableCard";
import { TILE } from "@/components/tile";
import { useStatus } from "@/lib/api";
import { formatDateTime, fromNow, num } from "@/lib/format";
import type { DeploymentHealth } from "@/lib/types";

/** Deployment ids are "model#index"; the index only matters past the first. */
const deploymentName = (id: string) =>
  id.replace(/#0$/, "").replace(/#(\d+)$/, (_, i: string) => ` (deployment ${Number(i) + 1})`);

function HealthBadge({ h }: { h: DeploymentHealth }) {
  if (h.state === "open") return <StatusBadge status="error" label="paused after failures" />;
  if (h.state === "half_open") return <StatusBadge status="warning" label="testing again" />;
  if (h.cooldown_until && new Date(h.cooldown_until) > new Date())
    return (
      <span title={`until ${formatDateTime(h.cooldown_until)}`}>
        <StatusBadge status="pending" label="cooling down" />
      </span>
    );
  // Still in use, but its last attempts failed: say so before it gets paused.
  if (h.consecutive_failures > 0)
    return (
      <span title={h.consecutive_failures === 1 ? "The last attempt failed; it is paused after 5 in a row" : `The last ${h.consecutive_failures} attempts failed; it is paused after 5 in a row`}>
        <StatusBadge status="warning" label="degraded" />
      </span>
    );
  return <StatusBadge status="success" label="ok" />;
}

export function StatusPage() {
  const status = useStatus();
  const s = status.data;
  const health = Object.entries(s?.health ?? {}).sort(([a], [b]) => a.localeCompare(b));
  const facts = [
    ["Version", s?.version ?? "…"],
    ["Configuration loaded", s ? <span title={formatDateTime(s.loaded_at)}>{fromNow(s.loaded_at)}</span> : "…"],
    ["Requests logged", num(s?.usage_queue.written)],
    ["Log records dropped", num(s?.usage_queue.dropped)],
  ] as const;

  return (
    <PageLayout title="Status" description="What the running gateway is using right now." maxWidth="6xl">
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {facts.map(([label, value]) => (
          <StatTile key={label} label={label} value={value} className={TILE} />
        ))}
      </div>

      <section className="space-y-3">
        <div>
          <h2 className="text-base font-semibold">Deployments</h2>
          <Text variant="meta">
            A deployment is one model on one provider. Counts are attempts, not requests: a request
            the gateway retried after a provider error counts once per try. After 5 failures in a
            row the gateway pauses the deployment for a while and uses fallbacks.
          </Text>
        </div>
        <TableCard
          rows={s ? health : undefined}
          rowKey={([id]) => id}
          isLoading={status.isLoading}
          error={status.error}
          onRetry={() => void status.refetch()}
          empty={{ icon: Activity, title: "No traffic since the gateway started" }}
          columns={[
            { header: "Deployment", cell: ([id]) => deploymentName(id), className: "font-medium" },
            { header: "State", cell: ([, h]) => <HealthBadge h={h} /> },
            { header: "Attempts", cell: ([, h]) => num(h.requests), className: "text-right tabular-nums" },
            { header: "Failed", cell: ([, h]) => num(h.errors), className: "text-right tabular-nums" },
            {
              header: "Failures in a row",
              cell: ([, h]) => h.consecutive_failures || 0,
              className: "text-right tabular-nums",
            },
          ]}
        />
      </section>

      <section className="space-y-3">
        <h2 className="text-base font-semibold">Providers in use</h2>
        <TableCard
          rows={s?.providers}
          rowKey={(p) => p.Name}
          isLoading={status.isLoading}
          empty={{ icon: Server, title: "No providers" }}
          columns={[
            { header: "Provider", cell: (p) => p.Name, className: "font-medium" },
            { header: "API format", cell: (p) => p.Kind },
            { header: "URL", cell: (p) => <span className="font-mono text-xs">{p.BaseURL}</span> },
            { header: "Keys", cell: (p) => p.Keys || "none", className: "text-right tabular-nums" },
          ]}
        />
      </section>

      {s && (
        <details>
          <summary className="cursor-pointer text-sm text-muted-foreground">Raw status (JSON)</summary>
          <pre className="mt-2 max-h-96 overflow-auto rounded-xl border bg-muted/40 p-3 font-mono text-xs">
            {JSON.stringify(s, null, 2)}
          </pre>
        </details>
      )}
    </PageLayout>
  );
}
