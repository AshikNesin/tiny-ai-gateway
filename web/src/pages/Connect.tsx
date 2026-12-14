import { useState } from "react";
import { Link } from "react-router-dom";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { ConnectAgents } from "@/components/ConnectAgents";
import { useConfig } from "@/lib/api";
import { modelChoices, useExampleModel } from "@/lib/snippets";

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
  const example = useExampleModel();
  const shownModel = model ?? example;

  return (
    <PageLayout
      title="Connect"
      description="Point a coding agent or app at this gateway. Pick one, then copy each step."
      maxWidth="4xl"
      actions={
        // Full width on a phone, so the picker wraps below the title instead of squeezing it.
        <div className="flex w-[calc(100vw-2rem)] items-center gap-2 sm:w-auto">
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
            className="min-w-0 flex-1 font-mono text-xs sm:w-64 sm:flex-none"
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
        <Link to="/keys" className="text-primary hover:underline">
          Keys
        </Link>{" "}
        page.
      </Text>
      <ConnectAgents apiKey={KEY_PLACEHOLDER} model={shownModel} />
    </PageLayout>
  );
}
