import { List } from "lucide-react";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { TableCard } from "@/components/TableCard";
import { useKeys, useRequests } from "@/lib/api";
import { formatDateTime, keyLabel, num, shortTime, usd } from "@/lib/format";
import type { RequestRow } from "@/lib/types";

function ErrorCell({ r }: { r: RequestRow }) {
  if (!r.error_type) return r.client_cancelled ? <Text variant="meta">client went away</Text> : null;
  const m = r.error_message || r.error_type;
  return (
    <span className="block max-w-[28rem] truncate text-destructive" title={`${r.error_type}: ${m}`}>
      {m}
    </span>
  );
}

/** Where a cost came from (ADR-0027); shown on hover. */
const priceNote: Record<string, string> = {
  config: "Price from the model's configuration",
  provider: "Cost reported by the provider",
  "models.dev": "List price from models.dev",
  none: "No price known, so recorded as $0. Add one on the Models page.",
};

function CostCell({ r }: { r: RequestRow }) {
  const note = priceNote[r.price_source];
  if (r.price_source === "none")
    return (
      <span className="text-muted-foreground" title={note}>
        no price
      </span>
    );
  return <span title={note}>{usd(r.cost_usd)}</span>;
}

export function Requests() {
  const list = useRequests(200);
  const { data: gatewayKeys } = useKeys();
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));
  const right = "text-right tabular-nums";

  return (
    <PageLayout
      title="Requests"
      description="The newest 200 requests. Refreshes every 5 seconds. Prompts and responses are never stored."
      maxWidth="full"
    >
      <TableCard
        rows={list.data}
        rowKey={(r) => r.id}
        isLoading={list.isLoading}
        error={list.error}
        onRetry={() => void list.refetch()}
        empty={{
          icon: List,
          title: "No requests yet",
          description: "They appear here as soon as an app uses a key.",
        }}
        columns={[
          {
            header: "Time",
            cell: (r) => <span title={formatDateTime(r.ts)}>{shortTime(r.ts)}</span>,
            className: "whitespace-nowrap tabular-nums",
          },
          { header: "Key", cell: (r) => keyLabel(r.key_id, names), className: "whitespace-nowrap" },
          { header: "Model", cell: (r) => r.route, className: "font-medium" },
          { header: "Provider", cell: (r) => r.provider },
          {
            header: "Status",
            cell: (r) => <span className={r.status >= 400 ? "text-destructive" : ""}>{r.status}</span>,
            className: "tabular-nums",
          },
          { header: "Tries", cell: (r) => r.attempts, className: right },
          { header: "TTFT ms", cell: (r) => r.ttft_ms ?? "", className: right },
          { header: "Total ms", cell: (r) => num(r.total_ms), className: right },
          { header: "In", cell: (r) => num(r.input_tokens), className: right },
          { header: "Out", cell: (r) => num(r.output_tokens), className: right },
          { header: "Cost", cell: (r) => <CostCell r={r} />, className: right },
          { header: "Error", cell: (r) => <ErrorCell r={r} /> },
        ]}
      />
    </PageLayout>
  );
}
