import { useState, type KeyboardEvent } from "react";
import { Loader2, RefreshCw, Search, X } from "lucide-react";
import { Checkbox } from "@groot/ui/checkbox";
import { Input } from "@groot/ui/input";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { useProviderModels } from "@/lib/api";
import type { Price } from "@/lib/types";

/** Rows drawn at once; typing narrows a long list (OpenRouter has hundreds). */
const LIMIT = 150;

const money = (v: number) => `$${+v.toFixed(4)}`;
export const priceLabel = (p?: Price) => (p ? `${money(p.input_per_mtok)} / ${money(p.output_per_mtok)}` : "");

/**
 * Pick models from what a provider offers: a search box over its list, with
 * the list price beside each. Any other name can be typed and added too, so a
 * model the list does not know (a fine-tune, a new release) still works.
 * `taken` are the provider's models already configured: shown, not pickable.
 */
export function ModelPicker({
  provider,
  selected,
  onChange,
  taken,
}: {
  provider: string;
  selected: string[];
  onChange: (ids: string[]) => void;
  taken: Set<string>;
}) {
  const list = useProviderModels(provider);
  const [query, setQuery] = useState("");
  const all = list.data?.models ?? [];
  const typed = query.trim();
  const q = typed.toLowerCase();
  const matches = q ? all.filter((m) => m.id.toLowerCase().includes(q)) : all;
  const custom = typed && !all.some((m) => m.id === typed) && !taken.has(typed) ? typed : "";

  const toggle = (id: string) =>
    onChange(selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id]);

  // Enter picks the first match and clears the box for the next search.
  // With the box empty it falls through and submits the form.
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key !== "Enter" || !typed) return;
    e.preventDefault();
    const first = custom || matches.find((m) => !taken.has(m.id))?.id;
    if (first && !selected.includes(first)) toggle(first);
    setQuery("");
  };

  return (
    <div className="space-y-2">
      {selected.length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {selected.map((id) => (
            <span
              key={id}
              className="inline-flex max-w-full items-center gap-1 rounded-md bg-muted py-0.5 pr-1 pl-2 font-mono text-xs"
            >
              <span className="truncate">{id}</span>
              <button
                type="button"
                aria-label={`Remove ${id}`}
                className="rounded p-0.5 text-muted-foreground hover:text-foreground"
                onClick={() => toggle(id)}
              >
                <X className="size-3" />
              </button>
            </span>
          ))}
        </div>
      )}

      <div className="relative">
        <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          aria-label="Search models"
          className="pl-8"
          autoFocus
          value={query}
          placeholder={all.length ? `Search ${all.length} models, or type any name` : "Type the provider's model name"}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={onKeyDown}
        />
      </div>

      <div className="max-h-64 overflow-y-auto rounded-md border">
        {custom && (
          <PickRow id={custom} note="add this name" checked={selected.includes(custom)} onToggle={() => toggle(custom)} />
        )}
        {list.isLoading && (
          <div className="flex items-center gap-2 px-3 py-3 text-sm text-muted-foreground">
            <Loader2 className="size-4 animate-spin" />
            Asking {provider} for its models…
          </div>
        )}
        {matches.slice(0, LIMIT).map((m) => (
          <PickRow
            key={m.id}
            id={m.id}
            note={taken.has(m.id) ? "added" : priceLabel(m.price)}
            disabled={taken.has(m.id)}
            checked={taken.has(m.id) || selected.includes(m.id)}
            onToggle={() => toggle(m.id)}
          />
        ))}
        {!list.isLoading && matches.length === 0 && !custom && (
          <div className="px-3 py-3 text-sm text-muted-foreground">
            {all.length ? "No match." : "No list to show. Type the model's name above."}
          </div>
        )}
        {matches.length > LIMIT && (
          <div className="px-3 py-2 text-xs text-muted-foreground">
            {matches.length - LIMIT} more. Type to narrow the list.
          </div>
        )}
      </div>

      <div className="flex items-start justify-between gap-3">
        <Text variant="meta">
          {list.data?.source === "provider" &&
            `Live from ${provider}. Prices (input / output per million tokens) from models.dev.`}
          {list.data?.source === "catalog" &&
            `Could not ask ${provider} (${list.data.error}), so this is models.dev's list for it.`}
          {list.error && `Could not load the list: ${list.error.message}`}
        </Text>
        <button
          type="button"
          className="inline-flex shrink-0 items-center gap-1 text-xs text-muted-foreground hover:text-foreground disabled:opacity-50"
          disabled={list.isFetching}
          onClick={() => void list.refetch()}
        >
          <RefreshCw className={cn("size-3", list.isFetching && "animate-spin")} />
          Refresh
        </button>
      </div>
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
