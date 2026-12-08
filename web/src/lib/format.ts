import dayjs from "dayjs";
import relativeTime from "dayjs/plugin/relativeTime";

dayjs.extend(relativeTime);

export const usd = (v: number | undefined) => `$${(v ?? 0).toFixed(4)}`;
export const num = (v: number | undefined) => (v ?? 0).toLocaleString();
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
  return names.get(id) ?? id;
}
