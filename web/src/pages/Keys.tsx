import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { Ban, KeyRound, List, Loader2, MoreHorizontal, Pencil, Plus } from "lucide-react";
import { z } from "zod";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@groot/ui/dropdown-menu";
import { Form, FormField } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { CopyField } from "@/components/copy";
import { ConnectAgents } from "@/components/ConnectAgents";
import { TableCard } from "@/components/TableCard";
import { gw, keys, useConfig, useKeys } from "@/lib/api";
import { compact, formatDateTime, fromNow, usd } from "@/lib/format";
import type { GatewayKey } from "@/lib/types";
import { useLogBodies } from "@/lib/useLogBodies";
import { exampleModel } from "@/lib/snippets";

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

  const bodies = useLogBodies((id) => list.data?.find((k) => k.id === id)?.name ?? id);
  const [editing, setEditing] = useState<GatewayKey | null>(null);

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
        rowClassName={(k) => (k.revoked_at ? "opacity-55" : undefined)}
        columns={[
          {
            header: "Name",
            cell: (k) => (
              <div className="min-w-0">
                <Link to={`/requests?key=${k.id}`} className="font-medium hover:underline" title="See this key's requests">
                  {k.name}
                </Link>
                <Text variant="meta" className="block font-mono normal-case">
                  {k.id}
                </Text>
              </div>
            ),
          },
          {
            header: "Models",
            cell: (k) =>
              k.models?.length ? (
                <span className="block max-w-[12rem] truncate" title={k.models.join(", ")}>
                  {k.models.join(", ")}
                </span>
              ) : (
                <span className="text-muted-foreground">all</span>
              ),
          },
          { header: "Limits", cell: (k) => <Limits k={k} />, className: "whitespace-nowrap" },
          { header: "Spend this month", cell: (k) => <Spend k={k} />, className: "min-w-36" },
          {
            header: "Bodies",
            cell: (k) => (
              <label
                className="flex items-center gap-2 whitespace-nowrap"
                title={k.log_bodies ? "Prompts and responses are stored" : "Prompts and responses are not stored"}
              >
                <Checkbox
                  checked={k.log_bodies}
                  disabled={!!k.revoked_at || bodies.isPending}
                  onCheckedChange={(v) => void bodies.run({ id: k.id, on: v === true })}
                />
                <span className={k.log_bodies ? "" : "text-muted-foreground"}>{k.log_bodies ? "stored" : "off"}</span>
              </label>
            ),
          },
          {
            header: "Created",
            cell: (k) => <span title={formatDateTime(k.created_at)}>{fromNow(k.created_at)}</span>,
            className: "whitespace-nowrap text-muted-foreground",
          },
          {
            header: "",
            className: "w-0 text-right",
            cell: (k) => (
              <div className="flex items-center justify-end gap-1">
                {k.revoked_at && <StatusBadge status="cancelled" label="revoked" />}
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button variant="ghost" size="icon-sm" aria-label={`Actions for ${k.name}`}>
                      <MoreHorizontal />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem asChild>
                      <Link to={`/requests?key=${k.id}`}>
                        <List />
                        View requests
                      </Link>
                    </DropdownMenuItem>
                    {!k.revoked_at && (
                      <>
                        <DropdownMenuItem onSelect={() => setEditing(k)}>
                          <Pencil />
                          Edit
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem variant="destructive" onSelect={() => void revoke.run(k.id)}>
                          <Ban />
                          Revoke
                        </DropdownMenuItem>
                      </>
                    )}
                  </DropdownMenuContent>
                </DropdownMenu>
              </div>
            ),
          },
        ]}
      />
      <CreateKeyDialog open={adding} onOpenChange={setAdding} />
      {editing && <EditKeyDialog k={editing} onClose={() => setEditing(null)} />}
    </PageLayout>
  );
}

/** The key's own rate limits; "default" when it uses the gateway's. */
function Limits({ k }: { k: GatewayKey }) {
  const parts = [k.rpm != null && `${compact(k.rpm)} req/min`, k.tpm != null && `${compact(k.tpm)} tok/min`].filter(Boolean);
  if (!parts.length) return <span className="text-muted-foreground">default</span>;
  return <span>{parts.join(" · ")}</span>;
}

/** Spend this month, and how much of the budget it is. */
function Spend({ k }: { k: GatewayKey }) {
  if (!k.budget_usd_month) return <span className="tabular-nums">{usd(k.spend_usd_month)}</span>;
  const used = Math.min(k.spend_usd_month / k.budget_usd_month, 1);
  return (
    <div className="space-y-1" title={`${Math.round(used * 100)}% of the monthly budget`}>
      <p className="tabular-nums">
        {usd(k.spend_usd_month)} <span className="text-muted-foreground">of {usd(k.budget_usd_month)}</span>
      </p>
      <div className="h-1 w-full max-w-32 overflow-hidden rounded-full bg-muted">
        <div
          className={used >= 1 ? "h-full bg-destructive" : used >= 0.8 ? "h-full bg-warning" : "h-full bg-primary"}
          style={{ width: `${Math.max(used * 100, 2)}%` }}
        />
      </div>
    </div>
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
const settings = (v: Values) => ({
  name: v.name.trim(),
  models: v.models.split(",").map((s) => s.trim()).filter(Boolean),
  rpm: numberOrNull(v.rpm),
  tpm: numberOrNull(v.tpm),
  budget_usd_month: numberOrNull(v.budget),
});

/** The settings a key has, shared by the create and edit dialogs. */
function KeyFields() {
  return (
    <>
      <FormField name="name" label="Name">
        <Input placeholder="e.g. laptop, my-app" autoFocus autoComplete="off" />
      </FormField>
      <FormField
        name="models"
        label="Models it may use"
        hint="Comma separated: routes, models, provider/model or provider/*. Empty means all."
      >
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
    </>
  );
}

/** Change a key's settings. Apps keep using the same secret. */
function EditKeyDialog({ k, onClose }: { k: GatewayKey; onClose: () => void }) {
  const save = useAction((v: Values) => gw.updateKey(k.id, settings(v)), {
    success: "Key saved",
    errorTitle: "Could not save the key",
    fallback: "Unable to save the key",
    invalidate: [keys.keys],
    onSuccess: onClose,
  });
  const str = (n?: number) => (n == null ? "" : String(n));
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent size="md">
        <DialogHeader>
          <DialogTitle>Edit {k.name}</DialogTitle>
          <DialogDescription>Apps keep using the same key; changes apply within a second.</DialogDescription>
        </DialogHeader>
        <Form
          schema={schema}
          defaultValues={{
            name: k.name,
            models: (k.models ?? []).join(", "),
            rpm: str(k.rpm),
            tpm: str(k.tpm),
            budget: str(k.budget_usd_month),
          }}
          onSubmit={async (v) => {
            await save.run(v);
          }}
          className="space-y-4"
        >
          <KeyFields />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending && <Loader2 className="animate-spin" />}
              Save
            </Button>
          </DialogFooter>
        </Form>
      </DialogContent>
    </Dialog>
  );
}

/**
 * Create a key, then show it once with ready-to-paste snippets. The secret
 * is never shown again: the gateway keeps only its hash.
 */
function CreateKeyDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (o: boolean) => void }) {
  const { data: cfg } = useConfig();
  const [secret, setSecret] = useState<string | null>(null);
  const [logBodies, setLogBodies] = useState(false);
  const create = useAction(
    (v: Values) => gw.createKey({ ...settings(v), log_bodies: logBodies }),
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
            <DialogBody className="min-w-0 space-y-4">
              <CopyField value={secret} what="Key" />
              <ConnectAgents apiKey={secret} model={exampleModel(cfg)} />
              {exampleModel(cfg).includes("<model>") && (
                <Text variant="meta" className="block">
                  Replace &lt;model&gt; with one of the provider's model names, or add a model or
                  route to get a short name.
                </Text>
              )}
            </DialogBody>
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
              <KeyFields />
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
