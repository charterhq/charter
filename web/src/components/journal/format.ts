import { locale, t } from "@/i18n";
import type { JournalRun, Step } from "@/lib/journal";

// Formats of the journal screen: money, tokens, durations, times.

export function money(v: number | null, unknown = false): string {
  if (v === null) return "–";
  const s = v === 0 ? "$0" : v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(3)}`;
  return unknown ? `${s}+` : s;
}

export function tokens(n: number | null | undefined): string {
  if (!n) return "";
  if (n < 1000) return String(n);
  return n < 999_950 ? `${(n / 1000).toFixed(1)}k` : `${(n / 1e6).toFixed(1)}M`;
}

// Short forms for a figure in a narrow cell: about three digits and one unit. The whole value goes
// to the hint beside it.
export const short = {
  count(n: number): string {
    if (n < 10_000) return String(n);
    const [v, unit] = n < 999_500 ? [n / 1e3, "k"] : n < 999.5e6 ? [n / 1e6, "M"] : [n / 1e9, "B"];
    return `${v.toFixed(v < 99.95 ? 1 : 0)}${unit}`;
  },
  money(v: number): string {
    if (v < 1) return money(v);
    if (v < 1000) return `$${v.toFixed(v < 99.995 ? 2 : 0)}`;
    return v < 10_000 ? `$${(v / 1000).toFixed(1)}k` : `$${short.count(v)}`;
  },
  seconds(ms: number): string {
    const s = ms / 1000, u = t().journal.unit;
    if (s < 1) return `${s.toFixed(2)} ${u.s}`;
    const [v, unit] = s < 59.95 ? [s, u.s] : s < 3597 ? [s / 60, u.m] : s < 86_220 ? [s / 3600, u.h] : [s / 86_400, u.d];
    return `${v.toFixed(v < 9.95 || unit !== u.s ? 1 : 0)} ${unit}`;
  },
};

export function seconds(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return "–";
  const s = ms / 1000, u = t().journal.unit;
  if (s < 1) return `${s.toFixed(2)} ${u.s}`;
  if (s < 60) return `${s.toFixed(1)} ${u.s}`;
  // two units at most, the larger ones past an hour: 19 h 45 m, not 1185 m 34 s
  const n = Math.floor(s);
  const [d, h, m] = [Math.floor(n / 86400), Math.floor((n % 86400) / 3600), Math.floor((n % 3600) / 60)];
  if (d) return `${d} ${u.d} ${h} ${u.h}`;
  if (h) return `${h} ${u.h} ${m} ${u.m}`;
  return `${m} ${u.m} ${n % 60} ${u.s}`;
}

export function stepMs(s: Step, now: number): number {
  const end = s.finished_at ? Date.parse(s.finished_at) : now;
  return Math.max(0, end - Date.parse(s.started_at));
}

export function runMs(r: JournalRun, now: number): number | null {
  if (r.duration_ms !== null) return r.duration_ms;
  return r.started_at ? Math.max(0, now - Date.parse(r.started_at)) : null;
}

// 24 hours in every language: a column of a log stays narrow and is compared by eye
const TIME = { hour: "2-digit", minute: "2-digit", hourCycle: "h23" } as const;
export const clock = (iso: string) => new Date(iso).toLocaleTimeString(locale(), TIME);
export const dayClock = (iso: string) => new Date(iso).toLocaleString(locale(), { ...TIME, day: "numeric", month: "short" });

export function when(iso: string): string {
  const d = new Date(iso);
  const today = new Date().toDateString() === d.toDateString();
  return today ? d.toLocaleTimeString(locale(), { ...TIME, second: "2-digit" }) : dayClock(iso);
}

export type Shown = "running" | Exclude<JournalRun["status"], "">;

// shown is the status a person reads: a run that is not done is running whatever it says.
export function shown(r: JournalRun): Shown {
  if (r.state !== "done") return "running";
  return r.status || "ok";
}

export const STATUS_TONE: Record<Shown, string> = {
  ok: "text-success",
  partial: "text-warning",
  failed: "text-destructive",
  invalid: "text-warning",
  budget_exceeded: "text-warning",
  skipped: "text-faint",
  suspended: "text-faint",
  cancelled: "text-faint",
  running: "text-info",
};
