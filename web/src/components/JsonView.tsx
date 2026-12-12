import { useMemo, useState, type ReactNode } from "react";
import { ChevronRight, Search } from "lucide-react";
import { cn } from "@groot/ui/lib/utils";
import { CopyButton } from "@/components/copy";
import { num } from "@/lib/format";

// A JSON document as a tree you can fold: objects and arrays open to a few
// levels and fold beyond, a folded one shows how many keys it holds, and a
// filter keeps only the branches whose key or value contains the text.
// Hand-written (ADR-0031): a library for this would be bigger than the page.

type Json = null | boolean | number | string | Json[] | { [k: string]: Json };

const isContainer = (v: Json): v is Json[] | { [k: string]: Json } =>
  typeof v === "object" && v !== null;

/** Strings longer than this show their start and a "show all" link. */
const LONG_STRING = 2000;

/**
 * The parts of `v` that match `q`: a key that matches keeps its whole value;
 * otherwise a container keeps the children that match. Undefined when
 * nothing does.
 */
function prune(v: Json, q: string): Json | undefined {
  if (!isContainer(v)) return String(v).toLowerCase().includes(q) ? v : undefined;
  if (Array.isArray(v)) {
    const kept = v.map((x) => prune(x, q)).filter((x) => x !== undefined) as Json[];
    return kept.length ? kept : undefined;
  }
  const out: { [k: string]: Json } = {};
  for (const [k, child] of Object.entries(v)) {
    if (k.toLowerCase().includes(q)) out[k] = child;
    else {
      const p = prune(child, q);
      if (p !== undefined) out[k] = p;
    }
  }
  return Object.keys(out).length ? out : undefined;
}

function Primitive({ v }: { v: Exclude<Json, Json[] | { [k: string]: Json }> }) {
  const [all, setAll] = useState(false);
  if (v === null) return <span className="text-muted-foreground">null</span>;
  if (typeof v === "boolean") return <span className="text-rose-600 dark:text-rose-400">{String(v)}</span>;
  if (typeof v === "number") return <span className="text-orange-600 dark:text-orange-300">{v}</span>;
  const long = v.length > LONG_STRING && !all;
  return (
    <span className="whitespace-pre-wrap break-words text-violet-700 dark:text-violet-300">
      "{long ? v.slice(0, LONG_STRING) : v}
      {long && (
        <button
          type="button"
          className="mx-1 rounded bg-muted px-1 font-sans text-[11px] text-muted-foreground hover:text-foreground"
          onClick={() => setAll(true)}
        >
          … {num(v.length - LONG_STRING)} more characters
        </button>
      )}
      "
    </span>
  );
}

function Node({
  name,
  value,
  depth,
  last,
  openDepth,
}: {
  name?: string;
  value: Json;
  depth: number;
  last: boolean;
  openDepth: number;
}) {
  const [open, setOpen] = useState(depth < openDepth);
  const comma = last ? "" : ",";
  const label = name !== undefined && (
    <>
      <span className="text-sky-800 dark:text-sky-300">"{name}"</span>
      <span className="text-muted-foreground">: </span>
    </>
  );
  if (!isContainer(value))
    return (
      <div className="pl-4">
        {label}
        <Primitive v={value} />
        <span className="text-muted-foreground">{comma}</span>
      </div>
    );

  const arr = Array.isArray(value);
  const entries: [string | undefined, Json][] = arr
    ? value.map((x) => [undefined, x])
    : Object.entries(value);
  const [l, r] = arr ? ["[", "]"] : ["{", "}"];
  const toggle = (
    <button
      type="button"
      aria-label={open ? "Fold" : "Unfold"}
      aria-expanded={open}
      onClick={() => setOpen(!open)}
      className="absolute top-[3px] left-0 grid size-3.5 place-items-center rounded text-muted-foreground opacity-60 hover:bg-muted hover:opacity-100"
    >
      <ChevronRight className={cn("size-3 transition-transform", open && "rotate-90")} />
    </button>
  );
  if (!open || entries.length === 0)
    return (
      <div className="relative pl-4">
        {entries.length > 0 && toggle}
        {label}
        <button type="button" className="text-left hover:underline" onClick={() => setOpen(true)} disabled={!entries.length}>
          {l}
          {entries.length > 0 && <span className="text-muted-foreground">...</span>}
          {r}
        </button>
        <span className="text-muted-foreground">{comma}</span>
        {entries.length > 0 && (
          <span className="ml-1.5 text-muted-foreground/70 italic">
            // {num(entries.length)} {arr ? (entries.length === 1 ? "item" : "items") : entries.length === 1 ? "key" : "keys"}
          </span>
        )}
      </div>
    );
  return (
    <div className="relative pl-4">
      {toggle}
      {label}
      {l}
      <div className="ml-[3px] border-l border-border/70">
        {entries.map(([k, v], i) => (
          <Node key={k ?? i} name={k} value={v} depth={depth + 1} last={i === entries.length - 1} openDepth={openDepth} />
        ))}
      </div>
      {r}
      <span className="text-muted-foreground">{comma}</span>
    </div>
  );
}

/** A folding tree of `value`, filtered to `filter` when it is set. */
export function JsonTree({ value, filter = "", openDepth = 3 }: { value: unknown; filter?: string; openDepth?: number }) {
  const q = filter.trim().toLowerCase();
  const shown = useMemo(() => (q ? prune(value as Json, q) : (value as Json)), [value, q]);
  if (shown === undefined) return <p className="px-1 text-muted-foreground">Nothing matches "{filter}".</p>;
  return (
    // A filter opens every level, and its key remounts the tree so folds reset.
    <div key={q} className="-ml-4 font-mono text-xs leading-5">
      <Node value={shown} depth={0} last openDepth={q ? Infinity : openDepth} />
    </div>
  );
}

/**
 * A titled pane holding one body: a filter box, a copy button, and the tree
 * (or the plain text when the body is not JSON).
 */
export function JsonPane({
  title,
  value,
  text,
  note,
  className,
  placeholder = "Filter JSON…",
}: {
  title: ReactNode;
  /** The parsed body; null shows `text` as it is. */
  value: unknown;
  text: string;
  note?: ReactNode;
  className?: string;
  placeholder?: string;
}) {
  const [filter, setFilter] = useState("");
  const pretty = useMemo(() => (value === null ? text : JSON.stringify(value, null, 2)), [value, text]);
  return (
    <section className={cn("flex min-h-0 min-w-0 flex-col gap-2", className)}>
      <header className="flex h-7 items-center gap-2">
        <h3 className="min-w-0 flex-1 truncate text-sm text-muted-foreground">{title}</h3>
        <CopyButton text={pretty} label="Copy" what="Body" />
      </header>
      {value !== null && (
        <label className="flex h-8 items-center gap-2 rounded-lg border bg-background px-2.5 text-xs focus-within:ring-2 focus-within:ring-ring/40">
          <Search className="size-3.5 text-muted-foreground" />
          <input
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder={placeholder}
            className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted-foreground"
          />
        </label>
      )}
      <div className="min-h-0 flex-1 overflow-auto rounded-xl bg-muted/50 p-3 ring-1 ring-border/60">
        {!text && value === null ? (
          <p className="text-xs text-muted-foreground">(empty)</p>
        ) : value === null ? (
          <pre className="font-mono text-xs leading-5 break-all whitespace-pre-wrap">{text}</pre>
        ) : (
          <JsonTree value={value} filter={filter} />
        )}
      </div>
      {note && <p className="text-xs text-muted-foreground">{note}</p>}
    </section>
  );
}
