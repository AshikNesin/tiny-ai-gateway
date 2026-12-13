import { forwardRef, useState } from "react";
import { Text } from "@groot/ui/typography";
import { Picker, type PickOption } from "@/components/Picker";
import { useConfig, useProviderModels } from "@/lib/api";

/**
 * The models a gateway key may use, picked instead of typed: routes, models,
 * a whole provider (`openai/*`) and, after typing `openai/`, that provider's
 * own models. Nothing picked means every model.
 *
 * It edits the form's comma-separated string, so it drops into a FormField
 * like an Input (the field passes value, onChange and a ref).
 */
export const AllowlistPicker = forwardRef<HTMLInputElement, { value?: string; onChange?: (v: string) => void; id?: string }>(
  function AllowlistPicker({ value = "", onChange, id }, _ref) {
    const cfg = useConfig().data;
    const [query, setQuery] = useState("");
    const selected = value.split(",").map((s) => s.trim()).filter(Boolean);
    const providers = cfg?.providers.map((p) => p.name) ?? [];

    // Typing "openai/" lists that provider's models.
    const typedProvider = query.includes("/") ? query.slice(0, query.indexOf("/")).trim() : "";
    const searching = providers.includes(typedProvider) ? typedProvider : "";
    const live = useProviderModels(searching);

    const wild = new Set(selected.filter((s) => s.endsWith("/*")).map((s) => s.slice(0, -2)));
    const options: PickOption[] = [
      ...(cfg?.routes ?? []).map((r) => ({ id: r.name, note: "route", group: "Routes" })),
      ...(cfg?.models ?? []).map((m) => ({
        id: m.name,
        note: `${m.provider}/${m.upstream_model || m.name}`,
        group: "Models",
      })),
      ...providers.map((p) => ({ id: `${p}/*`, note: "every model", group: "Whole providers" })),
      ...(searching
        ? (live.data?.models ?? []).map((m) => ({
            id: `${searching}/${m.id}`,
            note: wild.has(searching) ? `in ${searching}/*` : "",
            disabled: wild.has(searching),
            group: `${searching} models`,
          }))
        : []),
    ];

    // A provider/... name must name a configured provider (ADR-0038).
    const unknownProvider = typedProvider && !providers.includes(typedProvider) ? typedProvider : "";

    return (
      <Picker
        id={id}
        options={options}
        selected={selected}
        onChange={(ids) => onChange?.(ids.join(", "))}
        onQueryChange={setQuery}
        custom={(typed) => !typed.includes("/") || providers.includes(typed.slice(0, typed.indexOf("/")))}
        placeholder="Search, or type openai/ to see a provider's models"
        loading={!!searching && live.isLoading}
        loadingText={`Asking ${searching} for its models…`}
        emptyText={
          unknownProvider
            ? `No provider named ${unknownProvider}. The providers are ${providers.join(", ") || "none yet"}.`
            : "No match."
        }
        empty={
          <Text variant="meta" className="block">
            Every model, including ones added later. Pick some to limit this key.
          </Text>
        }
      />
    );
  },
);
