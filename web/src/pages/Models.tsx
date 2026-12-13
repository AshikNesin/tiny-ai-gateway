import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { Boxes, CircleDollarSign, Loader2, Plus } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { describeError, useAction } from "@groot/shell/lib/feedback";
import { toast } from "sonner";
import { Choice } from "@/components/Choice";
import { ConfigDialog, numberOrUndefined } from "@/components/ConfigDialog";
import { TableCard } from "@/components/TableCard";
import { configChanged, gw, useConfig } from "@/lib/api";
import { num, usd } from "@/lib/format";
import type { ConfigAll, Model } from "@/lib/types";

const price = (v: number | undefined) => (v ? `$${v}` : "");
/** A model name may not contain "/" (that means provider/model) or ":". */
const safeName = (upstream: string) => upstream.replace(/[/:]/g, "-");

export function Models() {
  const config = useConfig();
  const cfg = config.data;
  const navigate = useNavigate();
  // The dialog's model, and whether it is a new one.
  const [editing, setEditing] = useState<{ model?: Model; isNew: boolean } | null>(null);

  const remove = useAction((name: string) => gw.remove(cfg!.version, "models", name), {
    confirm: (name) => ({ title: `Delete ${name}?`, confirmLabel: "Delete", destructive: true }),
    success: "Model deleted",
    errorTitle: "Could not delete the model",
    fallback: "Unable to delete the model",
    invalidate: configChanged,
  });

  const add = () => {
    if (!cfg?.providers.length) {
      toast.info("Add a provider first", { description: "A model belongs to a provider." });
      navigate("/settings/providers?add=1");
      return;
    }
    setEditing({ isNew: true });
  };
  const addButton = (
    <Button onClick={add} disabled={!cfg}>
      <Plus />
      Add model
    </Button>
  );

  return (
    <PageLayout
      title="Models"
      description="Clients can name any model as provider/model without adding it here. Add one to give it a short name, a price or a place in a route."
      actions={addButton}
      maxWidth="6xl"
    >
      <TableCard
        rows={cfg?.models}
        rowKey={(m) => m.name}
        isLoading={config.isLoading}
        error={config.error}
        onRetry={() => void config.refetch()}
        empty={{
          icon: Boxes,
          title: "No models yet",
          description: "Add one to give it a short name, a price or a place in a route.",
          action: addButton,
        }}
        columns={[
          { header: "Name", cell: (m) => m.name, className: "font-medium" },
          { header: "Provider", cell: (m) => m.provider },
          { header: "Upstream model", cell: (m) => m.upstream_model || m.name },
          { header: "In $/M", cell: (m) => price(m.price.input_per_mtok), className: "tabular-nums" },
          { header: "Out $/M", cell: (m) => price(m.price.output_per_mtok), className: "tabular-nums" },
          { header: "Used by", cell: (m) => m.used_by?.join(", ") || "—" },
          {
            header: "",
            className: "text-right whitespace-nowrap",
            cell: (m) => (
              <>
                <TestButton name={m.name} />
                <Button variant="ghost" size="sm" onClick={() => setEditing({ model: m, isNew: false })}>
                  Edit
                </Button>
                {!m.used_by?.length && (
                  <Button variant="ghost" size="sm" onClick={() => void remove.run(m.name)}>
                    Delete
                  </Button>
                )}
              </>
            ),
          },
        ]}
      />

      <section className="space-y-3">
        <div>
          <h2 className="text-base font-semibold">Used in the last 30 days, with no price</h2>
          <Text variant="meta">
            Requests to these went through, but no price was configured, models.dev does not list them and the
            provider did not report a cost, so their cost is recorded as $0. Add a price to track it.
          </Text>
        </div>
        <TableCard
          rows={cfg?.unpriced}
          rowKey={(u) => `${u.provider}/${u.upstream_model}`}
          isLoading={config.isLoading}
          empty={{ icon: CircleDollarSign, title: "Every model that served traffic has a price" }}
          columns={[
            { header: "Provider", cell: (u) => u.provider },
            { header: "Upstream model", cell: (u) => u.upstream_model, className: "font-medium" },
            { header: "Requests", cell: (u) => num(u.requests), className: "text-right tabular-nums" },
            {
              header: "Tokens in → out",
              cell: (u) => `${num(u.input_tokens)} → ${num(u.output_tokens)}`,
              className: "tabular-nums",
            },
            { header: "Last seen", cell: (u) => u.last_seen.slice(0, 10) },
            {
              header: "",
              className: "text-right",
              cell: (u) => {
                const existing = cfg?.models.find((m) => m.name === u.model);
                return (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() =>
                      setEditing(
                        existing
                          ? { model: existing, isNew: false }
                          : {
                              isNew: true,
                              model: {
                                name: safeName(u.upstream_model),
                                provider: u.provider,
                                upstream_model: u.upstream_model,
                                price: { input_per_mtok: 0, output_per_mtok: 0 },
                                caps: {},
                                timeouts: {},
                              },
                            },
                      )
                    }
                  >
                    {existing ? "Set price" : "Add price"}
                  </Button>
                );
              },
            },
          ]}
        />
      </section>

      {cfg && editing && (
        <ModelDialog cfg={cfg} model={editing.model} isNew={editing.isNew} onClose={() => setEditing(null)} />
      )}
    </PageLayout>
  );
}

/** Send a tiny request through the model and say how it went. */
function TestButton({ name }: { name: string }) {
  const [busy, setBusy] = useState(false);
  const test = async () => {
    setBusy(true);
    try {
      const r = await gw.testModel(name);
      if (r.ok)
        toast.success(`${name} works`, {
          description: `${r.ms} ms, ${r.output_tokens ?? 0} tokens, ${usd(r.cost_usd)}${r.price_source === "none" ? " (no price known)" : ""}`,
        });
      else toast.error(`${name} failed (${r.status})`, { description: `${r.error} (${r.ms} ms)` });
    } catch (error) {
      toast.error(`Could not test ${name}`, { description: describeError(error, "The test did not run.") });
    } finally {
      setBusy(false);
    }
  };
  return (
    <Button variant="ghost" size="sm" disabled={busy} onClick={() => void test()}>
      {busy && <Loader2 className="animate-spin" />}
      Test
    </Button>
  );
}

function ModelDialog({
  cfg,
  model,
  isNew,
  onClose,
}: {
  cfg: ConfigAll;
  model?: Model;
  isNew: boolean;
  onClose: () => void;
}) {
  const p = model?.price;
  const text = (v: number | undefined) => (v === undefined || v === null ? "" : String(v));
  const [provider, setProvider] = useState(model?.provider ?? cfg.providers[0]?.name ?? "");
  const [upstream, setUpstream] = useState(model?.upstream_model ?? "");
  const [name, setName] = useState(model?.name ?? "");
  const [input, setInput] = useState(text(p?.input_per_mtok || undefined));
  const [output, setOutput] = useState(text(p?.output_per_mtok || undefined));
  const [cached, setCached] = useState(text(p?.cached_input_per_mtok));
  const [write, setWrite] = useState(text(p?.cache_write_per_mtok));

  const save = () => {
    const finalName = name.trim() || safeName(upstream.trim());
    if (!finalName) throw new Error("Enter the provider's model name.");
    const { used_by: _usedBy, ...rest } = model ?? { caps: {}, timeouts: {} };
    const out = {
      ...rest,
      name: finalName,
      provider,
      upstream_model: upstream.trim(),
      price: {
        input_per_mtok: numberOrUndefined(input) ?? 0,
        output_per_mtok: numberOrUndefined(output) ?? 0,
        cached_input_per_mtok: numberOrUndefined(cached),
        cache_write_per_mtok: numberOrUndefined(write),
      },
    };
    return gw.save(cfg.version, "models", finalName, { model: out });
  };

  return (
    <ConfigDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={isNew ? "Add model" : `Edit model ${model?.name}`}
      description="Prices are only for cost tracking and budgets. A cost the provider reports always wins; leave these empty to fall back to the models.dev list price."
      saved="Model saved"
      save={async () => save()}
    >
      <Field label="Provider" htmlFor="mprov">
        <Choice id="mprov" value={provider} onChange={setProvider} options={cfg.providers.map((x) => x.name)} className="w-full" />
      </Field>
      <Field label="Model" htmlFor="mup" hint="The provider's name for it, e.g. gpt-4o-mini.">
        <Input id="mup" value={upstream} autoFocus onChange={(e) => setUpstream(e.target.value)} />
      </Field>
      <Field
        label="Name clients use"
        htmlFor="mname"
        hint={isNew ? "A short name for apps to send. Leave it empty to use the model's own name." : undefined}
      >
        <Input
          id="mname"
          value={name}
          disabled={!isNew}
          placeholder={safeName(upstream) || "same as the model"}
          onChange={(e) => setName(e.target.value)}
        />
      </Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Input $ / M tokens" htmlFor="pin">
          <Input id="pin" inputMode="decimal" value={input} placeholder="from the pricing page" onChange={(e) => setInput(e.target.value)} />
        </Field>
        <Field label="Output $ / M tokens" htmlFor="pout">
          <Input id="pout" inputMode="decimal" value={output} onChange={(e) => setOutput(e.target.value)} />
        </Field>
        <Field label="Cached input $ / M" htmlFor="pcached">
          <Input id="pcached" inputMode="decimal" value={cached} placeholder="same as input" onChange={(e) => setCached(e.target.value)} />
        </Field>
        <Field label="Cache write $ / M" htmlFor="pwrite">
          <Input id="pwrite" inputMode="decimal" value={write} placeholder="same as input" onChange={(e) => setWrite(e.target.value)} />
        </Field>
      </div>
    </ConfigDialog>
  );
}

