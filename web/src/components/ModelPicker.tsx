import { RefreshCw, TriangleAlert } from "lucide-react";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { Picker } from "@/components/Picker";
import { useProviderModels } from "@/lib/api";
import { plural } from "@/lib/format";
import type { Price } from "@/lib/types";

const money = (v: number) => `$${+v.toFixed(4)}`;
export const priceLabel = (p?: Price) => (p ? `${money(p.input_per_mtok)} / ${money(p.output_per_mtok)}` : "");

/**
 * Pick models from what a provider offers, with the list price beside each.
 * Any other name can be typed too, so a model the list does not know (a
 * fine-tune, a new release) still works. `taken` are the provider's models
 * already configured: shown, not pickable.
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
  const all = list.data?.models ?? [];
  const failed = list.data?.source === "catalog";

  return (
    <Picker
      autoFocus
      options={all.map((m) => ({
        id: m.id,
        note: taken.has(m.id) ? "added" : priceLabel(m.price),
        disabled: taken.has(m.id),
      }))}
      selected={selected}
      onChange={onChange}
      custom={(typed) => !taken.has(typed)}
      placeholder={all.length ? `Search ${plural(all.length, "model")}, or type any name` : "Type the provider's model name"}
      loading={list.isLoading}
      loadingText={`Asking ${provider} for its models…`}
      emptyText={all.length ? "No match." : "No list to show. Type the model's name above."}
      footer={
        <div className="flex items-start justify-between gap-3">
          <Text variant="meta" className={cn("min-w-0 [overflow-wrap:anywhere]", failed && "text-warning")}>
            {failed && <TriangleAlert className="mr-1 inline size-3.5 align-[-2px]" />}
            {list.data?.source === "provider" &&
              `Live from ${provider}. Prices (input / output per million tokens) from models.dev.`}
            {failed && `Could not ask ${provider}: ${list.data!.error}. This is models.dev's list for it.`}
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
      }
    />
  );
}
