import { useState } from "react";
import { ChevronDown, ChevronUp } from "lucide-react";
import { CopyButton } from "./copy";

/**
 * A labelled block of text to paste somewhere else, with a copy button.
 * Past `maxLines` lines the rest is folded away; copy always takes all of it.
 */
export function Snippet({ label, text, maxLines }: { label?: string; text: string; maxLines?: number }) {
  const [open, setOpen] = useState(false);
  const lines = text.split("\n");
  const hidden = maxLines && !open ? lines.length - maxLines : 0;
  const shown = hidden > 0 ? lines.slice(0, maxLines).join("\n") : text;
  return (
    <div className="space-y-1.5">
      {label && <p className="text-xs font-medium text-muted-foreground">{label}</p>}
      <div className="relative rounded-xl border bg-muted/40">
        <pre className="overflow-x-auto p-3 pr-11 font-mono text-xs leading-relaxed whitespace-pre">
          {shown}
        </pre>
        <CopyButton text={text} what={label ?? "Text"} className="absolute top-1.5 right-1.5" />
        {(hidden > 0 || open) && (
          <button
            type="button"
            onClick={() => setOpen(!open)}
            className="flex w-full items-center justify-center gap-1 border-t py-1.5 text-xs text-muted-foreground hover:text-foreground"
          >
            {open ? <ChevronUp className="size-3.5" /> : <ChevronDown className="size-3.5" />}
            {open ? "Show fewer lines" : `Show ${hidden} more line${hidden === 1 ? "" : "s"}`}
          </button>
        )}
      </div>
    </div>
  );
}
