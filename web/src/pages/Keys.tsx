import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { KeyRound, Loader2, Plus } from "lucide-react";
import { z } from "zod";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import { Form, FormField } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { CopyField } from "@/components/copy";
import { Snippet } from "@/components/Snippet";
import { TableCard } from "@/components/TableCard";
import { gw, keys, useConfig, useKeys } from "@/lib/api";
import { formatDateTime, fromNow, usd } from "@/lib/format";
import { exampleModel, howToUse } from "@/lib/snippets";

export function Keys() {
  const list = useKeys();
  const [params, setParams] = useSearchParams();
  const adding = params.has("add");
  const setAdding = (on: boolean) => setParams(on ? { add: "1" } : {}, { replace: true });

  const revoke = useAction((id: string) => gw.revokeKey(id), {
    confirm: (id) => ({
      title: `Revoke ${list.data?.find((k) => k.id === id)?.name ?? id}?`,
      description: "Apps using this key stop working within a second. This cannot be undone.",
      confirmLabel: "Revoke",
      destructive: true,
    }),
    success: "Key revoked",
    errorTitle: "Could not revoke the key",
    fallback: "Unable to revoke the key",
    invalidate: [keys.keys],
  });

  // Storing bodies keeps prompts and answers on disk (ADR-0028), so
  // turning it on asks first. Turning it off does not.
  const bodies = useAction(({ id, on }: { id: string; on: boolean }) => gw.setLogBodies(id, on), {
    confirm: ({ id, on }) =>
      on
        ? {
            title: `Store bodies for ${list.data?.find((k) => k.id === id)?.name ?? id}?`,
            description:
              "Every prompt and answer sent with this key is saved in the gateway's database, up to 256 KB each, and kept for the days set in Settings. Anyone with the admin token can read them.",
            confirmLabel: "Store bodies",
          }
        : null,
    success: (_, { on }) => (on ? "Bodies will be stored" : "Bodies will no longer be stored"),
    errorTitle: "Could not change the key",
    fallback: "Unable to change the key",
    invalidate: [keys.keys],
  });

  const addButton = (
    <Button onClick={() => setAdding(true)}>
      <Plus />
      Create key
    </Button>
  );

  return (
    <PageLayout
      title="Keys"
      description="Apps use a gateway key instead of a provider's key. Each key can be limited to some models, a rate and a monthly budget."
      actions={addButton}
      maxWidth="6xl"
    >
      <TableCard
        rows={list.data}
        rowKey={(k) => k.id}
        isLoading={list.isLoading}
        error={list.error}
        onRetry={() => void list.refetch()}
        empty={{
          icon: KeyRound,
          title: "No keys yet",
          description: "Create one for each app that will use the gateway.",
          action: addButton,
        }}
        columns={[
          {
            header: "Name",
            cell: (k) => (
              <div>
                <p className="font-medium">{k.name}</p>
                <Text variant="meta" className="font-mono">
                  {k.id}
                </Text>
              </div>
            ),
          },
          { header: "Models", cell: (k) => k.models?.join(", ") || "all" },
          { header: "Req / min", cell: (k) => k.rpm ?? "default", className: "tabular-nums" },
          { header: "Tokens / min", cell: (k) => k.tpm ?? "default", className: "tabular-nums" },
          { header: "Spend this month", cell: (k) => usd(k.spend_usd_month), className: "tabular-nums" },
          {
            header: "Budget",
            cell: (k) => (k.budget_usd_month ? usd(k.budget_usd_month) : "none"),
            className: "tabular-nums",
          },
          {
            header: "Bodies",
            cell: (k) => (
              <label className="flex items-center gap-2 whitespace-nowrap" title="Store request and response bodies">
                <Checkbox
                  checked={k.log_bodies}
                  disabled={!!k.revoked_at || bodies.isPending}
                  onCheckedChange={(v) => void bodies.run({ id: k.id, on: v === true })}
                />
                {k.log_bodies ? "stored" : "off"}
              </label>
            ),
          },
          {
            header: "Created",
            cell: (k) => <span title={formatDateTime(k.created_at)}>{fromNow(k.created_at)}</span>,
            className: "whitespace-nowrap",
          },
          {
            header: "Status",
            cell: (k) =>
              k.revoked_at ? (
                <StatusBadge status="cancelled" label="revoked" />
              ) : (
                <StatusBadge status="success" label="active" />
              ),
          },
          {
            header: "",
            className: "text-right",
            cell: (k) =>
              !k.revoked_at && (
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={revoke.isPending}
                  onClick={() => void revoke.run(k.id)}
                >
                  Revoke
                </Button>
              ),
          },
        ]}
      />
      <CreateKeyDialog open={adding} onOpenChange={setAdding} />
    </PageLayout>
  );
}

// Empty number boxes mean "use the default".
const optionalNumber = z
  .string()
  .trim()
  .refine((v) => v === "" || Number(v) >= 0, "Enter a number, or leave it empty");
const schema = z.object({
  name: z.string().trim().min(1, "Give the key a name, such as the app that will use it"),
  models: z.string(),
  rpm: optionalNumber,
  tpm: optionalNumber,
  budget: optionalNumber,
});
type Values = z.infer<typeof schema>;
const numberOrNull = (v: string) => (v.trim() === "" ? null : Number(v));

/**
 * Create a key, then show it once with ready-to-paste snippets. The secret
 * is never shown again: the gateway keeps only its hash.
 */
function CreateKeyDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (o: boolean) => void }) {
  const { data: cfg } = useConfig();
  const [secret, setSecret] = useState<string | null>(null);
  const [logBodies, setLogBodies] = useState(false);
  const create = useAction(
    (v: Values) =>
      gw.createKey({
        name: v.name.trim(),
        models: v.models.split(",").map((s) => s.trim()).filter(Boolean),
        rpm: numberOrNull(v.rpm),
        tpm: numberOrNull(v.tpm),
        budget_usd_month: numberOrNull(v.budget),
        log_bodies: logBodies,
      }),
    {
      errorTitle: "Could not create the key",
      fallback: "Unable to create the key",
      invalidate: [keys.keys],
      onSuccess: (out) => setSecret(out.key),
    },
  );
  const close = (o: boolean) => {
    onOpenChange(o);
    if (!o) {
      setSecret(null);
      setLogBodies(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent size={secret ? "lg" : "md"}>
        {secret ? (
          <>
            <DialogHeader>
              <DialogTitle>Key created</DialogTitle>
              <DialogDescription>Copy it now: it is not shown again.</DialogDescription>
            </DialogHeader>
            <div className="min-w-0 space-y-4">
              <CopyField value={secret} what="Key" />
              {howToUse(cfg, secret).map(([label, text]) => (
                <Snippet key={label} label={label} text={text} />
              ))}
              {exampleModel(cfg).includes("<model>") && (
                <Text variant="meta" className="block">
                  Replace &lt;model&gt; with one of the provider's model names, or add a model or
                  route to get a short name.
                </Text>
              )}
            </div>
            <DialogFooter>
              <Button onClick={() => close(false)}>Done</Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <DialogHeader>
              <DialogTitle>Create key</DialogTitle>
              <DialogDescription>One key per app makes usage and limits easy to tell apart.</DialogDescription>
            </DialogHeader>
            <Form
              schema={schema}
              defaultValues={{ name: "", models: "", rpm: "", tpm: "", budget: "" }}
              onSubmit={async (v) => {
                await create.run(v);
              }}
              className="space-y-4"
            >
              <FormField name="name" label="Name">
                <Input placeholder="e.g. laptop, my-app" autoFocus autoComplete="off" />
              </FormField>
              <FormField name="models" label="Models it may use" hint="Comma separated. Empty means all.">
                <Input placeholder="all" autoComplete="off" />
              </FormField>
              <div className="grid grid-cols-3 gap-3">
                <FormField name="rpm" label="Requests / min">
                  <Input inputMode="numeric" placeholder="default" />
                </FormField>
                <FormField name="tpm" label="Tokens / min">
                  <Input inputMode="numeric" placeholder="default" />
                </FormField>
                <FormField name="budget" label="USD / month">
                  <Input inputMode="decimal" placeholder="no budget" />
                </FormField>
              </div>
              <label className="flex items-start gap-2 text-sm">
                <Checkbox
                  className="mt-0.5"
                  checked={logBodies}
                  onCheckedChange={(v) => setLogBodies(v === true)}
                />
                <span>
                  Store request and response bodies
                  <Text variant="meta" className="block">
                    Keeps every prompt and answer for this key, to debug an app. Off is private.
                  </Text>
                </span>
              </label>
              <Button type="submit" size="lg" className="w-full" disabled={create.isPending}>
                {create.isPending ? <Loader2 className="animate-spin" /> : <Plus />}
                {create.isPending ? "Creating…" : "Create key"}
              </Button>
            </Form>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}
