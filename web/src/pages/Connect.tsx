import { useState } from "react";
import { Link } from "react-router-dom";
import { Card, CardContent } from "@groot/ui/card";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { ConnectAgents } from "@/components/ConnectAgents";
import { useConfig } from "@/lib/api";
import { exampleModel } from "@/lib/snippets";

/** What the snippets show until a key is pasted. */
const KEY_PLACEHOLDER = "<your-gateway-key>";

/**
 * Setup steps for coding agents and other apps. The gateway keeps only a
 * hash of each key, so it cannot fill the real one in: the owner pastes it
 * here. It lives in this page's memory only, never in storage (ADR-0029).
 */
export function Connect() {
  const { data: cfg } = useConfig();
  const [key, setKey] = useState("");
  const [model, setModel] = useState<string | null>(null);
  const names = [...(cfg?.routes.map((r) => r.name) ?? []), ...(cfg?.models.map((m) => m.name) ?? [])];
  const shownModel = model ?? exampleModel(cfg);

  return (
    <PageLayout
      title="Connect"
      description="Point a coding agent or app at this gateway. Pick one, then copy each step."
      maxWidth="4xl"
    >
      <Card>
        <CardContent className="grid gap-4 sm:grid-cols-2">
          <div className="space-y-1.5">
            <Label htmlFor="connect-key">Gateway key</Label>
            <Input
              id="connect-key"
              value={key}
              onChange={(e) => setKey(e.target.value.trim())}
              placeholder="Paste a key to fill it in below"
              autoComplete="off"
              spellCheck={false}
              className="font-mono text-xs"
            />
            <Text variant="meta" className="block">
              Keys are shown once, when created. No key yet? <Link to="/keys?add=1" className="text-primary hover:underline">Create one</Link>.
            </Text>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="connect-model">Model</Label>
            <Input
              id="connect-model"
              value={shownModel}
              onChange={(e) => setModel(e.target.value)}
              list="connect-models"
              autoComplete="off"
              spellCheck={false}
              className="font-mono text-xs"
            />
            <datalist id="connect-models">
              {names.map((n) => (
                <option key={n} value={n} />
              ))}
            </datalist>
            <Text variant="meta" className="block">
              A route, a model, or any <span className="font-mono">provider/model</span> name.
            </Text>
          </div>
        </CardContent>
      </Card>
      <ConnectAgents apiKey={key || KEY_PLACEHOLDER} model={shownModel} />
    </PageLayout>
  );
}
