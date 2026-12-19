// The search box on the Requests page: a tiny query language over the rows
// already loaded in the browser. A query is words separated by spaces, and a
// row must match every word:
//
//   glm                 any text field contains "glm"
//   model:glm-5         one field contains a value ("quotes" allow spaces)
//   status:error        status is a word (ok, error), a class (4xx) or a code
//   in>30000  ms<=500   a number field compared with a number
//   -provider:zai       a leading "-" (or NOT) turns a word around
//
// Time and key are not here: they go to the server (`since`, `key`), so the
// browser filters a list that is already the right window.

import type { RequestRow } from "./types";

export type FieldType = "string" | "number" | "boolean";

export interface Field {
  name: string;
  type: FieldType;
  help: string;
  /** The value(s) of the row this field reads. `names` maps key ids to key names. */
  get: (r: RequestRow, names: Map<string, string>) => string | number | boolean | string[];
}

export const FIELDS: Field[] = [
  { name: "model", type: "string", help: "Model or route the app asked for", get: (r) => r.route || r.path },
  { name: "upstream", type: "string", help: "Model name sent to the provider", get: (r) => r.upstream_model },
  { name: "provider", type: "string", help: "Provider that answered", get: (r) => r.provider },
  { name: "key", type: "string", help: "Gateway key name or id", get: (r, n) => [r.key_id, n.get(r.key_id) ?? ""] },
  { name: "app", type: "string", help: "X-App-Name the app sent", get: (r) => r.app },
  { name: "machine", type: "string", help: "Tailnet machine of a keyless call", get: (r) => r.client },
  { name: "status", type: "string", help: "ok, error, 2xx, 4xx, 5xx or a code like 429", get: (r) => String(r.status) },
  { name: "error", type: "string", help: "Error type or message", get: (r) => `${r.error_type} ${r.error_message}` },
  { name: "path", type: "string", help: "Path the app called", get: (r) => r.path },
  { name: "id", type: "string", help: "Request id", get: (r) => r.id },
  { name: "in", type: "number", help: "Input tokens", get: (r) => r.input_tokens },
  { name: "out", type: "number", help: "Output tokens", get: (r) => r.output_tokens },
  { name: "reasoning", type: "number", help: "Reasoning tokens", get: (r) => r.reasoning_tokens },
  { name: "cached", type: "number", help: "Cached input tokens", get: (r) => r.cached_tokens },
  { name: "ms", type: "number", help: "Total duration in milliseconds", get: (r) => r.total_ms },
  { name: "ttft", type: "number", help: "Time to first token in milliseconds", get: (r) => r.ttft_ms ?? 0 },
  { name: "cost", type: "number", help: "Cost in US dollars", get: (r) => r.cost_usd },
  { name: "tries", type: "number", help: "Attempts, counting retries and fallbacks", get: (r) => r.attempts },
  { name: "stream", type: "boolean", help: "The reply was streamed", get: (r) => r.stream },
  { name: "body", type: "boolean", help: "Prompt and reply are stored", get: (r) => !!r.has_body },
];

const byName = new Map(FIELDS.map((f) => [f.name, f]));

/** Ready-made queries, shown when the box is empty. */
export const QUICK_QUERIES: { label: string; query: string }[] = [
  { label: "Errors", query: "status:error" },
  { label: "Slow, over 10 s", query: "ms>10000" },
  { label: "Large prompts, over 32K tokens", query: "in>32000" },
  { label: "Retried or fell back", query: "tries>1" },
  { label: "With stored body", query: "body:true" },
];

type Op = ":" | ">" | "<" | ">=" | "<=" | "=";

/** One word of a query, read. */
export interface Term {
  not: boolean;
  /** Empty for a bare word, which looks in every text field. */
  field: string;
  op: Op;
  value: string;
}

/** Splits on spaces outside double quotes; the quotes themselves are dropped. */
export function words(q: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quoted = false;
  for (const ch of q) {
    if (ch === '"') quoted = !quoted;
    else if (ch === " " && !quoted) {
      if (cur) out.push(cur);
      cur = "";
    } else cur += ch;
  }
  if (cur) out.push(cur);
  return out;
}

/** Reads a query. Words with an unknown field are kept as bare words. */
export function parse(q: string): Term[] {
  const terms: Term[] = [];
  let not = false;
  for (let w of words(q)) {
    if (w === "NOT") {
      not = true;
      continue;
    }
    if (w.startsWith("-") && w.length > 1) {
      not = true;
      w = w.slice(1);
    }
    const m = /^([a-z]+)(>=|<=|:|>|<|=)(.*)$/.exec(w);
    if (m && byName.has(m[1]))
      terms.push({ not, field: m[1], op: m[2] as Op, value: m[3] });
    else terms.push({ not, field: "", op: ":", value: w });
    not = false;
  }
  return terms;
}

/** A status class (4xx) or an exact code (429). */
function matchStatus(status: number, s: string): boolean {
  if (/^[1-5]xx$/.test(s)) return Math.floor(status / 100) === Number(s[0]);
  return String(status) === s;
}

function matchTerm(t: Term, r: RequestRow, names: Map<string, string>): boolean {
  const v = t.value.toLowerCase();
  if (!t.field) {
    const hay = [r.route, r.path, r.provider, r.upstream_model, r.key_id, names.get(r.key_id) ?? "", r.app, r.client, r.error_type, r.error_message, r.id];
    return hay.some((h) => h.toLowerCase().includes(v));
  }
  const f = byName.get(t.field)!;
  if (t.field === "status" && t.op !== ">" && t.op !== "<" && t.op !== ">=" && t.op !== "<=") {
    // A truncated stream answered 200 but did not finish: it counts as an error.
    const bad = r.status >= 400 || r.stream_truncated;
    if (v === "error" || v === "failed") return bad;
    if (v === "ok" || v === "success") return !bad;
    return matchStatus(r.status, v);
  }
  const got = f.get(r, names);
  if (f.type === "boolean") return String(got) === (v === "" ? "true" : v);
  if (f.type === "number" || t.op !== ":") {
    const a = Number(got);
    const b = Number(t.value);
    if (Number.isNaN(b)) return false;
    switch (t.op) {
      case ">": return a > b;
      case "<": return a < b;
      case ">=": return a >= b;
      case "<=": return a <= b;
      default: return a === b;
    }
  }
  const vals = Array.isArray(got) ? got : [String(got)];
  return vals.some((x) => x.toLowerCase().includes(v));
}

/** Whether a row matches every term. */
export function matches(terms: Term[], r: RequestRow, names: Map<string, string>): boolean {
  return terms.every((t) => matchTerm(t, r, names) !== t.not);
}

/** A value as a query word, quoted when it holds a space. */
export function term(field: string, op: Op, value: string | number): string {
  const s = String(value);
  return `${field}${op}${/\s/.test(s) ? `"${s}"` : s}`;
}

/**
 * Adds a word to a query, replacing an earlier word on the same field and
 * operator (so clicking "> 466" then "> 900" does not stack up).
 */
export function addTerm(q: string, word: string): string {
  const [added] = parse(word);
  const kept = words(q).filter((w) => {
    const [t] = parse(w);
    return !(t && added && t.field && t.field === added.field && t.op === added.op && t.not === added.not);
  });
  return [...kept.map(requote), word].join(" ");
}

/** Puts back the quotes `words` took off a word with a space in it. */
function requote(w: string): string {
  if (!/\s/.test(w)) return w;
  const m = /^(-?[a-z]+(?:>=|<=|:|>|<|=))(.*)$/.exec(w);
  return m ? `${m[1]}"${m[2]}"` : `"${w}"`;
}
