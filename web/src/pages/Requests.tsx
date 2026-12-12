import { useCallback, useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { FileText, List, Pause, Play, SearchX } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { RequestDetail, RequestStatus } from "@/components/RequestDetail";
import { TableCard } from "@/components/TableCard";
import { useKeys, useRequests } from "@/lib/api";
import {
  compact,
  formatDateTime,
  keyLabel,
  ms,
  num,
  priceNote,
  shortTime,
  usd,
} from "@/lib/format";
import type { RequestRow } from "@/lib/types";

const LIMIT = 200;

/** Which requests the status filter keeps. */
const outcomes: Record<string, (r: RequestRow) => boolean> = {
  all: () => true,
  errors: (r) => r.status >= 400 || r.stream_truncated,
  ok: (r) => r.status < 400 && !r.stream_truncated,
  bodies: (r) => !!r.has_body,
};

export function Requests() {
  const [params, setParams] = useSearchParams();
  const key = params.get("key") ?? "";
  const outcome = params.get("show") ?? "all";
  const setParam = (name: string, value: string, empty: string) =>
    setParams(
      (p) => {
        if (value === empty) p.delete(name);
        else p.set(name, value);
        return p;
      },
      { replace: true },
    );

  const [live, setLive] = useState(true);
  const [openId, setOpenId] = useState<string | null>(null);
  const list = useRequests(LIMIT, key, live && openId === null);
  const { data: gatewayKeys } = useKeys();
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));

  const rows = useMemo(
    () => list.data?.filter(outcomes[outcome] ?? outcomes.all),
    [list.data, outcome],
  );
  const open = rows?.find((r) => r.id === openId) ?? null;
  const step = useCallback(
    (delta: -1 | 1) => {
      if (!rows) return;
      const i = rows.findIndex((r) => r.id === openId);
      const next = rows[i + delta];
      if (next) setOpenId(next.id);
    },
    [rows, openId],
  );

  const filtered = key !== "" || outcome !== "all";
  const right = "text-right tabular-nums";
  return (
    <PageLayout
      title="Requests"
      description="Every call through the gateway, newest first. Click one to see its timings and, for keys that store bodies, the conversation."
      maxWidth="6xl"
      actions={
        <Button
          variant="outline"
          onClick={() => setLive(!live)}
          aria-pressed={live}
          aria-label={
            live
              ? "Live: refreshing every 5 seconds. Click to pause"
              : "Paused. Click to refresh every 5 seconds"
          }
          title={live ? "Stop refreshing" : "Refresh every 5 seconds"}
        >
          {live ? (
            <>
              <span className="relative flex size-2">
                <span className="absolute inline-flex size-full animate-ping rounded-full bg-success opacity-60" />
                <span className="relative inline-flex size-2 rounded-full bg-success" />
              </span>
              Live
              <Pause className="text-muted-foreground" />
            </>
          ) : (
            <>
              <Play />
              Paused
            </>
          )}
        </Button>
      }
    >
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <Choice
          label="Key"
          className="w-52"
          value={key || "all"}
          onChange={(v) => setParam("key", v === "all" ? "" : v, "")}
          options={[
            ["all", "All keys"],
            ...(gatewayKeys ?? []).map((k): [string, string] => [k.id, k.name]),
          ]}
        />
        <Choice
          label="Show"
          className="w-44"
          value={outcome}
          onChange={(v) => setParam("show", v, "all")}
          options={[
            ["all", "All requests"],
            ["errors", "Errors only"],
            ["ok", "Successful only"],
            ["bodies", "With stored body"],
          ]}
        />
        {filtered && (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => setParams({}, { replace: true })}
          >
            Clear filters
          </Button>
        )}
        {rows && rows.length > 0 && (
          <Text variant="meta" className="ml-auto">
            {rows.length === list.data?.length
              ? `Latest ${num(rows.length)}`
              : `${num(rows.length)} of the latest ${num(list.data?.length)}`}
          </Text>
        )}
      </div>
      <TableCard
        rows={rows}
        rowKey={(r) => r.id}
        isLoading={list.isLoading}
        error={list.error}
        onRetry={() => void list.refetch()}
        onRowClick={(r) => setOpenId(r.id)}
        empty={
          key !== "" && list.data?.length === 0
            ? {
                icon: List,
                title: `No requests from ${names.get(key) ?? key} yet`,
                description:
                  "They appear here as soon as an app uses this key.",
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setParams({}, { replace: true })}
                  >
                    Show all keys
                  </Button>
                ),
              }
            : filtered
              ? {
                  icon: SearchX,
                  title: "No requests match",
                  description: "None of the newest requests fit these filters.",
                  action: (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => setParams({}, { replace: true })}
                    >
                      Clear filters
                    </Button>
                  ),
                }
              : {
                  icon: List,
                  title: "No requests yet",
                  description: "They appear here as soon as an app uses a key.",
                }
        }
        columns={[
          {
            header: "Time",
            cell: (r) => (
              <span title={formatDateTime(r.ts)}>{shortTime(r.ts)}</span>
            ),
            className: "whitespace-nowrap tabular-nums text-muted-foreground",
          },
          {
            header: "Model",
            cell: (r) => (
              <div className="min-w-0 max-w-[16rem]">
                <p className="flex items-center gap-1.5 truncate font-medium">
                  <span className="truncate">{r.route || r.path}</span>
                  {r.has_body && (
                    <FileText
                      className="size-3.5 shrink-0 text-muted-foreground"
                      aria-label="body stored"
                    />
                  )}
                </p>
                <Text variant="meta" className="block truncate normal-case">
                  {keyLabel(r.key_id, names)}
                  {r.provider && ` · ${r.provider}`}
                </Text>
              </div>
            ),
          },
          {
            header: "Status",
            cell: (r) => (
              <div className="min-w-0 max-w-[18rem]">
                <RequestStatus r={r} />
                {r.error_message && (
                  <p
                    className="mt-1 truncate text-xs text-muted-foreground"
                    title={r.error_message}
                  >
                    {r.error_message}
                  </p>
                )}
              </div>
            ),
          },
          {
            header: "Latency",
            cell: (r) => (
              <div
                title={
                  r.ttft_ms != null
                    ? `first token after ${ms(r.ttft_ms)}`
                    : undefined
                }
              >
                {ms(r.total_ms)}
                {r.attempts > 1 && (
                  <p className="text-xs text-warning">{r.attempts} tries</p>
                )}
              </div>
            ),
            className: cn(right, "whitespace-nowrap"),
          },
          {
            header: "Tokens",
            cell: (r) => (
              <span
                title={`${num(r.input_tokens)} in, ${num(r.output_tokens)} out${r.usage_estimated ? " (estimated)" : ""}`}
              >
                {compact(r.input_tokens)}{" "}
                <span className="text-muted-foreground">→</span>{" "}
                {compact(r.output_tokens)}
              </span>
            ),
            className: cn(right, "whitespace-nowrap"),
          },
          {
            header: "Cost",
            cell: (r) =>
              r.price_source === "none" ? (
                <span className="text-muted-foreground" title={priceNote.none}>
                  no price
                </span>
              ) : (
                <span title={priceNote[r.price_source]}>{usd(r.cost_usd)}</span>
              ),
            className: right,
          },
        ]}
      />
      <RequestDetail
        row={open}
        gatewayKeys={gatewayKeys}
        onClose={() => setOpenId(null)}
        onStep={step}
      />
    </PageLayout>
  );
}
