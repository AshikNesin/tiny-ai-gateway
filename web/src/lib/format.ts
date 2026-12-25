import dayjs from "dayjs";
import relativeTime from "dayjs/plugin/relativeTime";

dayjs.extend(relativeTime);

/**
 * Dollars: whole cents from $1 up, four places below it (a request often
 * costs a fraction of a cent), and "$0" for nothing at all.
 */
export function usd(v: number | undefined): string {
  const n = v ?? 0;
  if (n === 0) return "$0";
  if (Math.abs(n) >= 1) return `$${n.toFixed(2)}`;
  if (Math.abs(n) < 0.0001) return "<$0.0001";
  return `$${n.toFixed(4)}`;
}
export const num = (v: number | undefined) => (v ?? 0).toLocaleString();

/** "1 model", "3 models": a count with its noun. */
export const plural = (n: number, one: string, many = `${one}s`) => `${num(n)} ${n === 1 ? one : many}`;

/** A cost, or "–" when nothing was priced: $0 would claim it was free. */
export const costText = (v: number | undefined) => (v ? usd(v) : "–");

/** Milliseconds as a number for a table: "<1" for a request faster than a millisecond. */
export const msNum = (v: number | null | undefined) => (v != null && v < 1 ? "<1" : num(Math.round(v ?? 0)));

/** "GMT+5:30": the browser's offset, shown once in a heading rather than on every row. */
export const zone =
  new Intl.DateTimeFormat("en", { timeZoneName: "shortOffset" })
    .formatToParts(new Date())
    .find((p) => p.type === "timeZoneName")?.value ?? "";

const compactFormat = new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 });
/** A count for a busy table: 950, 75.0K, 1.2M. The full number belongs in a title. */
export const compact = (v: number | undefined) => compactFormat.format(v ?? 0);

/** A duration: "850 ms" under a second, "1.2 s" above. */
export function ms(v: number | null | undefined): string {
  if (v == null) return "";
  if (v < 1) return "<1 ms";
  if (v < 1000) return `${Math.round(v)} ms`;
  return `${(v / 1000).toFixed(v < 10_000 ? 1 : 0)} s`;
}
export const fromNow = (iso: string) => dayjs(iso).fromNow();
export const formatDateTime = (iso: string) => dayjs(iso).format("MMM D, YYYY HH:mm:ss");

/** A timestamp for a busy table: the time today, else the date and time. */
export function shortTime(iso: string): string {
  const d = dayjs(iso);
  return d.isSame(dayjs(), "day") ? d.format("HH:mm:ss") : d.format("MMM D HH:mm");
}

/** The name a key id is shown with; "admin" is the Test button on the Models page. */
export function keyLabel(id: string, names: Map<string, string>): string {
  if (id === "admin") return "admin page (Test)";
  if (id === "tailnet") return "Tailnet (no key)";
  return names.get(id) ?? id;
}

/** Where a request's cost came from (ADR-0027), in words. */
export const priceNote: Record<string, string> = {
  config: "price from the model's configuration",
  provider: "cost reported by the provider",
  "models.dev": "list price from models.dev",
  plan: "covered by your agent plan; not billed per token",
  none: "no price known; add one on the Models page",
};
