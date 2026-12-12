import { useState } from "react";
import { Link } from "react-router-dom";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { ConnectAgents } from "@/components/ConnectAgents";
import { useConfig } from "@/lib/api";
import { exampleModel, modelChoices } from "@/lib/snippets";

/** What the snippets show in place of a key: the gateway keeps only hashes, so it has none to show. */
export const KEY_PLACEHOLDER = "<your-gateway-key>";

/**
 * Setup steps for coding agents and other apps. Snippets carry a key
 * placeholder the reader swaps for their own key (ADR-0030).
 */
export function Connect() {
  const { data: cfg } = useConfig();
  const [model, setModel] = useState<string | null>(null);
  const names = modelChoices(cfg);
  const shownModel = model ?? exampleModel(cfg);

  return (
    <PageLayout
      title="Connect"
      description="Point a coding agent or app at this gateway. Pick one, then copy each step."
      maxWidth="4xl"
      actions={
        <div className="flex items-center gap-2">
          <Label htmlFor="connect-model" className="text-muted-foreground">
            Model
          </Label>
          <Input
            id="connect-model"
            value={shownModel}
            onChange={(e) => setModel(e.target.value)}
            list="connect-models"
            autoComplete="off"
            spellCheck={false}
            className="w-64 font-mono text-xs"
          />
          <datalist id="connect-models">
            {names.map((n) => (
              <option key={n} value={n} />
            ))}
          </datalist>
        </div>
      }
    >
      <Text variant="meta" className="block">
        Replace <span className="font-mono">{KEY_PLACEHOLDER}</span> with a key from the{" "}
        <Link to="/settings/keys" className="text-primary hover:underline">
          Keys
        </Link>{" "}
        page.
      </Text>
      <ConnectAgents apiKey={KEY_PLACEHOLDER} model={shownModel} />
    </PageLayout>
  );
}
