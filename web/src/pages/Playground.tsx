import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { ArrowUpRight, Plus, RotateCcw, Square, X } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Checkbox } from "@groot/ui/checkbox";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@groot/ui/tabs";
import { Textarea } from "@groot/ui/textarea";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { Snippet } from "@/components/Snippet";
import { KEY_PLACEHOLDER } from "@/pages/Connect";
import { useConfig, useKeys } from "@/lib/api";
import { keyAllows } from "@/lib/allowlist";
import { modelChoices } from "@/lib/snippets";
import {
  buildRequest,
  DEFAULT_PARAMS,
  requestCode,
  runChat,
  STOPPED,
  type CodeLang,
  type Params,
  type PlaygroundMessage,
  type Role,
  type RunResult,
} from "@/lib/playground";

/** Where the page keeps its work between visits: this browser only. */
const STORE = "tiny-aigw.playground";

interface Saved {
  model: string;
  /** The key id to run as; empty is the admin (no allowlist or limits). */
  asKey: string;
  system: string;
  messages: PlaygroundMessage[];
  params: Params;
}

let nextId = 0;
const newId = () => `m${Date.now().toString(36)}${nextId++}`;
const blank = (role: Role = "user"): PlaygroundMessage => ({ id: newId(), role, content: "" });

function load(): Partial<Saved> {
  try {
    return JSON.parse(localStorage.getItem(STORE) ?? "{}") as Partial<Saved>;
  } catch {
    return {};
  }
}

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

/**
 * Try a model by hand: write a conversation, send it through the gateway,
 * watch the answer stream in (ADR-0035). The request takes the same path an
 * app's would and shows up on the Requests page; the Code tab is the same
 * request for an app to send.
 */
export function Playground() {
  const { data: cfg } = useConfig();
  const names = useMemo(() => modelChoices(cfg), [cfg]);
  const [saved] = useState(load);
  const [model, setModel] = useState(saved.model ?? "");
  const [asKey, setAsKey] = useState(saved.asKey ?? "");
  const { data: gatewayKeys } = useKeys();
  const liveKeys = useMemo(() => (gatewayKeys ?? []).filter((k) => !k.revoked_at), [gatewayKeys]);
  // Sending as a key: names outside its allowlist stay listed, but last and marked.
  const asKeyRow = liveKeys.find((k) => k.id === asKey);
  const allows = useCallback((n: string) => keyAllows(cfg, asKeyRow?.models ?? null, n), [cfg, asKeyRow]);
  const modelOptions = useMemo(
    () => [...names.filter(allows), ...names.filter((n) => !allows(n))],
    [names, allows],
  );
  const [system, setSystem] = useState(saved.system ?? "");
  const [messages, setMessages] = useState<PlaygroundMessage[]>(
    saved.messages?.length ? saved.messages : [blank()],
  );
  const [params, setParams] = useState<Params>({ ...DEFAULT_PARAMS, ...saved.params });
  const [lang, setLang] = useState<CodeLang>("python");
  const [running, setRunning] = useState(false);
  const [result, setResult] = useState<RunResult | null>(null);
  const abort = useRef<AbortController | null>(null);
  const focusId = useRef<string | null>(null);

  // A fresh install: start on the first model that works.
  useEffect(() => {
    if (!model && names[0]) setModel(names[0]);
  }, [model, names]);

  useEffect(() => {
    try {
      localStorage.setItem(STORE, JSON.stringify({ model, asKey, system, messages, params } satisfies Saved));
    } catch {
      // Private window or storage full: the page still works, it just forgets.
    }
  }, [model, asKey, system, messages, params]);

  // Stop a running request when the page goes away.
  useEffect(() => () => abort.current?.abort(), []);

  const sent = useMemo(() => messages.filter((m) => m.content.trim() !== ""), [messages]);
  const body = useMemo(() => buildRequest(model, system, sent, params), [model, system, sent, params]);
  const code = useMemo(() => requestCode(lang, body, KEY_PLACEHOLDER), [lang, body]);
  const canSend = !running && model.trim() !== "" && sent.length > 0;

  const submit = useCallback(async () => {
    if (!canSend) return;
    const reply: PlaygroundMessage = { ...blank("assistant"), reasoning: "" };
    setMessages([...sent, reply]);
    setResult(null);
    setRunning(true);
    const ctl = new AbortController();
    abort.current = ctl;
    const res = await runChat(
      body,
      (text, reasoning) =>
        setMessages((ms) =>
          ms.map((m) =>
            m.id === reply.id
              ? { ...m, content: m.content + text, reasoning: (m.reasoning ?? "") + reasoning }
              : m,
          ),
        ),
      ctl.signal,
      // A key revoked since it was picked: fall back to the admin.
      liveKeys.some((k) => k.id === asKey) ? asKey : "",
    );
    abort.current = null;
    setRunning(false);
    setResult(res);
    if (res.error && res.error !== STOPPED) {
      // A failed answer is not part of the conversation: drop it and leave
      // the conversation as it was, so Retry sends exactly the same thing.
      setMessages((ms) => ms.filter((m) => m.id !== reply.id));
      return;
    }
    const next = blank();
    focusId.current = next.id;
    setMessages((ms) => [
      // An answer that never started is not part of the conversation.
      ...ms.filter((m) => m.id !== reply.id || m.content !== "" || m.reasoning !== ""),
      next,
    ]);
  }, [asKey, body, canSend, liveKeys, sent]);

  // ⌘↵ (Ctrl+Enter elsewhere) sends from anywhere on the page.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        void submit();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [submit]);

  const update = (id: string, change: Partial<PlaygroundMessage>) =>
    setMessages((ms) => ms.map((m) => (m.id === id ? { ...m, ...change } : m)));
  const add = () => {
    const last = messages[messages.length - 1];
    const m = blank(last?.role === "user" ? "assistant" : "user");
    focusId.current = m.id;
    setMessages([...messages, m]);
  };
  const clear = () => {
    const m = blank();
    focusId.current = m.id;
    setMessages([m]);
    setResult(null);
  };
  const setParam = <K extends keyof Params>(k: K, v: Params[K]) => setParams((p) => ({ ...p, [k]: v }));

  return (
    <PageLayout
      title="Playground"
      description="Send a conversation to any model through the gateway and watch the answer arrive."
      maxWidth="7xl"
      actions={
        // Full width on a phone, so the controls wrap below the title instead of squeezing it.
        <div className="flex w-[calc(100vw-2rem)] flex-wrap items-center gap-2 sm:w-auto">
          <Label htmlFor="playground-as" className="text-muted-foreground">
            As key
          </Label>
          <Choice
            id="playground-as"
            value={liveKeys.some((k) => k.id === asKey) ? asKey : "admin"}
            onChange={(v) => setAsKey(v === "admin" ? "" : v)}
            options={[["admin", "admin (no limits)"], ...liveKeys.map((k): [string, string] => [k.id, k.name])]}
            className="w-44"
          />
          <Label htmlFor="playground-model" className="text-muted-foreground">
            Model
          </Label>
          <Input
            id="playground-model"
            value={model}
            onChange={(e) => setModel(e.target.value)}
            list="playground-models"
            placeholder="provider/model"
            autoComplete="off"
            spellCheck={false}
            className="w-full font-mono text-xs sm:w-72"
          />
          <datalist id="playground-models">
            {modelOptions.map((n) => (
              <option key={n} value={n} label={allows(n) ? undefined : `not allowed for ${asKeyRow?.name}`} />
            ))}
          </datalist>
        </div>
      }
    >
      {asKeyRow && model.trim() !== "" && !allows(model.trim()) && (
        <p className="text-sm text-warning">
          The key {asKeyRow.name} may not use {model.trim()}: the gateway will refuse it. Pick another
          model, or add this one to the key's allowlist on the{" "}
          <Link to="/keys" className="text-primary hover:underline">
            Keys
          </Link>{" "}
          page.
        </p>
      )}
      <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_380px]">
        <section className="flex min-h-[60dvh] flex-col rounded-2xl border bg-card">
          <div className="flex gap-4 border-b px-4 py-3">
            <span className="w-20 shrink-0 pt-2 text-xs font-medium tracking-wide text-muted-foreground uppercase">
              System
            </span>
            <MessageText
              value={system}
              onChange={setSystem}
              placeholder="Enter system message (optional)"
            />
          </div>
          <div className="flex-1 space-y-1 p-2">
            {messages.map((m) => (
              <MessageRow
                key={m.id}
                message={m}
                streaming={running && m === messages[messages.length - 1] && m.role === "assistant"}
                autoFocus={focusId.current === m.id}
                onChange={(change) => update(m.id, change)}
                onRemove={messages.length > 1 ? () => setMessages(messages.filter((x) => x.id !== m.id)) : undefined}
              />
            ))}
          </div>
          {result && <ResultLine result={result} onRetry={canSend ? () => void submit() : undefined} />}
          <div className="flex items-center gap-2 border-t p-3">
            <Button variant="outline" size="icon" onClick={add} disabled={running} aria-label="Add message">
              <Plus />
            </Button>
            <Button variant="ghost" onClick={clear} disabled={running}>
              Clear
            </Button>
            <div className="flex-1" />
            {running ? (
              <Button variant="secondary" onClick={() => abort.current?.abort()}>
                <Square className="fill-current" /> Stop
              </Button>
            ) : (
              <Button onClick={() => void submit()} disabled={!canSend}>
                Submit
                <kbd className="ml-1 font-sans text-xs opacity-70">{isMac ? "⌘ ↵" : "Ctrl ↵"}</kbd>
              </Button>
            )}
          </div>
        </section>

        <aside className="min-w-0">
          <Tabs defaultValue="params">
            <TabsList>
              <TabsTrigger value="params">Parameters</TabsTrigger>
              <TabsTrigger value="code">Code</TabsTrigger>
            </TabsList>
            <TabsContent value="params" className="space-y-4 rounded-2xl border bg-card p-4">
              <p className="text-xs text-muted-foreground">Leave a field empty to use the provider's default.</p>
              <NumberField
                id="pg-temperature"
                label="Temperature"
                value={params.temperature}
                onChange={(v) => setParam("temperature", v)}
                step={0.1}
                min={0}
                max={2}
              />
              <NumberField
                id="pg-max-tokens"
                label="Max completion tokens"
                value={params.max_tokens}
                onChange={(v) => setParam("max_tokens", v)}
                step={1}
                min={1}
              />
              <NumberField
                id="pg-top-p"
                label="Top P"
                value={params.top_p}
                onChange={(v) => setParam("top_p", v)}
                step={0.05}
                min={0}
                max={1}
              />
              <div className="space-y-1.5">
                <Label htmlFor="pg-effort">Reasoning effort</Label>
                <Choice
                  id="pg-effort"
                  value={params.reasoning_effort || "default"}
                  onChange={(v) => setParam("reasoning_effort", v === "default" ? "" : v)}
                  options={[["default", "Default"], "minimal", "low", "medium", "high"]}
                  className="w-full"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="pg-stop">Stop sequences</Label>
                <Textarea
                  id="pg-stop"
                  value={params.stop}
                  onChange={(e) => setParam("stop", e.target.value)}
                  placeholder="One per line"
                  className="min-h-0 font-mono text-xs"
                  rows={2}
                />
              </div>
              <div className="flex items-center gap-2">
                <Checkbox
                  id="pg-stream"
                  checked={params.stream}
                  onCheckedChange={(v) => setParam("stream", v === true)}
                />
                <Label htmlFor="pg-stream">Stream the answer</Label>
              </div>
            </TabsContent>
            <TabsContent value="code" className="space-y-3">
              <Choice
                value={lang}
                onChange={(v) => setLang(v as CodeLang)}
                options={[
                  ["python", "Python"],
                  ["typescript", "TypeScript"],
                  ["curl", "curl"],
                ]}
                label="Language"
                className="w-40"
              />
              <Snippet text={code} />
              <p className="text-xs text-muted-foreground">
                Replace <span className="font-mono">{KEY_PLACEHOLDER}</span> with a key from the{" "}
                <Link to="/keys" className="text-primary hover:underline">
                  Keys
                </Link>{" "}
                page.
              </p>
            </TabsContent>
          </Tabs>
        </aside>
      </div>
    </PageLayout>
  );
}

/** A borderless textarea that grows with its text. */
function MessageText({
  value,
  onChange,
  placeholder,
  autoFocus,
  readOnly,
}: {
  value: string;
  onChange: (v: string) => void;
  placeholder?: string;
  autoFocus?: boolean;
  readOnly?: boolean;
}) {
  return (
    <Textarea
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder={placeholder}
      autoFocus={autoFocus}
      readOnly={readOnly}
      className="min-h-9 resize-none rounded-lg border-0 bg-transparent px-0 py-2 shadow-none focus-visible:ring-0 dark:bg-transparent"
    />
  );
}

function MessageRow({
  message: m,
  streaming,
  autoFocus,
  onChange,
  onRemove,
}: {
  message: PlaygroundMessage;
  streaming: boolean;
  autoFocus: boolean;
  onChange: (change: Partial<PlaygroundMessage>) => void;
  onRemove?: () => void;
}) {
  return (
    <div className="group flex gap-4 rounded-xl px-2 py-1 hover:bg-muted/40 focus-within:bg-muted/40">
      <button
        type="button"
        onClick={() => onChange({ role: m.role === "user" ? "assistant" : "user" })}
        disabled={streaming}
        title="Switch between user and assistant"
        className="w-20 shrink-0 self-start rounded-md pt-2 text-left text-xs font-medium tracking-wide text-muted-foreground uppercase hover:text-foreground"
      >
        {m.role}
      </button>
      <div className="min-w-0 flex-1">
        {m.reasoning && (
          <details className="mt-2 text-xs text-muted-foreground" open={streaming && !m.content}>
            <summary className="cursor-pointer select-none">Reasoning</summary>
            <p className="mt-1 border-l-2 pl-3 whitespace-pre-wrap">{m.reasoning}</p>
          </details>
        )}
        <MessageText
          value={m.content}
          onChange={(content) => onChange({ content })}
          placeholder={streaming ? "Waiting for the first token…" : `Enter ${m.role} message…`}
          autoFocus={autoFocus}
          readOnly={streaming}
        />
      </div>
      {onRemove && !streaming && (
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={onRemove}
          aria-label="Remove message"
          className="mt-1 opacity-0 group-focus-within:opacity-100 group-hover:opacity-100"
        >
          <X />
        </Button>
      )}
    </div>
  );
}

function NumberField({
  id,
  label,
  value,
  onChange,
  ...rest
}: {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  step: number;
  min?: number;
  max?: number;
}) {
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        type="number"
        inputMode="decimal"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder="Default"
        {...rest}
      />
    </div>
  );
}

const ms = (n: number) => (n < 1000 ? `${n} ms` : `${(n / 1000).toFixed(1)} s`);

/** Timing, tokens and a link to the request's row, or what went wrong (with Retry). */
function ResultLine({ result: r, onRetry }: { result: RunResult; onRetry?: () => void }) {
  const failed = !!r.error && r.error !== STOPPED;
  const u = r.usage;
  const reasoning = u?.completion_tokens_details?.reasoning_tokens;
  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-x-4 gap-y-1 border-t px-4 py-2 text-xs text-muted-foreground",
        failed && "text-destructive",
      )}
    >
      {r.error && <span className="min-w-0 break-words">{r.error}</span>}
      {failed && onRetry && (
        <Button variant="outline" size="sm" className="h-7" onClick={onRetry}>
          <RotateCcw /> Retry
        </Button>
      )}
      {r.ttftMs !== null && <span>First token {ms(r.ttftMs)}</span>}
      <span>Total {ms(r.totalMs)}</span>
      {u && (
        <span>
          {u.prompt_tokens ?? 0} in · {u.completion_tokens ?? 0} out
          {reasoning ? ` (${reasoning} reasoning)` : ""}
        </span>
      )}
      {r.finishReason && r.finishReason !== "stop" && <span>Finished: {r.finishReason}</span>}
      {r.requestId && (
        <Link
          to={`/requests?id=${encodeURIComponent(r.requestId)}`}
          className="ml-auto inline-flex items-center gap-0.5 text-primary hover:underline"
        >
          View request <ArrowUpRight className="size-3" />
        </Link>
      )}
    </div>
  );
}
