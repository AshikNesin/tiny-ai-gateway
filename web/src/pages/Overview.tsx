import { useState } from "react";
import { Link } from "react-router-dom";
import {
  BarChart3,
  CheckCircle2,
  Circle,
  CircleDollarSign,
  Coins,
  Send,
  TriangleAlert,
} from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@groot/ui/card";
import { Skeleton } from "@groot/ui/loading-skeleton";
import { StatTile } from "@groot/ui/stat-tile";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { TableCard } from "@/components/TableCard";
import { TILE } from "@/components/tile";
import { useConfig, useKeys, useRequests, useUsage } from "@/lib/api";
import { keyLabel, num, usd } from "@/lib/format";
import type { UsageRow } from "@/lib/types";

const GROUPS = ["model", "key", "provider", "route", "day"];

export function Overview() {
  const [since, setSince] = useState("24h");
  const [group, setGroup] = useState("model");
  const usage = useUsage(since, group);
  const { data: gatewayKeys } = useKeys(true);
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));
  const rows = usage.data?.rows;

  const total = (rows ?? []).reduce(
    (t, r) => ({
      req: t.req + r.requests,
      err: t.err + r.errors,
      tok: t.tok + r.input_tokens + r.output_tokens,
      cost: t.cost + r.cost_usd,
    }),
    { req: 0, err: 0, tok: 0, cost: 0 },
  );
  const stats = [
    { label: "Requests", value: num(total.req), icon: <Send className="size-3.5" /> },
    {
      label: "Errors",
      value: total.req ? `${((100 * total.err) / total.req).toFixed(1)}%` : "—",
      icon: <TriangleAlert className="size-3.5" />,
    },
    { label: "Tokens", value: num(total.tok), icon: <Coins className="size-3.5" /> },
    { label: "Cost", value: usd(total.cost), icon: <CircleDollarSign className="size-3.5" /> },
  ];

  const groupLabel = (r: UsageRow) => {
    if (group === "key") return keyLabel(r.group, names);
    if (r.group) return r.group;
    return group === "model" || group === "provider" ? "(refused before a provider)" : "—";
  };

  return (
    <PageLayout
      title="Overview"
      description="Traffic through the gateway. Refreshes every 5 seconds."
      maxWidth="6xl"
      actions={
        <>
          <Choice label="Since" value={since} onChange={setSince} options={[["1h", "last hour"], ["24h", "last 24 hours"], ["7d", "last 7 days"], ["30d", "last 30 days"]]} className="w-36" />
          <Choice
            label="Group by"
            value={group}
            onChange={setGroup}
            options={GROUPS.map((g) => [g, `by ${g}`])}
            className="w-32"
          />
        </>
      }
    >
      <GetStarted />
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {stats.map((s) =>
          usage.isLoading ? (
            <Skeleton key={s.label} className="h-[74px] rounded-2xl" />
          ) : (
            <StatTile key={s.label} label={s.label} value={s.value} icon={s.icon} className={TILE} />
          ),
        )}
      </div>
      <TableCard
        rows={rows}
        rowKey={(r) => r.group}
        isLoading={usage.isLoading}
        error={usage.error}
        onRetry={() => void usage.refetch()}
        empty={{
          icon: BarChart3,
          title: "No requests in this period",
          description: "Requests show up here as soon as an app uses a gateway key.",
        }}
        columns={[
          { header: group[0].toUpperCase() + group.slice(1), cell: groupLabel, className: "font-medium" },
          { header: "Requests", cell: (r) => num(r.requests), className: "text-right tabular-nums" },
          { header: "Errors", cell: (r) => num(r.errors), className: "text-right tabular-nums" },
          { header: "Input tokens", cell: (r) => num(r.input_tokens), className: "text-right tabular-nums" },
          { header: "Output tokens", cell: (r) => num(r.output_tokens), className: "text-right tabular-nums" },
          { header: "Cost", cell: (r) => usd(r.cost_usd), className: "text-right tabular-nums" },
          {
            header: "Avg TTFT",
            cell: (r) => `${num(Math.round(r.avg_ttft_ms))} ms`,
            className: "text-right tabular-nums",
          },
        ]}
      />
    </PageLayout>
  );
}

/** The first-run checklist, shown until every step is done. */
function GetStarted() {
  const { data: cfg } = useConfig();
  const { data: gatewayKeys } = useKeys(true);
  const { data: recent } = useRequests(20);
  if (!cfg || !gatewayKeys || !recent) return null;

  const steps = [
    {
      done: cfg.providers.length > 0,
      title: "Connect a provider",
      help: "Set ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY or OPENROUTER_API_KEY before starting, or add one here (a local Ollama works too).",
      action: { label: "Add provider", to: "/settings/providers?add=1" },
    },
    {
      done: gatewayKeys.some((k) => !k.revoked_at),
      title: "Create a key for your app",
      help: "Apps use a gateway key in place of the provider's key.",
      action: { label: "Create a key", to: "/settings/keys?add=1" },
    },
    {
      done: recent.some((r) => r.key_id !== "admin"),
      title: "Send a request",
      help: "Point a coding agent or app at the gateway: pick it on the Connect page and copy the steps.",
      action: { label: "Connect an app", to: "/settings/connect" },
    },
  ];
  if (steps.every((s) => s.done)) return null;
  const next = steps.findIndex((s) => !s.done);

  return (
    <Card className="border-primary/30">
      <CardHeader>
        <CardTitle>Get started</CardTitle>
      </CardHeader>
      <CardContent>
        <ol className="space-y-3">
          {steps.map((s, i) => (
            <li key={s.title} className="flex gap-3">
              {s.done ? (
                <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" />
              ) : (
                <Circle className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
              )}
              <div className="min-w-0 space-y-1.5">
                <p className={cn("text-sm font-medium", s.done && "text-muted-foreground line-through")}>
                  {s.title}
                </p>
                {i === next && (
                  <>
                    <Text variant="meta" className="block">
                      {s.help}
                    </Text>
                    {s.action && (
                      <Button asChild size="sm">
                        <Link to={s.action.to}>{s.action.label}</Link>
                      </Button>
                    )}
                  </>
                )}
              </div>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  );
}
