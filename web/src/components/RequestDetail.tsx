import { useEffect, useMemo, useState, type ReactNode } from "react";
import {
  Bot,
  Check,
  ChevronDown,
  ChevronUp,
  FileX,
  Info,
  Link2,
  Maximize2,
  Minimize2,
  Minus,
  Settings2,
  TriangleAlert,
  User,
  Wrench,
  X,
} from "lucide-react";
import { Link } from "react-router-dom";
import { toast } from "sonner";
import { Button } from "@groot/ui/button";
import { Dialog as DialogPrimitive } from "radix-ui";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { describeError } from "@groot/shell/lib/feedback";
import { CopyButton, writeClipboard } from "@/components/copy";
import { JsonPane } from "@/components/JsonView";
import { useConfig, useRequestBody } from "@/lib/api";
import { bodyValue, requestTurns, responseTurns, type Turn } from "@/lib/conversation";
import { formatDateTime, keyLabel, msNum, num, priceNote, usd } from "@/lib/format";
import type { GatewayKey, RequestRow } from "@/lib/types";
import { useLogBodies } from "@/lib/useLogBodies";

/** How a request ended: ok, error, cut short (a stream that stopped) or cancelled by the app. */
export function outcome(r: RequestRow): "ok" | "error" | "cut" | "cancelled" {
  if (r.client_cancelled) return "cancelled";
  if (r.stream_truncated) return "cut";
  if (r.status >= 400) return "error";
  return "ok";
}

const outcomeText = { ok: "Success", error: "Error", cut: "Cut short", cancelled: "Cancelled by the app" };

/** A filled round icon for a request's outcome, for dense tables. */
export function StatusDot({ r, className }: { r: RequestRow; className?: string }) {
  const o = outcome(r);
  const Icon = { ok: Check, error: X, cut: TriangleAlert, cancelled: Minus }[o];
  const label = `${outcomeText[o]} · HTTP ${r.status}`;
  return (
    <span
      role="img"
      aria-label={label}
      title={label}
      className={cn(
        "inline-grid size-4 shrink-0 place-items-center rounded-full text-white",
        { ok: "bg-success", error: "bg-destructive", cut: "bg-warning", cancelled: "bg-muted-foreground" }[o],
        className,
      )}
    >
      <Icon className="size-2.5" strokeWidth={3.5} />
    </span>
  );
}

/** "HTTP 200" as a pill, coloured by outcome. */
export function HttpPill({ r }: { r: RequestRow }) {
  const o = outcome(r);
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium ring-1",
        {
          ok: "text-success ring-success/40",
          error: "text-destructive ring-destructive/40",
          cut: "text-warning ring-warning/50",
          cancelled: "text-muted-foreground ring-border",
        }[o],
      )}
    >
      <span className="size-1.5 rounded-full bg-current" />
      HTTP {r.status}
      {o === "cut" && " · cut short"}
      {o === "cancelled" && " · cancelled"}
    </span>
  );
}

/** A number with its unit in grey: "1,042 ms", "466 in". */
export function Unit({ v, unit }: { v: ReactNode; unit: string }) {
  return (
    <span className="tabular-nums">
      {v} <span className="text-muted-foreground">{unit}</span>
    </span>
  );
}

/** A request's address, for the Share button. */
export const requestLink = (id: string) => `${window.location.origin}/backstage/requests?id=${encodeURIComponent(id)}`;

type View = "details" | "conversation" | "raw";

/**
 * Everything about one request, shown in the slide-over: the numbers, the
 * stored request and response as JSON trees (for keys that store bodies,
 * ADR-0028), the conversation, and the raw record. Request and response sit
 * side by side when the panel is wide enough (a container query), and one
 * above the other when it is not.
 */
export function RequestPanel({ r, gatewayKeys }: { r: RequestRow; gatewayKeys: GatewayKey[] | undefined }) {
  const [view, setView] = useState<View>("details");
  const body = useRequestBody(r.has_body ? r.id : null);
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));
  const b = body.data;
  const turns = useMemo(() => {
    if (!b) return null;
    const asked =
      requestTurns(b.request) ??
      (b.request_truncated
        ? [{ role: "note", text: "This prompt was stored cut short (before the gateway kept whole prompts), so it cannot be shown as messages. Details has the part that was kept." }]
        : null);
    const answered = responseTurns(b.response);
    return asked || answered ? [...(asked ?? []), ...(answered ?? [])] : null;
  }, [b]);
  const reqValue = useMemo(() => (b ? bodyValue(b.request) : null), [b]);
  const resValue = useMemo(() => (b ? bodyValue(b.response) : null), [b]);
  const record = useMemo(
    () => (b ? { ...r, request_body: reqValue ?? b.request, response_body: resValue ?? b.response } : r),
    [r, b, reqValue, resValue],
  );

  const views: [View, string][] = [
    ["details", "Details"],
    ...(turns ? [["conversation", "Conversation"] as [View, string]] : []),
    ["raw", "Raw JSON"],
  ];
  const paneHeight = "h-[min(36rem,70dvh)]";

  return (
    <div className="@container flex min-w-0 flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
        <Metrics r={r} />
        <div className="flex items-center gap-1.5">
          <div role="tablist" aria-label="View" className="flex rounded-lg bg-muted p-0.5">
            {views.map(([v, label]) => (
              <button
                key={v}
                role="tab"
                type="button"
                aria-selected={view === v}
                onClick={() => setView(v)}
                className={cn(
                  "rounded-md px-2.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground",
                  view === v && "bg-background text-foreground shadow-sm ring-1 ring-border/60",
                )}
              >
                {label}
              </button>
            ))}
          </div>
        </div>
      </div>

      {r.error_message && (
        <div className="flex gap-2.5 rounded-xl bg-destructive/10 p-3 text-sm">
          <TriangleAlert className="mt-0.5 size-4 shrink-0 text-destructive" />
          <div className="min-w-0">
            <p className="font-medium">{r.error_type || "Error"}</p>
            <p className="break-words text-muted-foreground">{r.error_message}</p>
          </div>
        </div>
      )}

      {view === "raw" ? (
        <JsonPane
          title="Log record"
          value={record}
          text=""
          placeholder="Search properties…"
          className={paneHeight}
        />
      ) : !r.has_body ? (
        <NoBody r={r} gatewayKeys={gatewayKeys} />
      ) : body.isLoading ? (
        <SkeletonList rows={3} />
      ) : body.error || !b ? (
        <Text className="text-destructive">{describeError(body.error, "Could not load the bodies.")}</Text>
      ) : view === "conversation" && turns ? (
        <div className={cn("space-y-2 overflow-y-auto rounded-xl", paneHeight)}>
          {b.response_truncated && (
            <Text variant="meta" className="block">
              The reply was cut short when stored, so its end is missing.
            </Text>
          )}
          {turns.map((t, i) => (
            <TurnBlock key={i} turn={t} />
          ))}
        </div>
      ) : (
        <div className="grid gap-4 @4xl:grid-cols-2">
          <JsonPane
            title="Request"
            value={reqValue}
            text={b.request}
            className={paneHeight}
            note={b.request_truncated && "Cut short: stored before the gateway kept whole prompts."}
          />
          <JsonPane
            title={
              <>
                Response <span className="mx-1">•</span>
                <span className="font-medium text-foreground">HTTP {r.status}</span>
              </>
            }
            value={resValue}
            text={b.response}
            className={paneHeight}
            note={b.response_truncated && "Cut short when stored: the rest was not kept."}
          />
        </div>
      )}

      <Meta r={r} keyName={keyLabel(r.key_id, names)} />
    </div>
  );
}

function Metric({ label, children, title }: { label: string; children: ReactNode; title?: string }) {
  return (
    <div className="min-w-0" title={title}>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="mt-0.5 font-medium tabular-nums">{children}</dd>
    </div>
  );
}

function Metrics({ r }: { r: RequestRow }) {
  return (
    <dl className="flex flex-wrap gap-x-8 gap-y-2">
      <Metric label="Cost" title={priceNote[r.price_source]}>
        {r.price_source === "plan" ? (
          <span className="text-muted-foreground" title={priceNote.plan}>plan</span>
        ) : r.price_source === "none" || (!r.cost_usd && !r.price_source) ? (
          <span className="text-muted-foreground" title="No price known">–</span>
        ) : (
          usd(r.cost_usd)
        )}
      </Metric>
      <Metric label="Duration">
        <Unit v={msNum(r.total_ms)} unit="ms" />
      </Metric>
      {r.stream && r.ttft_ms != null && (
        <Metric label="First token">
          <Unit v={msNum(r.ttft_ms)} unit="ms" />
        </Metric>
      )}
      <Metric label="Total input" title={r.usage_estimated ? "estimated from bytes" : undefined}>
        {num(r.input_tokens)}
        {r.usage_estimated && <span className="text-muted-foreground">*</span>}
      </Metric>
      <Metric label="Total output">{num(r.output_tokens)}</Metric>
      {r.reasoning_tokens > 0 && <Metric label="Output reasoning">{num(r.reasoning_tokens)}</Metric>}
      {r.cached_tokens > 0 && <Metric label="Cached input">{num(r.cached_tokens)}</Metric>}
      {r.cache_write_tokens > 0 && <Metric label="Cache write">{num(r.cache_write_tokens)}</Metric>}
      {r.attempts > 1 && (
        <Metric label="Attempts" title="Each attempt is one call to a provider; the request log keeps only the last one's details.">
          <span className="text-warning">{r.attempts}</span>{" "}
          <span className="font-normal text-muted-foreground">(retried after provider errors)</span>
        </Metric>
      )}
    </dl>
  );
}

function Meta({ r, keyName }: { r: RequestRow; keyName: string }) {
  const upstream = r.upstream_model && r.upstream_model !== r.route ? r.upstream_model : "";
  const items: [string, ReactNode, string?][] = [
    ["Endpoint", r.path, "font-mono text-xs leading-5"],
    ["Response", r.stream ? "Streaming" : "Not streamed"],
    ["Provider", r.provider || "–"],
    ...(upstream ? [["Upstream model", upstream] as [string, ReactNode]] : []),
    ["Key", keyName],
    ...(r.client ? [["Machine", r.client] as [string, ReactNode]] : []),
    ...(r.app ? [["App", r.app] as [string, ReactNode]] : []),
    ["Mode", r.mode],
  ];
  return (
    <dl className="flex flex-wrap gap-x-8 gap-y-3 border-t pt-3">
      {items.map(([label, value, cls]) => (
        <div key={label} className="min-w-0">
          <dt className="text-xs text-muted-foreground">{label}</dt>
          <dd className={cn("mt-0.5 truncate", cls)}>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Why a request has no stored body, and the switch to store them from now on. */
function NoBody({ r, gatewayKeys }: { r: RequestRow; gatewayKeys: GatewayKey[] | undefined }) {
  const { data: cfg } = useConfig();
  const key = gatewayKeys?.find((k) => k.id === r.key_id);
  const toggle = useLogBodies((id) => gatewayKeys?.find((k) => k.id === id)?.name ?? id);
  const days = cfg?.settings.defaults.body_retention_days ?? 7;
  return (
    <div className="flex flex-col items-center gap-2 rounded-xl border border-dashed px-4 py-8 text-center">
      <FileX className="size-5 text-muted-foreground" />
      {key && !key.log_bodies ? (
        <>
          <p className="font-medium">Prompt and response not stored</p>
          <Text variant="meta" className="max-w-md">
            Key {key.name} does not store bodies. Turn it on to keep what is sent and received from now on, for{" "}
            <Link to="/settings/limits" className="underline underline-offset-2">
              {days} days
            </Link>
            .
          </Text>
          <Button
            size="sm"
            variant="outline"
            className="mt-1"
            disabled={toggle.isPending}
            onClick={() => void toggle.run({ id: key.id, on: true })}
          >
            Store bodies for {key.name}
          </Button>
        </>
      ) : r.key_id === "tailnet" && !cfg?.settings.tailnet?.log_bodies ? (
        <>
          <p className="font-medium">Prompt and response not stored</p>
          <Text variant="meta" className="max-w-md">
            Keyless tailnet calls do not store bodies. Turn on{" "}
            <Link to="/settings/tailnet" className="underline underline-offset-2">
              Store prompts and responses
            </Link>{" "}
            in Settings &gt; Tailnet to keep them from now on.
          </Text>
        </>
      ) : (
        <>
          <p className="font-medium">No body for this request</p>
          <Text variant="meta" className="max-w-md">
            {key
              ? `It was made before ${key.name} stored bodies, or it is older than ${days} days and was pruned.`
              : r.key_id === "tailnet"
                ? `It was made before keyless calls stored bodies, or it is older than ${days} days and was pruned.`
                : "Bodies are stored only for keys set to store them."}
          </Text>
        </>
      )}
    </div>
  );
}

/**
 * One request in a panel that slides in from the right, over the list.
 * It is not modal: the list stays usable, and clicking another row shows
 * that request here. `onStep` moves to the next newer (-1) or older (+1)
 * request; k and j do the same. Expand widens the panel to the whole window.
 */
export function RequestSheet({
  row,
  gatewayKeys,
  onClose,
  onStep,
}: {
  row: RequestRow | null;
  gatewayKeys: GatewayKey[] | undefined;
  onClose: () => void;
  onStep: (delta: -1 | 1) => void;
}) {
  // Keep showing the last row while the panel slides out.
  const [shown, setShown] = useState(row);
  useEffect(() => {
    if (row) setShown(row);
  }, [row]);
  const [wide, setWide] = useState(false);

  useEffect(() => {
    if (!row) return;
    const onKey = (e: KeyboardEvent) => {
      const typing = e.target instanceof Element && e.target.closest("input, textarea, [contenteditable]");
      if (e.metaKey || e.ctrlKey || e.altKey || typing) return;
      if (e.key === "j") onStep(1);
      if (e.key === "k") onStep(-1);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [row, onStep]);

  const r = shown;
  return (
    <DialogPrimitive.Root open={row !== null} onOpenChange={(o) => !o && onClose()} modal={false}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Content
          aria-describedby={undefined}
          // A click on the list (another row, the search) is not a reason to close.
          onInteractOutside={(e) => e.preventDefault()}
          onOpenAutoFocus={(e) => e.preventDefault()}
          className={cn(
            "fixed inset-y-0 right-0 z-50 flex w-full flex-col border-l bg-background shadow-2xl shadow-black/20 outline-none",
            "transition-[max-width] duration-200 ease-out",
            "data-[state=open]:animate-in data-[state=open]:slide-in-from-right data-[state=open]:duration-300",
            "data-[state=closed]:animate-out data-[state=closed]:slide-out-to-right data-[state=closed]:duration-200",
            wide ? "max-w-[calc(100vw-1rem)]" : "max-w-[min(56rem,calc(100vw-1rem))]",
          )}
        >
          {r && (
            <>
              <header className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b px-5 py-3.5">
                <span className={cn("h-6 w-1 rounded-full", outcome(r) === "ok" ? "bg-success" : "bg-destructive")} />
                {/* The name the client sent, as in the list; the provider's name for it beside. */}
                <DialogPrimitive.Title className="min-w-0 truncate text-base font-semibold">
                  {r.route || r.upstream_model || r.path}
                </DialogPrimitive.Title>
                {r.upstream_model && r.route && r.upstream_model !== r.route && (
                  <span className="min-w-0 truncate font-mono text-xs text-muted-foreground" title="Upstream model">
                    → {r.upstream_model}
                  </span>
                )}
                <HttpPill r={r} />
                <div className="ml-auto flex items-center gap-1">
                  <Button variant="ghost" size="icon-sm" title="Newer request (k)" aria-label="Newer request" onClick={() => onStep(-1)}>
                    <ChevronUp />
                  </Button>
                  <Button variant="ghost" size="icon-sm" title="Older request (j)" aria-label="Older request" onClick={() => onStep(1)}>
                    <ChevronDown />
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    title={wide ? "Narrow" : "Expand"}
                    aria-label={wide ? "Narrow" : "Expand"}
                    onClick={() => setWide(!wide)}
                  >
                    {wide ? <Minimize2 /> : <Maximize2 />}
                  </Button>
                  <Button
                    size="sm"
                    className="mx-1"
                    onClick={() => void writeClipboard(requestLink(r.id)).then(() => toast.success("Link copied"))}
                  >
                    <Link2 />
                    Share
                  </Button>
                  <DialogPrimitive.Close asChild>
                    <Button variant="ghost" size="icon-sm" title="Close (Esc)" aria-label="Close">
                      <X />
                    </Button>
                  </DialogPrimitive.Close>
                </div>
                <p className="flex w-full items-center gap-1.5 pl-4 font-mono text-xs text-muted-foreground">
                  <span className="font-sans">{formatDateTime(r.ts)} · Log ID:</span>
                  <span className="truncate text-foreground">{r.id}</span>
                  <CopyButton text={r.id} label="Copy log id" what="Log id" className="-my-1.5" />
                </p>
              </header>
              <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
                {/* key: a new request starts on Details with empty filters. */}
                <RequestPanel key={r.id} r={r} gatewayKeys={gatewayKeys} />
              </div>
            </>
          )}
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

const roleIcon: Record<string, typeof User> = {
  user: User,
  assistant: Bot,
  model: Bot,
  system: Settings2,
  tool: Wrench,
  note: Info,
};
const LONG = 1200; // characters shown before "Show all"

/** One message. Long ones (system prompts, pasted files) start folded. */
function TurnBlock({ turn }: { turn: Turn }) {
  const [open, setOpen] = useState(false);
  const long = turn.text.length > LONG;
  const Icon = turn.tool ? Wrench : (roleIcon[turn.role] ?? TriangleAlert);
  const mine = turn.role === "assistant" || turn.role === "model";
  return (
    <div
      className={cn(
        "rounded-xl px-3.5 py-3",
        mine ? "bg-primary/5 ring-1 ring-primary/10" : "bg-muted/50",
        turn.role === "error" && "bg-destructive/10 ring-0",
        turn.role === "note" && "border border-dashed bg-transparent text-muted-foreground",
      )}
    >
      <div className="mb-1.5 flex items-center gap-1.5">
        <Icon className="size-3.5 text-muted-foreground" />
        <Text variant="meta">{turn.tool ? (mine ? "tool call" : "tool result") : turn.role}</Text>
        {long && (
          <Text variant="meta" className="ml-auto normal-case">
            {num(turn.text.length)} characters
          </Text>
        )}
      </div>
      <div
        className={cn(
          "relative break-words whitespace-pre-wrap",
          turn.tool && "font-mono text-xs",
          long && !open && "max-h-48 overflow-hidden",
        )}
      >
        {turn.text || <span className="text-muted-foreground">(empty)</span>}
        {long && !open && (
          <div className="pointer-events-none absolute inset-x-0 bottom-0 h-16 bg-gradient-to-t from-background to-transparent" />
        )}
      </div>
      {long && (
        <Button variant="link" size="sm" className="mt-1 h-auto px-0" onClick={() => setOpen(!open)}>
          {open ? "Show less" : "Show all"}
        </Button>
      )}
    </div>
  );
}
