import { useState } from "react";
import { List } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@groot/ui/dialog";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { describeError } from "@groot/shell/lib/feedback";
import { TableCard } from "@/components/TableCard";
import { useKeys, useRequestBody, useRequests } from "@/lib/api";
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

/** JSON is shown indented; anything else (a stream's events) as it was. */
function pretty(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

function BodyBlock({ label, text, truncated }: { label: string; text: string; truncated: boolean }) {
  return (
    <section className="min-w-0 space-y-1">
      <Text variant="meta" className="block">
        {label}
        {truncated && " (cut at 256 KB)"}
      </Text>
      <pre className="max-h-[50vh] overflow-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap break-all">
        {text ? pretty(text) : "(empty)"}
      </pre>
    </section>
  );
}

/** The stored request and response of one request (ADR-0028). */
function BodyDialog({ id, onClose }: { id: string | null; onClose: () => void }) {
  const body = useRequestBody(id);
  return (
    <Dialog open={id !== null} onOpenChange={(o) => !o && onClose()}>
      <DialogContent size="xl">
        <DialogHeader>
          <DialogTitle>Request and response</DialogTitle>
          <DialogDescription className="font-mono">{id}</DialogDescription>
        </DialogHeader>
        {body.isLoading ? (
          <SkeletonList rows={3} />
        ) : body.error ? (
          <Text className="text-destructive">{describeError(body.error, "Could not load the bodies.")}</Text>
        ) : (
          body.data && (
            <div className="min-w-0 space-y-4">
              <BodyBlock label="Request (as the client sent it)" text={body.data.request} truncated={body.data.request_truncated} />
              <BodyBlock label="Response (as the client received it)" text={body.data.response} truncated={body.data.response_truncated} />
            </div>
          )
        )}
      </DialogContent>
    </Dialog>
  );
}

export function Requests() {
  const list = useRequests(200);
  const [open, setOpen] = useState<string | null>(null);
  const { data: gatewayKeys } = useKeys();
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));
  const right = "text-right tabular-nums";

  return (
    <PageLayout
      title="Requests"
      description="The newest 200 requests. Refreshes every 5 seconds. Prompts and responses are stored only for keys set to store bodies."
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
          {
            header: "",
            className: "text-right",
            cell: (r) =>
              r.has_body && (
                <Button variant="ghost" size="sm" onClick={() => setOpen(r.id)}>
                  Body
                </Button>
              ),
          },
        ]}
      />
      <BodyDialog id={open} onClose={() => setOpen(null)} />
    </PageLayout>
  );
}
