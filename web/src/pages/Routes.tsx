import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { GitFork, Plus, X } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import { Field } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { Choice } from "@/components/Choice";
import { ConfigDialog, numberOrUndefined } from "@/components/ConfigDialog";
import { SetupFlow } from "@/components/SetupFlow";
import { TableCard } from "@/components/TableCard";
import { configChanged, gw, useConfig } from "@/lib/api";
import type { ConfigAll, RouteEntry } from "@/lib/types";

const DEFAULT_FALLBACK_ON = ["rate_limited", "unavailable"];
const words = (s: string) => s.replaceAll("_", " ");

export function Routes() {
  const config = useConfig();
  const cfg = config.data;
  const navigate = useNavigate();
  const [editing, setEditing] = useState<{ route?: RouteEntry } | null>(null);

  const remove = useAction((name: string) => gw.remove(cfg!.version, "routes", name), {
    confirm: (name) => ({ title: `Delete ${name}?`, confirmLabel: "Delete", destructive: true }),
    success: "Route deleted",
    errorTitle: "Could not delete the route",
    fallback: "Unable to delete the route",
    invalidate: configChanged,
  });

  const add = () => {
    if (!cfg?.models.length) {
      toast.info("Add a model first", { description: "A route is made of saved models." });
      navigate("/models");
      return;
    }
    setEditing({});
  };
  const addButton = (
    <Button onClick={add} disabled={!cfg}>
      <Plus />
      Add route
    </Button>
  );

  return (
    <PageLayout
      title="Routes"
      description="A route is a name clients use that can try several models, and fall back to another route or model when they fail."
      actions={addButton}
      maxWidth="6xl"
    >
      <SetupFlow current="routes" />
      <TableCard
        rows={cfg?.routes}
        rowKey={(r) => r.name}
        isLoading={config.isLoading}
        error={config.error}
        onRetry={() => void config.refetch()}
        empty={{
          icon: GitFork,
          title: "No routes yet",
          description: cfg?.models.length
            ? "A route can try a second model when the first one fails."
            : "Add a model first: a route is made of models.",
          action: addButton,
        }}
        columns={[
          { header: "Name", cell: (r) => r.name, className: "font-medium" },
          {
            header: "Models",
            cell: (r) =>
              r.route.deployments
                .map((d) => d.model + (d.weight && d.weight > 1 ? ` ×${d.weight}` : ""))
                .join(", "),
          },
          { header: "Falls back to", cell: (r) => r.route.fallback?.join(", ") || "—" },
          {
            header: "When",
            cell: (r) =>
              r.route.fallback?.length ? (r.route.fallback_on ?? DEFAULT_FALLBACK_ON).map(words).join(", ") : "",
          },
          { header: "Max attempts", cell: (r) => r.route.retry.max_attempts || "auto" },
          { header: "Used by", cell: (r) => r.used_by.join(", ") || "—" },
          {
            header: "",
            className: "text-right whitespace-nowrap",
            cell: (r) => (
              <>
                <Button variant="ghost" size="sm" onClick={() => setEditing({ route: r })}>
                  Edit
                </Button>
                {!r.used_by.length && (
                  <Button variant="ghost" size="sm" onClick={() => void remove.run(r.name)}>
                    Delete
                  </Button>
                )}
              </>
            ),
          },
        ]}
      />
      {cfg && editing && <RouteDialog cfg={cfg} entry={editing.route} onClose={() => setEditing(null)} />}
    </PageLayout>
  );
}

interface Pick {
  id: number;
  value: string;
  weight: string;
}
let nextPick = 1;
const pick = (value: string, weight = 1): Pick => ({ id: nextPick++, value, weight: String(weight) });

/** A list of selects, with weights when `withWeight` and there are two or more. */
function PickList({
  choices,
  rows,
  onChange,
  withWeight,
  addLabel,
  taken = [],
}: {
  choices: string[];
  rows: Pick[];
  onChange: (rows: Pick[]) => void;
  withWeight: boolean;
  addLabel: string;
  /** Names used elsewhere in the route; a new row starts on one that is not. */
  taken?: string[];
}) {
  // A new row starts on the first choice not already in the route, so a
  // fallback does not default to the model it falls back from.
  const used = new Set([...taken, ...rows.map((r) => r.value)]);
  const next = choices.find((c) => !used.has(c)) ?? choices[0];
  const update = (id: number, change: Partial<Pick>) =>
    onChange(rows.map((r) => (r.id === id ? { ...r, ...change } : r)));
  return (
    <div className="space-y-2">
      {rows.map((r) => (
        <div key={r.id} className="flex items-center gap-2">
          <Choice label="Model" value={r.value} onChange={(v) => update(r.id, { value: v })} options={choices} className="flex-1" />
          {withWeight && rows.length > 1 && (
            <Input
              aria-label="Weight"
              title="Weight: share of traffic"
              className="w-16 shrink-0"
              inputMode="numeric"
              value={r.weight}
              onChange={(e) => update(r.id, { weight: e.target.value })}
            />
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label="Remove"
            onClick={() => onChange(rows.filter((x) => x.id !== r.id))}
          >
            <X />
          </Button>
        </div>
      ))}
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={!choices.length}
        onClick={() => onChange([...rows, pick(next)])}
      >
        <Plus />
        {addLabel}
      </Button>
    </div>
  );
}

function RouteDialog({ cfg, entry, onClose }: { cfg: ConfigAll; entry?: RouteEntry; onClose: () => void }) {
  const isNew = !entry;
  const route = entry?.route ?? { deployments: [], retry: {} };
  const models = cfg.models.map((m) => m.name);
  const targets = [...models, ...cfg.routes.map((r) => r.name)].filter((n) => n !== entry?.name);

  const [name, setName] = useState(entry?.name ?? "");
  const [deps, setDeps] = useState<Pick[]>(() =>
    isNew ? [pick(models[0])] : route.deployments.map((d) => pick(d.model, d.weight ?? 1)),
  );
  const [fallback, setFallback] = useState<Pick[]>(() => (route.fallback ?? []).map((f) => pick(f)));
  const [on, setOn] = useState(new Set(route.fallback_on ?? DEFAULT_FALLBACK_ON));
  const [attempts, setAttempts] = useState(route.retry.max_attempts ? String(route.retry.max_attempts) : "");

  const tries =
    (deps.map((d) => d.value).join(" or ") || "—") +
    (fallback.length ? ` → then ${fallback.map((f) => f.value).join(" → ")}` : "");

  const save = () => {
    const n = name.trim();
    if (!n) throw new Error("A route needs a name.");
    if (!deps.length) throw new Error("A route needs at least one model.");
    const classes = cfg.fallback_classes.filter((c) => on.has(c));
    const isDefault =
      classes.length === DEFAULT_FALLBACK_ON.length && DEFAULT_FALLBACK_ON.every((c) => on.has(c));
    const out = {
      ...route,
      deployments: deps.map((d) => ({
        model: d.value,
        ...(Number(d.weight) > 1 ? { weight: Number(d.weight) } : {}),
      })),
      retry: { ...route.retry, max_attempts: numberOrUndefined(attempts) || undefined },
      fallback: fallback.length ? fallback.map((f) => f.value) : undefined,
      fallback_on: fallback.length && !isDefault ? classes : undefined,
    };
    return gw.save(cfg.version, "routes", n, { route: out });
  };

  return (
    <ConfigDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={isNew ? "Add route" : `Edit route ${entry.name}`}
      saved="Route saved"
      save={async () => save()}
    >
      <Field label="Name clients use" htmlFor="rname">
        <Input id="rname" value={name} disabled={!isNew} placeholder="e.g. smart, fast, cheap" autoFocus onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Models" hint="With several models, traffic is shared by weight.">
        <PickList
          choices={models}
          rows={deps}
          onChange={setDeps}
          withWeight
          addLabel="Add model"
          taken={fallback.map((f) => f.value)}
        />
      </Field>
      <Field label="Fall back to" hint="Tried in order when the models above fail.">
        <PickList
          choices={targets}
          rows={fallback}
          onChange={setFallback}
          withWeight={false}
          addLabel="Add fallback"
          taken={deps.map((d) => d.value)}
        />
      </Field>
      {fallback.length > 0 && (
        <Field label="Fall back when">
          <div className="flex flex-wrap gap-x-4 gap-y-2">
            {cfg.fallback_classes.map((c) => (
              <label key={c} className="flex items-center gap-2 text-sm">
                <Checkbox
                  checked={on.has(c)}
                  onCheckedChange={(v) =>
                    setOn((s) => {
                      const next = new Set(s);
                      if (v === true) next.add(c);
                      else next.delete(c);
                      return next;
                    })
                  }
                />
                {words(c)}
              </label>
            ))}
          </div>
        </Field>
      )}
      <Field label="Max attempts" htmlFor="rattempts">
        <Input id="rattempts" inputMode="numeric" value={attempts} placeholder="auto (2 or 3)" onChange={(e) => setAttempts(e.target.value)} />
      </Field>
      <Text variant="meta" className="block">
        Tries: {tries}
      </Text>
    </ConfigDialog>
  );
}
