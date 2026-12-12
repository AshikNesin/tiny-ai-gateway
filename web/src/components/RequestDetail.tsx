import { useEffect, useState, type ReactNode } from "react";
import {
  Bot,
  ChevronDown,
  ChevronUp,
  FileX,
  Info,
  Settings2,
  TriangleAlert,
  User,
  Wrench,
} from "lucide-react";
import { Link } from "react-router-dom";
import { Button } from "@groot/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { StatusBadge } from "@groot/ui/status-badge";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@groot/ui/tabs";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { describeError } from "@groot/shell/lib/feedback";
import { CopyButton } from "@/components/copy";
import { useConfig, useRequestBody } from "@/lib/api";
import {
  prettyBody,
  requestTurns,
  responseTurns,
  type Turn,
} from "@/lib/conversation";
import {
  formatDateTime,
  keyLabel,
  ms,
  num,
  priceNote,
  usd,
} from "@/lib/format";
import type { GatewayKey, RequestRow } from "@/lib/types";
import { useLogBodies } from "@/lib/useLogBodies";

/** How a request ended, as a status badge. */
export function RequestStatus({ r }: { r: RequestRow }) {
  if (r.client_cancelled)
    return <StatusBadge status="cancelled" label={`${r.status} cancelled`} />;
  if (r.stream_truncated)
    return <StatusBadge status="warning" label={`${r.status} cut short`} />;
  if (r.status >= 400)
    return <StatusBadge status="failed" label={String(r.status)} />;
  return <StatusBadge status="success" label={String(r.status)} />;
}

/**
 * Everything about one request: what happened, and, for a key that stores
 * bodies (ADR-0028), what was said. `onStep` moves to the next newer (-1) or
 * older (+1) request in the list; j and k do the same.
 */
export function RequestDetail({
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
  // Keep showing the last row while the dialog animates closed.
  const [shown, setShown] = useState(row);
  useEffect(() => {
    if (row) setShown(row);
  }, [row]);

  useEffect(() => {
    if (!row) return;
    const onKey = (e: KeyboardEvent) => {
      const typing =
        e.target instanceof Element &&
        e.target.closest("input, textarea, [contenteditable]");
      if (e.metaKey || e.ctrlKey || e.altKey || typing) return;
      if (e.key === "j") onStep(1);
      if (e.key === "k") onStep(-1);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [row, onStep]);

  const r = shown;
  const names = new Map(gatewayKeys?.map((k) => [k.id, k.name]));
  return (
    <Dialog open={row !== null} onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        size="xl"
        className="h-[min(46rem,calc(100dvh-2rem))] overflow-hidden"
      >
        {r && (
          <>
            <DialogHeader className="pr-28">
              <div className="flex min-w-0 items-center gap-2.5">
                <RequestStatus r={r} />
                <DialogTitle className="truncate">
                  {r.route || r.path}
                </DialogTitle>
              </div>
              <DialogDescription>
                {formatDateTime(r.ts)} · {keyLabel(r.key_id, names)}
              </DialogDescription>
            </DialogHeader>
            <div className="absolute top-4 right-14 flex gap-1">
              <Button
                variant="ghost"
                size="icon-sm"
                title="Newer request (k)"
                aria-label="Newer request"
                onClick={() => onStep(-1)}
              >
                <ChevronUp />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                title="Older request (j)"
                aria-label="Older request"
                onClick={() => onStep(1)}
              >
                <ChevronDown />
              </Button>
            </div>
            <div className="-mx-6 min-h-0 flex-1 space-y-5 overflow-y-auto px-6 pb-1">
              <Facts r={r} />
              {r.error_message && (
                <div className="flex gap-2.5 rounded-xl bg-destructive/10 p-3 text-sm">
                  <TriangleAlert className="mt-0.5 size-4 shrink-0 text-destructive" />
                  <div className="min-w-0">
                    <p className="font-medium">{r.error_type}</p>
                    <p className="break-words text-muted-foreground">
                      {r.error_message}
                    </p>
                  </div>
                </div>
              )}
              <Bodies r={r} gatewayKeys={gatewayKeys} />
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}

function Stat({
  label,
  value,
  sub,
}: {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
}) {
  return (
    <div className="min-w-0 rounded-xl bg-muted/50 px-3 py-2.5">
      <Text variant="meta" className="block">
        {label}
      </Text>
      <p className="mt-0.5 truncate font-semibold tabular-nums">{value}</p>
      {sub && (
        <p
          className="truncate text-xs text-muted-foreground"
          title={typeof sub === "string" ? sub : undefined}
        >
          {sub}
        </p>
      )}
    </div>
  );
}

function Facts({ r }: { r: RequestRow }) {
  const tokenSub = [
    r.cached_tokens > 0 && `${num(r.cached_tokens)} cached`,
    r.reasoning_tokens > 0 && `${num(r.reasoning_tokens)} reasoning`,
    r.usage_estimated && "estimated",
  ]
    .filter(Boolean)
    .join(" · ");
  const upstream =
    r.upstream_model && r.upstream_model !== r.route ? r.upstream_model : "";
  return (
    <div className="space-y-3">
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
        <Stat
          label="First token"
          value={r.stream && r.ttft_ms ? ms(r.ttft_ms) : "–"}
          sub={r.stream ? "streamed" : "not streamed"}
        />
        <Stat
          label="Total"
          value={ms(r.total_ms)}
          sub={
            r.attempts > 1
              ? `${r.attempts} tries`
              : r.attempts === 1
                ? "1 try"
                : "not sent"
          }
        />
        <Stat
          label="Tokens in → out"
          value={`${num(r.input_tokens)} → ${num(r.output_tokens)}`}
          sub={tokenSub || undefined}
        />
        <Stat
          label="Cost"
          value={r.price_source === "none" ? "no price" : usd(r.cost_usd)}
          sub={priceNote[r.price_source]}
        />
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        <dt className="text-muted-foreground">Provider</dt>
        <dd className="min-w-0 truncate">
          {r.provider || "–"}
          {upstream && (
            <span className="text-muted-foreground"> · {upstream}</span>
          )}
        </dd>
        <dt className="text-muted-foreground">Endpoint</dt>
        <dd className="min-w-0 truncate font-mono text-xs leading-5">
          {r.mode} {r.path}
        </dd>
        <dt className="text-muted-foreground">Request id</dt>
        <dd className="flex min-w-0 items-center gap-1 font-mono text-xs">
          <span className="truncate">{r.id}</span>
          <CopyButton
            text={r.id}
            label="Copy request id"
            what="Request id"
            className="-my-1.5"
          />
        </dd>
      </dl>
    </div>
  );
}

/** The stored request and response, or why there are none. */
function Bodies({
  r,
  gatewayKeys,
}: {
  r: RequestRow;
  gatewayKeys: GatewayKey[] | undefined;
}) {
  const body = useRequestBody(r.has_body ? r.id : null);
  const { data: cfg } = useConfig();
  const key = gatewayKeys?.find((k) => k.id === r.key_id);
  const toggle = useLogBodies(
    (id) => gatewayKeys?.find((k) => k.id === id)?.name ?? id,
  );

  if (!r.has_body) {
    const days = cfg?.settings.defaults.body_retention_days ?? 7;
    return (
      <div className="flex flex-col items-center gap-2 rounded-xl border border-dashed px-4 py-6 text-center">
        <FileX className="size-5 text-muted-foreground" />
        {key && !key.log_bodies ? (
          <>
            <p className="font-medium">Prompt and response not stored</p>
            <Text variant="meta" className="max-w-md">
              Key {key.name} does not store bodies. Turn it on to keep what is
              sent and received from now on.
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
        ) : (
          <>
            <p className="font-medium">No body for this request</p>
            <Text variant="meta" className="max-w-md">
              {key
                ? `It was made before ${key.name} stored bodies, or it is older than ${days} days and was pruned.`
                : "Bodies are stored only for keys set to store them."}
            </Text>
          </>
        )}
      </div>
    );
  }
  if (body.isLoading) return <SkeletonList rows={3} />;
  if (body.error || !body.data)
    return (
      <Text className="text-destructive">
        {describeError(body.error, "Could not load the bodies.")}
      </Text>
    );

  const b = body.data;
  // A prompt cut at the size limit is no longer valid JSON, so its messages
  // cannot be read; say so in its place rather than leave the reply alone.
  const asked =
    requestTurns(b.request) ??
    (b.request_truncated
      ? [
          {
            role: "note",
            text: "The prompt was larger than 256 KB and was cut, so it cannot be shown as messages. The Request tab has its first 256 KB.",
          },
        ]
      : null);
  const answered = responseTurns(b.response);
  const turns =
    asked || answered ? [...(asked ?? []), ...(answered ?? [])] : null;
  return (
    <Tabs defaultValue={turns ? "conversation" : "request"} className="gap-3">
      <div className="flex items-center justify-between gap-2">
        <TabsList>
          {turns && (
            <TabsTrigger value="conversation">Conversation</TabsTrigger>
          )}
          <TabsTrigger value="request">Request</TabsTrigger>
          <TabsTrigger value="response">Response</TabsTrigger>
        </TabsList>
        <Link
          to="/settings/limits"
          className="text-xs text-muted-foreground hover:text-foreground"
        >
          <Settings2 className="mr-1 inline size-3.5" />
          Kept {cfg?.settings.defaults.body_retention_days ?? 7} days
        </Link>
      </div>
      {turns && (
        <TabsContent value="conversation" className="space-y-2">
          {b.response_truncated && (
            <Text variant="meta" className="block">
              The reply was cut at 256 KB, so its end is missing.
            </Text>
          )}
          {turns.map((t, i) => (
            <TurnBlock key={i} turn={t} />
          ))}
        </TabsContent>
      )}
      <TabsContent value="request">
        <Raw text={b.request} truncated={b.request_truncated} what="Request" />
      </TabsContent>
      <TabsContent value="response">
        <Raw
          text={b.response}
          truncated={b.response_truncated}
          what="Response"
        />
      </TabsContent>
    </Tabs>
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
        turn.role === "note" &&
          "border border-dashed bg-transparent text-muted-foreground",
      )}
    >
      <div className="mb-1.5 flex items-center gap-1.5">
        <Icon className="size-3.5 text-muted-foreground" />
        <Text variant="meta">
          {turn.tool ? (mine ? "tool call" : "tool result") : turn.role}
        </Text>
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
          <div className="pointer-events-none absolute inset-x-0 bottom-0 h-16 bg-gradient-to-t from-popover to-transparent" />
        )}
      </div>
      {long && (
        <Button
          variant="link"
          size="sm"
          className="mt-1 h-auto px-0"
          onClick={() => setOpen(!open)}
        >
          {open ? "Show less" : "Show all"}
        </Button>
      )}
    </div>
  );
}

/** A body as stored, indented when it is JSON, with a copy button. */
function Raw({
  text,
  truncated,
  what,
}: {
  text: string;
  truncated: boolean;
  what: string;
}) {
  return (
    <div className="relative">
      <CopyButton
        text={text}
        label={`Copy ${what.toLowerCase()}`}
        what={what}
        className="absolute top-2 right-2 bg-muted"
      />
      <pre className="max-h-[60vh] overflow-auto rounded-xl bg-muted/60 p-3 pr-12 font-mono text-xs break-all whitespace-pre-wrap">
        {text ? prettyBody(text) : "(empty)"}
      </pre>
      {truncated && (
        <Text variant="meta" className="mt-1.5 block">
          Cut at 256 KB: the rest was not stored.
        </Text>
      )}
    </div>
  );
}
