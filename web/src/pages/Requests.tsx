import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router-dom";
import {
  CalendarClock,
  ChevronLeft,
  ChevronRight,
  Copy,
  Download,
  FileText,
  HelpCircle,
  List,
  MoreHorizontal,
  Pause,
  Play,
  RotateCcw,
  Search,
  SearchX,
  Tag,
  X,
} from "lucide-react";
import { toast } from "sonner";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
  DropdownMenuTrigger,
} from "@groot/ui/dropdown-menu";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { cn } from "@groot/ui/lib/utils";
import { describeError } from "@groot/shell/lib/feedback";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { writeClipboard } from "@/components/copy";
import { RequestSheet, StatusDot, Unit } from "@/components/RequestDetail";
import { useKeys, useRequests } from "@/lib/api";
import { compact, costText, keyLabel, msNum, num, plural, priceNote, usd, zone } from "@/lib/format";
import { FIELDS, QUICK_QUERIES, addTerm, matches, parse, term } from "@/lib/logQuery";
import type { RequestRow } from "@/lib/types";

const LIMIT = 1000; // the most the server returns in one list

/** Time windows; the value goes to the server as `since`. */
const RANGES: [string, string][] = [
  ["15m", "Last 15 minutes"],
  ["1h", "Last hour"],
  ["6h", "Last 6 hours"],
  ["24h", "Last 24 hours"],
  ["3d", "Last 3 days"],
  ["7d", "Last 7 days"],
  ["30d", "Last 30 days"],
  ["all", "All time"],
];
const DEFAULT_RANGE = "24h";


const pad = (n: number) => String(n).padStart(2, "0");
/** 2026-12-11 03:30:10, in the browser's time zone. */
function stamp(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

/** The value at a percentile of a sorted list. */
const pct = (sorted: number[], p: number) =>
  sorted.length ? sorted[Math.min(sorted.length - 1, Math.floor((p / 100) * sorted.length))] : 0;

export function Requests() {
  const [params, setParams] = useSearchParams();
  const key = params.get("key") ?? "";
  const range = params.get("range") ?? DEFAULT_RANGE;
  // Old links said ?show=errors; the query box says it now.
  const q = params.get("q") ?? ({ errors: "status:error", ok: "status:ok", bodies: "body:true" }[params.get("show") ?? ""] ?? "");
  const linked = params.get("id");
  const setParam = useCallback(
    (name: string, value: string, empty = "") =>
      setParams(
        (p) => {
          p.delete("show");
          if (value === empty) p.delete(name);
          else p.set(name, value);
          return p;
        },
        { replace: true },
      ),
    [setParams],
  );

  const [live, setLive] = useState(true);
  // The request open in the slide-over; a shared link (?id=) opens straight into it.
  const [dialogId, setDialogId] = useState<string | null>(linked);
  // Pause while reading, so rows do not move under the pointer.
  const reading = dialogId !== null;
  const list = useRequests(LIMIT, { key, since: range === "all" ? "" : range }, live && !reading);
  const { data: gatewayKeys } = useKeys();
  const names = useMemo(() => new Map(gatewayKeys?.map((k) => [k.id, k.name])), [gatewayKeys]);

  const terms = useMemo(() => parse(q), [q]);
  const rows = useMemo(() => list.data?.filter((r) => matches(terms, r, names)), [list.data, terms, names]);
  const open = (dialogId && list.data?.find((r) => r.id === dialogId)) || null;
  const step = useCallback(
    (delta: -1 | 1) => {
      if (!rows) return;
      const next = rows[rows.findIndex((r) => r.id === dialogId) + delta];
      if (next) setDialogId(next.id);
    },
    [rows, dialogId],
  );
  // A shared link to a request outside the loaded range: say so instead of waiting.
  useEffect(() => {
    if (dialogId && list.data && !list.isPlaceholderData && !list.data.some((r) => r.id === dialogId)) {
      toast.error("That request is not in this time range", { description: "Pick a longer range, or All time." });
      setDialogId(null);
      if (linked) setParam("id", "");
    }
  }, [dialogId, list.data, list.isPlaceholderData, linked, setParam]);
  const closeDialog = () => {
    setDialogId(null);
    if (linked) setParam("id", "");
  };

  // A click opens a row; a second click on the open row closes it.
  const toggle = (id: string) => (id === dialogId ? closeDialog() : setDialogId(id));
  const addQuery = (word: string) => setParam("q", addTerm(q, word));
  const filtered = key !== "" || q !== "";
  const clear = () => setParams(range === DEFAULT_RANGE ? {} : { range }, { replace: true });
  const rangeLabel = RANGES.find(([v]) => v === range)?.[1] ?? range;

  let body: ReactNode;
  if (list.isLoading) body = <SkeletonList rows={6} />;
  else if (list.error && !list.data)
    body = (
      <ErrorState
        title="Could not load requests"
        description={describeError(list.error, "The gateway did not answer. Check it is running.")}
        action={
          <Button variant="outline" size="sm" onClick={() => void list.refetch()}>
            <RotateCcw />
            Retry
          </Button>
        }
      />
    );
  else if (!rows?.length)
    body = filtered ? (
      <EmptyState
        icon={SearchX}
        title="No requests match"
        description={`None of the requests in ${rangeLabel.toLowerCase()} fit this search.`}
        action={
          <Button variant="outline" size="sm" onClick={clear}>
            Clear search
          </Button>
        }
      />
    ) : (
      <EmptyState
        icon={List}
        title={range === "all" ? "No requests yet" : `No requests in ${rangeLabel.toLowerCase()}`}
        description="They appear here as soon as an app uses a key."
        action={
          range !== "all" && (
            <Button variant="outline" size="sm" onClick={() => setParam("range", "all", DEFAULT_RANGE)}>
              Show all time
            </Button>
          )
        }
      />
    );
  else
    body = (
      <LogTable
        rows={rows}
        names={names}
        openId={dialogId}
        onToggle={toggle}
        onFilter={addQuery}
      />
    );

  return (
    <PageLayout
      title="Requests"
      description="Every call through the gateway, newest first. Click a row to see its timings, tokens and, for keys that store bodies, the request and response."
      maxWidth="full"
    >
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <QueryBox value={q} onChange={(v) => setParam("q", v)} />
        <Choice
          label="Key"
          className="w-44"
          value={key || "all"}
          onChange={(v) => setParam("key", v === "all" ? "" : v)}
          options={[["all", "All keys"], ...(gatewayKeys ?? []).map((k): [string, string] => [k.id, k.name])]}
        />
        <div className="relative">
          <CalendarClock className="pointer-events-none absolute top-1/2 left-3 z-10 size-4 -translate-y-1/2 text-muted-foreground" />
          <Choice
            label="Time range"
            className="w-44 pl-9"
            value={range}
            onChange={(v) => setParam("range", v, DEFAULT_RANGE)}
            options={RANGES}
          />
        </div>
        <Button
          variant="outline"
          onClick={() => setLive(!live)}
          aria-pressed={live}
          title={live ? "Refreshing every 5 seconds. Click to pause" : "Click to refresh every 5 seconds"}
        >
          {!live ? (
            <>
              <Play />
              Live
            </>
          ) : reading ? (
            <>
              <Pause className="text-muted-foreground" />
              Paused while reading
            </>
          ) : (
            <>
              <span className="relative flex size-2">
                <span className="absolute inline-flex size-full animate-ping rounded-full bg-success opacity-60" />
                <span className="relative inline-flex size-2 rounded-full bg-success" />
              </span>
              Live
            </>
          )}
        </Button>
        <MoreMenu rows={rows} onRefresh={() => void list.refetch()} />
      </div>

      {rows && rows.length > 0 && <Summary rows={rows} total={list.data?.length ?? 0} capped={list.data?.length === LIMIT} />}

      <Card className="overflow-hidden p-0">{body}</Card>

      <RequestSheet row={open} gatewayKeys={gatewayKeys} onClose={closeDialog} onStep={step} />
    </PageLayout>
  );
}

/** Totals over the rows on screen: they follow the search. */
function Summary({ rows, total, capped }: { rows: RequestRow[]; total: number; capped: boolean }) {
  const s = useMemo(() => {
    const ms = rows.map((r) => r.total_ms).sort((a, b) => a - b);
    return {
      // Same rule as Overview (db/requests.go): provider or gateway failures only.
      errors: rows.filter((r) => r.status >= 500 || r.stream_truncated).length,
      inTok: rows.reduce((a, r) => a + r.input_tokens, 0),
      outTok: rows.reduce((a, r) => a + r.output_tokens, 0),
      cost: rows.reduce((a, r) => a + r.cost_usd, 0),
      p50: pct(ms, 50),
      p95: pct(ms, 95),
    };
  }, [rows]);
  const cell = "min-w-0 px-4 py-3";
  return (
    <div className="mb-3 grid grid-cols-2 overflow-hidden rounded-2xl border bg-card sm:grid-cols-3 lg:grid-cols-5 lg:divide-x">
      <div className={cell}>
        <p className="text-xs text-muted-foreground">Requests</p>
        <p className="mt-0.5 text-xl font-semibold tabular-nums">{num(rows.length)}</p>
        <p className="truncate text-xs text-muted-foreground">
          {rows.length === total ? (capped ? "newest 1,000 only" : "in this range") : `of ${num(total)} in this range`}
        </p>
      </div>
      <div className={cell}>
        <p className="text-xs text-muted-foreground" title="Provider or gateway failures; client errors excluded">Errors</p>
        <p className={cn("mt-0.5 text-xl font-semibold tabular-nums", s.errors > 0 && "text-destructive")}>{num(s.errors)}</p>
        <p className="text-xs text-muted-foreground">{((s.errors / rows.length) * 100).toFixed(1)}% of requests</p>
      </div>
      <div className={cell}>
        <p className="text-xs text-muted-foreground">Tokens</p>
        <p className="mt-0.5 text-xl font-semibold tabular-nums" title={`${num(s.inTok)} in, ${num(s.outTok)} out`}>
          {compact(s.inTok + s.outTok)}
        </p>
        <p className="text-xs text-muted-foreground tabular-nums">
          {compact(s.inTok)} in · {compact(s.outTok)} out
        </p>
      </div>
      <div className={cell}>
        <p className="text-xs text-muted-foreground">Cost</p>
        <p className="mt-0.5 text-xl font-semibold tabular-nums">{costText(s.cost)}</p>
        <p className="text-xs text-muted-foreground">where a price is known</p>
      </div>
      <div className={cell}>
        <p className="text-xs text-muted-foreground">Duration</p>
        <p className="mt-0.5 text-xl font-semibold tabular-nums">
          <Unit v={msNum(s.p50)} unit="ms" />
        </p>
        <p className="text-xs text-muted-foreground tabular-nums">median · p95 {msNum(s.p95)} ms</p>
      </div>
    </div>
  );
}

/**
 * A cell value with quick actions on hover or focus: filter for more or less
 * than it (numbers) or for it (text), and copy it. The buttons float beside
 * the value, over the next cell, so they never change the row's size.
 */
function Quick({
  children,
  field,
  value,
  numeric,
  end,
  onFilter,
}: {
  children: ReactNode;
  field: string;
  value: string | number;
  numeric?: boolean;
  /** Float the buttons on the left: the last column has no room on its right. */
  end?: boolean;
  onFilter: (word: string) => void;
}) {
  const chip = "grid size-6 place-items-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground";
  return (
    <span className="group/q relative inline-flex min-w-0 items-center">
      {children}
      <span className={cn("invisible absolute top-1/2 z-20 flex", end ? "right-full mr-1.5" : "left-full ml-1.5", " -translate-y-1/2 items-center rounded-lg border bg-popover p-0.5 opacity-0 shadow-md transition-opacity delay-100 group-hover/q:visible group-hover/q:opacity-100 group-focus-within/q:visible group-focus-within/q:opacity-100")}>
        {numeric ? (
          <>
            <button type="button" className={chip} title={`Only ${field} greater than ${value}`} aria-label={`Only ${field} greater than ${value}`} onClick={() => onFilter(term(field, ">", value))}>
              <ChevronRight className="size-3.5" />
            </button>
            <button type="button" className={chip} title={`Only ${field} less than ${value}`} aria-label={`Only ${field} less than ${value}`} onClick={() => onFilter(term(field, "<", value))}>
              <ChevronLeft className="size-3.5" />
            </button>
          </>
        ) : (
          <button type="button" className={chip} title={`Only ${field} ${value}`} aria-label={`Only ${field} ${value}`} onClick={() => onFilter(term(field, ":", value))}>
            <Search className="size-3.5" />
          </button>
        )}
        <button
          type="button"
          className={chip}
          title="Copy"
          aria-label="Copy"
          onClick={() => void writeClipboard(String(value)).then(() => toast.success("Copied"))}
        >
          <Copy className="size-3.5" />
        </button>
      </span>
    </span>
  );
}

function LogTable({
  rows,
  names,
  openId,
  onToggle,
  onFilter,
}: {
  rows: RequestRow[];
  names: Map<string, string>;
  openId: string | null;
  onToggle: (id: string) => void;
  onFilter: (word: string) => void;
}) {
  const th = "px-3 py-2.5 text-left text-xs font-medium whitespace-nowrap text-muted-foreground first:pl-4 last:pr-4";
  const td = "px-3 py-2 align-middle whitespace-nowrap first:pl-4 last:pr-4";
  const cols = [zone ? `Time (${zone})` : "Time", "Status", "Model", "Provider", "Input tokens", "Output tokens", "Cost", "Duration", "Key"];
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm">
        <thead className="border-b">
          <tr>
            {cols.map((c) => (
              <th key={c} className={th}>
                {c}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            const isOpen = r.id === openId;
            return (
              <Fragment key={r.id}>
                <tr
                  tabIndex={0}
                  aria-selected={isOpen}
                  className={cn(
                    "cursor-pointer border-b transition-colors hover:bg-muted/50 focus-visible:bg-muted/50 focus-visible:outline-none",
                    isOpen && "bg-primary/5 shadow-[inset_3px_0_0_var(--primary)] hover:bg-primary/10",
                  )}
                  onClick={(e) => {
                    // A click on a control inside the row is that control's, not the row's.
                    if ((e.target as HTMLElement).closest("button, a, input")) return;
                    onToggle(r.id);
                  }}
                  onKeyDown={(e) => {
                    if ((e.key === "Enter" || e.key === " ") && e.target === e.currentTarget) {
                      e.preventDefault();
                      onToggle(r.id);
                    }
                  }}
                >
                  <td className={td}>
                    <span className="font-medium tabular-nums">{stamp(r.ts)}</span>
                  </td>
                  <td className={td}>
                    <StatusDot r={r} />
                  </td>
                  <td className={cn(td, "max-w-[22rem]")}>
                    <span className="flex min-w-0 items-center gap-1.5">
                      <Quick field="model" value={r.route || r.path} onFilter={onFilter}>
                        <span className="truncate">{r.route || r.path}</span>
                      </Quick>
                      {r.has_body && <FileText className="size-3.5 shrink-0 text-muted-foreground" aria-label="body stored" />}
                    </span>
                  </td>
                  <td className={cn(td, "text-muted-foreground")}>
                    {r.provider && (
                      <Quick field="provider" value={r.provider} onFilter={onFilter}>
                        {r.provider}
                      </Quick>
                    )}
                  </td>
                  <td className={td}>
                    <Quick field="in" value={r.input_tokens} numeric onFilter={onFilter}>
                      <Unit v={num(r.input_tokens)} unit="in" />
                    </Quick>
                  </td>
                  <td className={td}>
                    <Quick field="out" value={r.output_tokens} numeric onFilter={onFilter}>
                      <Unit v={num(r.output_tokens)} unit="out" />
                    </Quick>
                  </td>
                  <td className={cn(td, "tabular-nums")}>
                    {r.price_source === "plan" ? (
                      <span className="text-muted-foreground" title={priceNote.plan}>plan</span>
                    ) : r.price_source === "none" || (!r.cost_usd && !r.price_source) ? (
                      <span className="text-muted-foreground" title="No price known">–</span>
                    ) : (
                      usd(r.cost_usd)
                    )}
                  </td>
                  <td className={td}>
                    <Quick field="ms" value={r.total_ms} numeric onFilter={onFilter}>
                      <Unit v={msNum(r.total_ms)} unit="ms" />
                    </Quick>
                    {r.attempts > 1 && (
                      <span className="ml-1.5 text-xs text-warning" title="The gateway retried after provider errors">
                        {r.attempts} attempts
                      </span>
                    )}
                  </td>
                  <td className={cn(td, "text-muted-foreground")}>
                    <span className="flex min-w-0 items-center gap-1.5">
                      <Quick field="key" value={names.get(r.key_id) ?? r.key_id} end onFilter={onFilter}>
                        <span className="max-w-[12rem] truncate">{keyLabel(r.key_id, names)}</span>
                      </Quick>
                      {r.client && (
                        <Quick field="machine" value={r.client} end onFilter={onFilter}>
                          <span className="max-w-[10rem] truncate text-xs" title="Tailnet machine">
                            {r.client}
                          </span>
                        </Quick>
                      )}
                      {r.app && (
                        <Quick field="app" value={r.app} end onFilter={onFilter}>
                          <span className="max-w-[8rem] truncate rounded bg-muted px-1.5 text-xs" title="X-App-Name">
                            {r.app}
                          </span>
                        </Quick>
                      )}
                    </span>
                  </td>
                </tr>
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

/**
 * The search box. Typing shows the fields that match the word under the
 * cursor; an empty box shows ready-made queries. ↑ ↓ pick, Enter or Tab
 * accept, Esc closes, and "/" anywhere on the page jumps here.
 */
function QueryBox({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const [draft, setDraft] = useState(value);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  // Follow the address (a hover filter, Clear), keeping a trailing space being typed.
  useEffect(() => setDraft((d) => (d.trim() === value ? d : value)), [value]);

  // Apply what is typed after a short pause, so the table does not redraw on every key.
  useEffect(() => {
    if (draft.trim() === value) return;
    const t = window.setTimeout(() => onChange(draft.trim()), 250);
    return () => window.clearTimeout(t);
  }, [draft, value, onChange]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const typing = e.target instanceof Element && e.target.closest("input, textarea, [contenteditable], [role=dialog]");
      if (e.key === "/" && !typing && !e.metaKey && !e.ctrlKey) {
        e.preventDefault();
        input.current?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // The word being typed: the text after the last space.
  const last = draft.endsWith(" ") ? "" : (draft.split(" ").pop() ?? "");
  const partial = last.replace(/^-/, "");
  type Item = { kind: "field" | "quick"; label: string; type?: string; help: string; apply: () => void };
  const items: Item[] = !draft.trim()
    ? [
        ...QUICK_QUERIES.map((qq): Item => ({ kind: "quick", label: qq.query, help: qq.label, apply: () => commit(qq.query) })),
        ...FIELDS.map((f): Item => ({ kind: "field", label: f.name, type: f.type, help: f.help, apply: () => complete(f.name) })),
      ]
    : /^[a-z]*$/.test(partial)
      ? FIELDS.filter((f) => f.name.startsWith(partial) && f.name !== partial).map(
          (f): Item => ({ kind: "field", label: f.name, type: f.type, help: f.help, apply: () => complete(f.name) }),
        )
      : [];

  function commit(v: string) {
    setDraft(v);
    onChange(v);
    setOpen(false);
  }
  function complete(name: string) {
    const head = draft.slice(0, draft.length - last.length);
    const sign = last.startsWith("-") ? "-" : "";
    const f = FIELDS.find((x) => x.name === name)!;
    setDraft(`${head}${sign}${name}${f.type === "number" ? ">" : ":"}`);
    setActive(0);
    input.current?.focus();
  }

  const show = open && items.length > 0;
  const quick = items.filter((i) => i.kind === "quick");
  const fields = items.filter((i) => i.kind === "field");
  const row = (it: Item, i: number) => (
    <li key={it.kind + it.label}>
      <button
        type="button"
        onMouseDown={(e) => e.preventDefault()}
        onMouseEnter={() => setActive(i)}
        onClick={it.apply}
        className={cn("flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left", i === active && "bg-muted")}
      >
        {it.kind === "field" ? <Tag className="size-3.5 shrink-0 text-muted-foreground" /> : <Search className="size-3.5 shrink-0 text-muted-foreground" />}
        <span className="font-mono text-xs">{it.label}</span>
        {it.type && <span className="rounded bg-primary/10 px-1.5 py-px text-[10px] font-medium text-primary">{it.type}</span>}
        <span className="ml-auto truncate pl-3 text-xs text-muted-foreground">{it.help}</span>
      </button>
    </li>
  );

  return (
    <div className="relative min-w-[16rem] flex-1">
      <div className="flex h-9 items-center gap-2 rounded-lg border bg-background px-3 focus-within:ring-2 focus-within:ring-ring/40">
        <Search className="size-4 shrink-0 text-muted-foreground" />
        <input
          ref={input}
          value={draft}
          role="combobox"
          aria-expanded={show}
          aria-label="Search requests"
          placeholder="Search: glm   status:error   in>30000   -provider:zai"
          spellCheck={false}
          className="min-w-0 flex-1 bg-transparent font-mono text-sm outline-none placeholder:font-sans placeholder:text-muted-foreground"
          onChange={(e) => {
            setDraft(e.target.value);
            setActive(0);
            setOpen(true);
          }}
          onFocus={() => setOpen(true)}
          onBlur={() => setOpen(false)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              if (show) setOpen(false);
              else input.current?.blur();
            } else if (show && e.key === "ArrowDown") {
              e.preventDefault();
              setActive((a) => (a + 1) % items.length);
            } else if (show && e.key === "ArrowUp") {
              e.preventDefault();
              setActive((a) => (a - 1 + items.length) % items.length);
            } else if (show && (e.key === "Tab" || (e.key === "Enter" && items[active]))) {
              e.preventDefault();
              items[active]?.apply();
            } else if (e.key === "Enter") {
              commit(draft.trim());
            }
          }}
        />
        {draft && (
          <button type="button" aria-label="Clear search" className="text-muted-foreground hover:text-foreground" onClick={() => commit("")}>
            <X className="size-4" />
          </button>
        )}
        <button
          type="button"
          aria-label="Search help"
          title="Fields and examples"
          className="text-muted-foreground hover:text-foreground"
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => {
            setOpen(!show);
            input.current?.focus();
          }}
        >
          <HelpCircle className="size-4" />
        </button>
      </div>
      {show && (
        <div className="absolute top-full right-0 left-0 z-30 mt-1 max-h-[26rem] overflow-y-auto rounded-xl border bg-popover p-1.5 text-popover-foreground shadow-xl">
          {quick.length > 0 && (
            <>
              <p className="px-2 pt-1 pb-1 text-[11px] font-medium text-muted-foreground uppercase">Quick queries</p>
              <ul>{quick.map((it) => row(it, items.indexOf(it)))}</ul>
            </>
          )}
          {fields.length > 0 && (
            <>
              <p className="px-2 pt-2 pb-1 text-[11px] font-medium text-muted-foreground uppercase">Fields</p>
              <ul>{fields.map((it) => row(it, items.indexOf(it)))}</ul>
            </>
          )}
          <p className="mt-1 border-t px-2 pt-2 pb-1 text-[11px] text-muted-foreground">
            <kbd className="font-mono">field:text</kbd> contains · <kbd className="font-mono">field&gt;n</kbd>{" "}
            <kbd className="font-mono">&lt;</kbd> <kbd className="font-mono">&gt;=</kbd> <kbd className="font-mono">&lt;=</kbd> compare ·{" "}
            <kbd className="font-mono">-word</kbd> excludes · <kbd className="font-mono">"two words"</kbd> · Enter/Tab accept · Esc close
          </p>
        </div>
      )}
    </div>
  );
}

/** Refresh, and export what is on screen. */
function MoreMenu({
  rows,
  onRefresh,
}: {
  rows: RequestRow[] | undefined;
  onRefresh: () => void;
}) {
  const save = (name: string, type: string, text: string) => {
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([text], { type }));
    a.download = name;
    a.click();
    URL.revokeObjectURL(a.href);
  };
  const json = () => JSON.stringify(rows ?? [], null, 2);
  const csv = () => {
    if (!rows?.length) return "";
    const cols = Object.keys(rows[0]) as (keyof RequestRow)[];
    const cell = (v: unknown) => {
      const s = v == null ? "" : String(v);
      return /[",\n]/.test(s) ? `"${s.replaceAll('"', '""')}"` : s;
    };
    return [cols.join(","), ...rows.map((r) => cols.map((c) => cell(r[c])).join(","))].join("\n");
  };
  const stampName = new Date().toISOString().slice(0, 19).replaceAll(":", "-");
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
        <MoreHorizontal />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuItem onSelect={onRefresh}>
          <RotateCcw />
          Refresh
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem disabled={!rows?.length} onSelect={() => void writeClipboard(json()).then(() => toast.success(`${plural(rows?.length ?? 0, "request")} copied`))}>
          <Copy />
          Copy as JSON
        </DropdownMenuItem>
        <DropdownMenuItem disabled={!rows?.length} onSelect={() => save(`requests-${stampName}.json`, "application/json", json())}>
          <Download />
          Download as JSON
        </DropdownMenuItem>
        <DropdownMenuItem disabled={!rows?.length} onSelect={() => save(`requests-${stampName}.csv`, "text/csv", csv())}>
          <Download />
          Download as CSV
          <DropdownMenuShortcut>{num(rows?.length)}</DropdownMenuShortcut>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
