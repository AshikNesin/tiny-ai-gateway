import { CopyButton } from "./copy";

/** A labelled block of text to paste somewhere else, with a copy button. */
export function Snippet({ label, text }: { label?: string; text: string }) {
  return (
    <div className="space-y-1.5">
      {label && <p className="text-xs font-medium text-muted-foreground">{label}</p>}
      <div className="relative rounded-xl border bg-muted/40">
        <pre className="overflow-x-auto p-3 pr-11 font-mono text-xs leading-relaxed whitespace-pre">
          {text}
        </pre>
        <CopyButton text={text} what={label ?? "Text"} className="absolute top-1.5 right-1.5" />
      </div>
    </div>
  );
}
