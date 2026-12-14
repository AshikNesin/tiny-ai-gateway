// The playground (ADR-0035): build an OpenAI Chat Completions request from
// what is on the page, send it to the admin API's playground route, and read
// the answer, streamed or whole. Also the same request as code to paste into
// an app, pointed at the gateway's own /v1.
import { adminToken, useAuthStore } from "@groot/shell/store/auth";
import { baseURL } from "./snippets";

export type Role = "user" | "assistant";

export interface PlaygroundMessage {
  id: string;
  role: Role;
  content: string;
  /** The model's reasoning, when the provider sends it. Shown, never sent back. */
  reasoning?: string;
}

/** Optional settings. An empty string means "not sent": the provider's default. */
export interface Params {
  temperature: string;
  max_tokens: string;
  top_p: string;
  reasoning_effort: string;
  /** Stop sequences, one per line. */
  stop: string;
  stream: boolean;
}

export const DEFAULT_PARAMS: Params = {
  temperature: "",
  max_tokens: "",
  top_p: "",
  reasoning_effort: "",
  stop: "",
  stream: true,
};

/** The request body, with only the settings that were set. */
export function buildRequest(model: string, system: string, messages: PlaygroundMessage[], p: Params) {
  const body: Record<string, unknown> = {
    model,
    messages: [
      ...(system.trim() ? [{ role: "system", content: system }] : []),
      ...messages.map((m) => ({ role: m.role, content: m.content })),
    ],
  };
  const num = (v: string) => (v.trim() === "" ? undefined : Number(v));
  if (num(p.temperature) !== undefined) body.temperature = num(p.temperature);
  if (num(p.max_tokens) !== undefined) body.max_completion_tokens = num(p.max_tokens);
  if (num(p.top_p) !== undefined) body.top_p = num(p.top_p);
  if (p.reasoning_effort) body.reasoning_effort = p.reasoning_effort;
  const stop = p.stop.split("\n").filter((s) => s !== "");
  if (stop.length) body.stop = stop;
  if (p.stream) {
    body.stream = true;
    body.stream_options = { include_usage: true };
  }
  return body;
}

export interface Usage {
  prompt_tokens?: number;
  completion_tokens?: number;
  completion_tokens_details?: { reasoning_tokens?: number };
}

/** What the page shows under the answer. */
export interface RunResult {
  requestId: string;
  /** Milliseconds from send to the first token; null when nothing arrived. */
  ttftMs: number | null;
  totalMs: number;
  usage?: Usage;
  finishReason?: string;
  error?: string;
}

type Json = Record<string, unknown>;

/** The error sentence in an OpenAI-shaped error body, or in the admin API's. */
function errorText(data: unknown): string | undefined {
  const e = (data as Json | undefined)?.error;
  if (typeof e === "string") return e;
  if (e && typeof (e as Json).message === "string") return (e as Json).message as string;
  return undefined;
}

/** What `error` is when the user pressed Stop. */
export const STOPPED = "Stopped";

/**
 * Send the request and report the answer as it arrives: onDelta gets each
 * piece of text and of reasoning. Resolves when the answer is complete, the
 * provider fails, or `signal` aborts (then `error` is STOPPED). `asKey` is a
 * key id to run as (its allowlist and limits apply); empty runs as the admin.
 */
export async function runChat(
  body: Record<string, unknown>,
  onDelta: (text: string, reasoning: string) => void,
  signal: AbortSignal,
  asKey = "",
): Promise<RunResult> {
  const start = performance.now();
  const result: RunResult = { requestId: "", ttftMs: null, totalMs: 0 };
  const first = () => {
    if (result.ttftMs === null) result.ttftMs = Math.round(performance.now() - start);
  };
  const done = () => {
    result.totalMs = Math.round(performance.now() - start);
    return result;
  };
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  const token = adminToken();
  if (token) headers.Authorization = `Bearer ${token}`;

  let res: Response;
  try {
    res = await fetch(`/admin/api/playground/chat${asKey ? `?key=${encodeURIComponent(asKey)}` : ""}`, {
      method: "POST",
      headers,
      body: JSON.stringify(body),
      signal,
    });
  } catch (e) {
    result.error = signal.aborted ? STOPPED : `Could not reach the gateway: ${String(e)}`;
    return done();
  }
  result.requestId = res.headers.get("X-Gateway-Request-Id") ?? "";
  if (!res.ok) {
    if (res.status === 401) useAuthStore.getState().clearAuth();
    const data = (await res.json().catch(() => undefined)) as unknown;
    result.error = `${res.status}: ${errorText(data) ?? res.statusText}`;
    return done();
  }

  try {
    if (!(res.headers.get("Content-Type") ?? "").includes("text/event-stream")) {
      // A whole answer in one JSON document.
      const data = (await res.json()) as Json;
      first();
      const choice = (data.choices as Json[] | undefined)?.[0];
      const msg = (choice?.message ?? {}) as Json;
      onDelta(String(msg.content ?? ""), String(msg.reasoning_content ?? msg.reasoning ?? ""));
      result.usage = data.usage as Usage | undefined;
      result.finishReason = choice?.finish_reason as string | undefined;
      return done();
    }
    await readEvents(res.body!, (data) => {
      if (data === "[DONE]") return;
      let chunk: Json;
      try {
        chunk = JSON.parse(data) as Json;
      } catch {
        return;
      }
      const err = errorText(chunk);
      if (err) {
        // An error after the stream began arrives in-band (DESIGN.md section 4).
        result.error = err;
        return;
      }
      if (chunk.usage) result.usage = chunk.usage as Usage;
      const choice = (chunk.choices as Json[] | undefined)?.[0];
      if (!choice) return;
      if (choice.finish_reason) result.finishReason = choice.finish_reason as string;
      const delta = (choice.delta ?? {}) as Json;
      const text = typeof delta.content === "string" ? delta.content : "";
      const r = delta.reasoning_content ?? delta.reasoning;
      const reasoning = typeof r === "string" ? r : "";
      if (text || reasoning) {
        first();
        onDelta(text, reasoning);
      }
    });
  } catch (e) {
    result.error = signal.aborted ? STOPPED : `The stream broke: ${String(e)}`;
  }
  return done();
}

/**
 * Read server-sent events and hand each event's data to onData. Events end
 * with a blank line; an event's data lines are joined with newlines
 * (learn/03-streaming-and-sse.md has the format).
 */
async function readEvents(stream: ReadableStream<Uint8Array>, onData: (data: string) => void) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  let data: string[] = [];
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    let nl: number;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).replace(/\r$/, "");
      buf = buf.slice(nl + 1);
      if (line === "") {
        if (data.length) onData(data.join("\n"));
        data = [];
      } else if (line.startsWith("data:")) {
        data.push(line.slice(5).replace(/^ /, ""));
      }
    }
  }
  if (data.length) onData(data.join("\n"));
}

export type CodeLang = "python" | "typescript" | "curl";

/** The same request as code an app would run, against the gateway's /v1. */
export function requestCode(lang: CodeLang, body: Record<string, unknown>, apiKey: string): string {
  const { stream_options: _streamOptions, ...rest } = body;
  const base = `${baseURL()}/v1`;
  if (lang === "curl") {
    const json = JSON.stringify(body, null, 2).replaceAll("'", "'\\''");
    return [
      `curl ${base}/chat/completions \\`,
      `  -H "Authorization: Bearer ${apiKey}" \\`,
      `  -H "Content-Type: application/json" \\`,
      `  -d '${json}'`,
    ].join("\n");
  }
  const stream = body.stream === true;
  if (lang === "python") {
    const args = Object.entries(rest)
      .map(([k, v]) => `    ${k}=${py(v, 1)},`)
      .join("\n");
    return [
      "from openai import OpenAI",
      "",
      `client = OpenAI(base_url="${base}", api_key="${apiKey}")`,
      "completion = client.chat.completions.create(",
      args,
      ")",
      "",
      stream
        ? 'for chunk in completion:\n    print(chunk.choices[0].delta.content or "", end="")'
        : "print(completion.choices[0].message.content)",
    ].join("\n");
  }
  const args = JSON.stringify(rest, null, 2).replace(/^/gm, "  ").trimStart();
  return [
    'import OpenAI from "openai";',
    "",
    `const client = new OpenAI({ baseURL: "${base}", apiKey: "${apiKey}" });`,
    `const completion = await client.chat.completions.create(${args});`,
    "",
    stream
      ? 'for await (const chunk of completion) {\n  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");\n}'
      : "console.log(completion.choices[0].message.content);",
  ].join("\n");
}

/** A JSON value as a Python literal, indented for its depth. */
function py(v: unknown, depth: number): string {
  const pad = "    ".repeat(depth);
  if (v === null || v === undefined) return "None";
  if (v === true) return "True";
  if (v === false) return "False";
  if (typeof v === "number" || typeof v === "string") return JSON.stringify(v);
  if (Array.isArray(v)) {
    if (!v.length) return "[]";
    return `[\n${v.map((x) => `${pad}    ${py(x, depth + 1)}`).join(",\n")}\n${pad}]`;
  }
  const entries = Object.entries(v as Json);
  if (!entries.length) return "{}";
  return `{\n${entries.map(([k, x]) => `${pad}    ${JSON.stringify(k)}: ${py(x, depth + 1)}`).join(",\n")}\n${pad}}`;
}
