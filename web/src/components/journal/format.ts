import { formatDateTime, locale } from "@/i18n";
import type { JournalRun, Step } from "@/lib/journal";

// Formats of the journal screen: money, tokens, durations, times.

export function money(v: number | null, unknown = false): string {
  if (v === null) return "–";
  const s = v === 0 ? "$0" : v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(3)}`;
  return unknown ? `${s}+` : s;
}

export function tokens(n: number | null | undefined): string {
  if (!n) return "";
  return n < 1000 ? String(n) : `${(n / 1000).toFixed(1)}k`;
}

export function seconds(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return "–";
  const s = ms / 1000;
  if (s < 1) return `${s.toFixed(2)} s`;
  if (s < 60) return `${s.toFixed(1)} s`;
  // two units at most, the larger ones past an hour: 19 h 45 m, not 1185 m 34 s
  const t = Math.floor(s);
  const [d, h, m] = [Math.floor(t / 86400), Math.floor((t % 86400) / 3600), Math.floor((t % 3600) / 60)];
  if (d) return `${d} d ${h} h`;
  if (h) return `${h} h ${m} m`;
  return `${m} m ${t % 60} s`;
}

export function stepMs(s: Step, now: number): number {
  const end = s.finished_at ? Date.parse(s.finished_at) : now;
  return Math.max(0, end - Date.parse(s.started_at));
}

export function runMs(r: JournalRun, now: number): number | null {
  if (r.duration_ms !== null) return r.duration_ms;
  return r.started_at ? Math.max(0, now - Date.parse(r.started_at)) : null;
}

export function when(iso: string): string {
  const d = new Date(iso);
  const today = new Date().toDateString() === d.toDateString();
  return today ? d.toLocaleTimeString(locale(), { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : formatDateTime(iso);
}

export type Shown = "running" | Exclude<JournalRun["status"], "">;

// shown is the status a person reads: a run that is not done is running whatever it says.
export function shown(r: JournalRun): Shown {
  if (r.state !== "done") return "running";
  return r.status || "ok";
}

export const STATUS_TONE: Record<Shown, string> = {
  ok: "text-success",
  failed: "text-destructive",
  invalid: "text-warning",
  budget_exceeded: "text-warning",
  skipped: "text-faint",
  suspended: "text-faint",
  cancelled: "text-faint",
  running: "text-info",
};
