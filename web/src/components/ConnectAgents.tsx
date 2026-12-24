import { useState } from "react";
import { ChevronDown, ChevronUp, ExternalLink, Search } from "lucide-react";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@groot/ui/input-group";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { Snippet } from "@/components/Snippet";
import { AGENTS, type AgentContext } from "@/lib/agents";
import { baseURL } from "@/lib/snippets";

/** How many tiles show before "Show more agents". */
const FOLDED = 6;

/**
 * Pick a coding agent or app, then follow its numbered steps. Every snippet
 * already holds this gateway's address, `apiKey` and `model`, so the steps
 * are copy and paste.
 */
export function ConnectAgents({
  apiKey,
  model,
  baseUrl,
  viaTailnet = false,
  keyless = false,
}: {
  apiKey: string;
  model: string;
  baseUrl?: string;
  viaTailnet?: boolean;
  keyless?: boolean;
}) {
  const [picked, setPicked] = useState(AGENTS[0].id);
  const [query, setQuery] = useState("");
  const [all, setAll] = useState(false);

  const q = query.trim().toLowerCase();
  const matches = q ? AGENTS.filter((a) => a.name.toLowerCase().includes(q)) : AGENTS;
  // Keep the picked agent visible even when it sits past the fold.
  const tiles =
    all || q
      ? matches
      : AGENTS.filter((a, i) => i < FOLDED || a.id === picked);
  const agent = AGENTS.find((a) => a.id === picked) ?? AGENTS[0];
  const ctx: AgentContext = { base: baseUrl ?? baseURL(), key: apiKey, model, viaTailnet, keyless };

  return (
    <div className="min-w-0 space-y-4">
      <InputGroup>
        <InputGroupAddon>
          <Search />
        </InputGroupAddon>
        <InputGroupInput
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Search agents and apps…"
          aria-label="Search agents and apps"
        />
      </InputGroup>

      <div className="space-y-2">
        <p className="text-xs font-medium text-muted-foreground">Agents and apps</p>
        {tiles.length === 0 ? (
          <Text variant="meta" className="block">
            Nothing matches. Pick "Other" for any app that speaks the OpenAI or Anthropic API.
          </Text>
        ) : (
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
            {tiles.map((a) => (
              <button
                key={a.id}
                type="button"
                onClick={() => setPicked(a.id)}
                aria-pressed={a.id === picked}
                className={cn(
                  "flex flex-col items-start gap-2 rounded-xl border p-3 text-left text-sm transition-colors hover:bg-muted/50",
                  a.id === picked && "border-primary bg-primary/5 text-primary hover:bg-primary/10",
                )}
              >
                <div className="flex w-full items-center justify-between gap-2">
                  <a.icon className="size-5 shrink-0" />
                  {a.badge && (
                    <span className="rounded-md bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                      {a.badge}
                    </span>
                  )}
                </div>
                <span className="font-medium">{a.name}</span>
              </button>
            ))}
          </div>
        )}
        {!q && AGENTS.length > FOLDED && (
          <button
            type="button"
            onClick={() => setAll(!all)}
            className="flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
          >
            {all ? <ChevronUp className="size-3.5" /> : <ChevronDown className="size-3.5" />}
            {all ? "Show fewer" : `Show ${AGENTS.length - FOLDED} more`}
          </button>
        )}
      </div>

      <ol className="divide-y border-t">
        {agent.steps(ctx).map((s, i) => (
          <li key={s.title} className="flex gap-4 py-4">
            <span className="w-5 shrink-0 pt-0.5 font-mono text-xs text-muted-foreground tabular-nums">
              {String(i + 1).padStart(2, "0")}
            </span>
            <div className="min-w-0 flex-1 space-y-2">
              <p className="text-sm font-medium">{s.title}</p>
              {s.body && <p className="text-sm text-muted-foreground [overflow-wrap:anywhere]">{s.body}</p>}
              {s.snippet && <Snippet label={s.snippet.label} text={s.snippet.text} maxLines={14} />}
              {s.link && (
                <a
                  href={s.link.href}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1 text-xs text-primary hover:underline"
                >
                  {s.link.label}
                  <ExternalLink className="size-3" />
                </a>
              )}
            </div>
          </li>
        ))}
      </ol>
    </div>
  );
}
