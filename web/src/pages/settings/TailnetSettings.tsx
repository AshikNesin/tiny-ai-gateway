import { useEffect, useState } from "react";
import { CircleCheck, CircleAlert, Loader2 } from "lucide-react";
import { Alert, AlertDescription } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@groot/ui/card";
import { Field } from "@groot/ui/form";
import { SkeletonCard } from "@groot/ui/loading-skeleton";
import { Textarea } from "@groot/ui/textarea";
import { Text } from "@groot/ui/typography";
import { useAction } from "@groot/shell/lib/feedback";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { configChanged, gw, useConfig, useKeys, useTailnetStatus } from "@/lib/api";
import type { TailnetSettings as TailnetFile } from "@/lib/types";

const OFF = "off";

/** One address or range per line (commas work too); blank lines are dropped. */
const lines = (v: string) =>
  v
    .split(/[\n,]/)
    .map((l) => l.trim())
    .filter(Boolean);

function draftOf(t: TailnetFile | undefined) {
  return { key: t?.key || OFF, allow: (t?.allow ?? []).join("\n"), deny: (t?.deny ?? []).join("\n") };
}

/** Is tailscaled answering? Keyless access cannot work without it. */
function DaemonStatus() {
  const { data } = useTailnetStatus();
  if (!data) return null;
  if (data.available) {
    return (
      <Text variant="meta" className="flex items-center gap-1.5">
        <CircleCheck className="size-4 text-success" />
        tailscaled answers: this gateway is in tailnet <span className="font-mono">{data.tailnet}</span>.
      </Text>
    );
  }
  return (
    <Alert>
      <CircleAlert className="text-warning" />
      <AlertDescription>
        tailscaled cannot be used{data.socket && <> on <code className="font-mono">{data.socket}</code></>} (not running, or not logged in), so keyless
        requests are refused. Run the gateway on a machine in your tailnet, or mount tailscaled's socket into its
        container and set TINY_AIGW_TAILSCALE_SOCKET. {data.error && <span className="break-all">({data.error})</span>}
      </AlertDescription>
    </Alert>
  );
}

function TailnetForm() {
  const { data: cfg, isLoading } = useConfig();
  const { data: keys } = useKeys();
  const [draft, setDraft] = useState<ReturnType<typeof draftOf> | null>(null);
  useEffect(() => {
    if (cfg) setDraft(draftOf(cfg.settings.tailnet));
  }, [cfg]);

  const save = useAction(
    (d: ReturnType<typeof draftOf>) =>
      gw.saveSettings(cfg!.version, {
        ...cfg!.settings,
        tailnet: { key: d.key === OFF ? undefined : d.key, allow: lines(d.allow), deny: lines(d.deny) },
      }),
    {
      success: "Tailnet access saved",
      errorTitle: "Could not save tailnet access",
      fallback: "Unable to save tailnet access",
      invalidate: [...configChanged, ["tailnet"]],
    },
  );

  if (isLoading || !cfg || !draft) return <SkeletonCard description />;
  const usable = (keys ?? []).filter((k) => !k.revoked_at);
  const options: [string, string][] = [
    [OFF, "Off: every request needs a key"],
    ...usable.map((k): [string, string] => [k.id, `Act as key ${k.name}`]),
  ];
  // A saved key that is revoked still shows, so the page does not hide it.
  if (draft.key !== OFF && !options.some(([v]) => v === draft.key)) {
    options.push([draft.key, `Key ${draft.key} (revoked or missing)`]);
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>Keyless access from your tailnet</CardTitle>
        <CardDescription>
          A request without a key is served when it comes straight from a machine in this gateway's tailnet. The gateway
          asks tailscaled which machine sent it, so a header cannot fake it. Machines shared in from other tailnets,
          and requests a proxy forwarded, still need a key. A keyless request acts as the key you pick: its models,
          limits and budget apply, and the request log names the machine.
        </CardDescription>
      </CardHeader>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void save.run(draft);
        }}
      >
        <CardContent className="space-y-4 pb-6">
          <DaemonStatus />
          {cfg.settings.tailnet?.key && !usable.some((k) => k.id === cfg.settings.tailnet?.key) && (
            <Alert>
              <CircleAlert className="text-warning" />
              <AlertDescription>The saved key is revoked or missing, so keyless requests are refused.</AlertDescription>
            </Alert>
          )}
          <Field label="Keyless requests" htmlFor="tailnet-key">
            <Choice id="tailnet-key" value={draft.key} onChange={(key) => setDraft({ ...draft, key })} options={options} />
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field
              label="Allow"
              htmlFor="tailnet-allow"
              description="Addresses or CIDR ranges, one per line. Empty: every machine in the tailnet."
            >
              <Textarea
                id="tailnet-allow"
                rows={4}
                className="font-mono text-xs"
                placeholder={"100.64.0.0/10\nfd7a:115c:a1e0::/48"}
                value={draft.allow}
                onChange={(e) => setDraft({ ...draft, allow: e.target.value })}
              />
            </Field>
            <Field
              label="Deny"
              htmlFor="tailnet-deny"
              description="Refused without a key even if allowed. Deny wins."
            >
              <Textarea
                id="tailnet-deny"
                rows={4}
                className="font-mono text-xs"
                placeholder="100.101.102.103"
                value={draft.deny}
                onChange={(e) => setDraft({ ...draft, deny: e.target.value })}
              />
            </Field>
          </div>
          <Text variant="meta">
            Apps name themselves with an <code className="font-mono">X-App-Name</code> header (OpenRouter's{" "}
            <code className="font-mono">X-Title</code> works too), which the
            request log shows next to the machine. Find a machine's address with{" "}
            <code className="font-mono">tailscale ip</code> on it.
          </Text>
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" disabled={save.isPending}>
            {save.isPending && <Loader2 className="animate-spin" />}
            Save
          </Button>
        </CardFooter>
      </form>
    </Card>
  );
}

/** Settings › Tailnet. */
export function TailnetPage() {
  return (
    <PageLayout
      title="Tailnet"
      description="Let your own machines call the gateway without a key, over Tailscale."
      maxWidth="4xl"
    >
      <TailnetForm />
    </PageLayout>
  );
}
