import { useState, type KeyboardEvent, type ReactNode } from "react";
import { Loader2, Search, X } from "lucide-react";
import { Checkbox } from "@groot/ui/checkbox";
import { Input } from "@groot/ui/input";
import { cn } from "@groot/ui/lib/utils";

/** One choice in a Picker. */
export interface PickOption {
  id: string;
  /** Shown on the right of the row: a price, "added", a kind. */
  note?: string;
  /** Shown, ticked and not pickable: already there. */
  disabled?: boolean;
  /** Rows with the same group are listed under one heading. */
  group?: string;
}

/** Rows drawn at once; typing narrows a long list (OpenRouter has hundreds). */
const LIMIT = 150;

/**
 * Pick several names from a list: the picked ones as chips, a search box,
 * and a checklist. Any name can be typed and added too (Enter picks the first
 * match, or the typed name). The Models and Keys pages use it.
 */
export function Picker({
  options,
  selected,
  onChange,
  placeholder,
  loading,
  loadingText = "Loading…",
  emptyText = "No match.",
  custom: customOk = () => true,
  onQueryChange,
  empty,
  footer,
  autoFocus,
  id,
}: {
  options: PickOption[];
  selected: string[];
  onChange: (ids: string[]) => void;
  placeholder: string;
  loading?: boolean;
  loadingText?: string;
  emptyText?: string;
  /** Whether a typed name that is not an option may be added. */
  custom?: (typed: string) => boolean;
  /** Called with the search text, for a caller that loads options from it. */
  onQueryChange?: (q: string) => void;
  /** Shown in place of chips when nothing is picked. */
  empty?: ReactNode;
  footer?: ReactNode;
  autoFocus?: boolean;
  id?: string;
}) {
  const [query, setQueryState] = useState("");
  const setQuery = (q: string) => {
    setQueryState(q);
    onQueryChange?.(q);
  };
  const typed = query.trim();
  const q = typed.toLowerCase();
  const matches = q ? options.filter((o) => o.id.toLowerCase().includes(q)) : options;
  const custom = typed && !options.some((o) => o.id === typed) && customOk(typed) ? typed : "";

  const toggle = (id: string) =>
    onChange(selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id]);

  // Enter picks the first match and clears the box for the next search.
  // With the box empty it falls through and submits the form.
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== "Enter" || !typed) return;
    e.preventDefault();
    const first = custom || matches.find((o) => !o.disabled)?.id;
    if (first && !selected.includes(first)) toggle(first);
    setQuery("");
  };

  const shown = matches.slice(0, LIMIT);
  return (
    <div className="space-y-2">
      {selected.length > 0 ? (
        <div className="flex flex-wrap gap-1.5">
          {selected.map((s) => (
            <span
              key={s}
              className="inline-flex max-w-full items-center gap-1 rounded-md bg-muted py-0.5 pr-1 pl-2 font-mono text-xs"
            >
              <span className="truncate">{s}</span>
              <button
                type="button"
                aria-label={`Remove ${s}`}
                className="rounded p-0.5 text-muted-foreground hover:text-foreground"
                onClick={() => toggle(s)}
              >
                <X className="size-3" />
              </button>
            </span>
          ))}
        </div>
      ) : (
        empty
      )}

      <div className="relative">
        <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          id={id}
          aria-label="Search"
          className="pl-8"
          autoFocus={autoFocus}
          autoComplete="off"
          spellCheck={false}
          value={query}
          placeholder={placeholder}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={onKeyDown}
        />
      </div>

      <div className="max-h-64 overflow-y-auto rounded-md border">
        {custom && <PickRow id={custom} note="add this name" checked={selected.includes(custom)} onToggle={() => toggle(custom)} />}
        {loading && (
          <div className="flex items-center gap-2 px-3 py-3 text-sm text-muted-foreground">
            <Loader2 className="size-4 animate-spin" />
            {loadingText}
          </div>
        )}
        {shown.map((o, i) => (
          <div key={o.id}>
            {o.group && o.group !== shown[i - 1]?.group && (
              <div className="sticky top-0 z-10 bg-background/95 px-3 pt-2 pb-1 text-xs font-medium text-muted-foreground">
                {o.group}
              </div>
            )}
            <PickRow
              id={o.id}
              note={o.note ?? ""}
              disabled={o.disabled}
              checked={!!o.disabled || selected.includes(o.id)}
              onToggle={() => toggle(o.id)}
            />
          </div>
        ))}
        {!loading && matches.length === 0 && !custom && (
          <div className="px-3 py-3 text-sm text-muted-foreground">{emptyText}</div>
        )}
        {matches.length > LIMIT && (
          <div className="px-3 py-2 text-xs text-muted-foreground">
            {matches.length - LIMIT} more. Type to narrow the list.
          </div>
        )}
      </div>
      {footer}
    </div>
  );
}

function PickRow({
  id,
  note,
  checked,
  disabled,
  onToggle,
}: {
  id: string;
  note: string;
  checked: boolean;
  disabled?: boolean;
  onToggle: () => void;
}) {
  return (
    <label
      className={cn(
        "flex items-center gap-3 px-3 py-1.5",
        disabled ? "text-muted-foreground" : "cursor-pointer hover:bg-muted/60",
      )}
    >
      <Checkbox checked={checked} disabled={disabled} onCheckedChange={onToggle} />
      <span className="min-w-0 flex-1 truncate font-mono text-sm">{id}</span>
      <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{note}</span>
    </label>
  );
}
