import { useT } from "@/i18n";
import type { Numbers, Stats } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { money, seconds, tokens } from "./format";

// The numbers of the window with their change to the window of the same length before it. The change
// shows only past 5% and with a window before that had runs; its color says whether it is better.
// The numbers of the benefit come with the results of runs (a later slice).

const THRESHOLD = 0.05;

type Better = "up" | "down" | null;
type Cell = { key: string; label: string; value: string; now: number | null; before: number | null; better: Better; note?: string };

const share = (n: number, of: number) => (of > 0 ? n / of : null);
const percent = (v: number | null) => (v === null ? "–" : `${(v * 100).toFixed(v >= 0.995 || v < 0.1 ? 1 : 0)}%`);

// change is the relative change shown, or null when it is not.
export function change(now: number | null, before: number | null): number | null {
  if (now === null || before === null || before === 0) return null;
  const d = (now - before) / Math.abs(before);
  return Math.abs(d) < THRESHOLD ? null : d;
}

function cells(w: Numbers, p: Numbers, t: ReturnType<typeof useT>): Cell[] {
  const s = t.journal.stats;
  const ok = share(w.ok, w.finished), okBefore = p.runs ? share(p.ok, p.finished) : null;
  const stuck = share(w.stuck, w.runs), stuckBefore = p.runs ? share(p.stuck, p.runs) : null;
  const has = p.runs > 0;
  return [
    { key: "runs", label: s.runs, value: String(w.runs), now: w.runs, before: has ? p.runs : null, better: null },
    { key: "ok", label: s.success, value: percent(ok), now: ok, before: okBefore, better: "up" },
    { key: "p50", label: s.p50, value: w.finished ? seconds(w.p50_ms) : "–", now: w.finished ? w.p50_ms : null, before: p.finished ? p.p50_ms : null, better: "down" },
    { key: "p95", label: s.p95, value: w.finished ? seconds(w.p95_ms) : "–", now: w.finished ? w.p95_ms : null, before: p.finished ? p.p95_ms : null, better: "down" },
    { key: "tokens", label: s.tokens, value: tokens(w.tokens_in + w.tokens_out) || "0", now: w.tokens_in + w.tokens_out, before: has ? p.tokens_in + p.tokens_out : null, better: null },
    {
      key: "cost",
      label: s.cost,
      value: money(w.cost),
      now: w.cost,
      before: has ? p.cost : null,
      better: "down",
      note: w.cost_unknown_runs ? s.costUnknown(w.cost_unknown_runs) : undefined,
    },
    { key: "stuck", label: s.stuck, value: percent(stuck), now: stuck, before: stuckBefore, better: "down", note: w.stuck ? String(w.stuck) : undefined },
  ];
}

export function StatStrip({ stats, windowDays }: { stats?: Stats; windowDays: number }) {
  const t = useT();
  const s = t.journal.stats;
  if (!stats) return <div className="h-[74px] rounded-xl border bg-card shadow-panel" aria-busy="true" aria-label={s.title} />;
  const list = cells(stats.window, stats.previous, t);
  const beyond = stats.retention_days > 0 && windowDays > stats.retention_days;
  return (
    <section aria-label={s.title} className="space-y-1.5">
      <div className="no-scrollbar flex overflow-x-auto rounded-xl border bg-card shadow-panel">
        {list.map((c, i) => {
          const d = change(c.now, c.before);
          const good = d === null || c.better === null ? null : (d > 0) === (c.better === "up");
          return (
            <div key={c.key} className={cn("min-w-[112px] flex-1 px-3 py-2.5", i > 0 && "border-l")}>
              <div className="truncate text-[11px] text-faint">{c.label}</div>
              <div className="mt-0.5 flex items-baseline gap-1.5">
                <span className="whitespace-nowrap text-[17px] font-semibold tabular-nums">{c.value}</span>
                {d !== null && (
                  <span
                    title={s.vsBefore}
                    className={cn(
                      "rounded-full px-1.5 text-[11px] tabular-nums",
                      good === null ? "bg-surface text-muted-foreground" : good ? "bg-success/12 text-success" : "bg-destructive/12 text-destructive",
                    )}
                  >
                    {d > 0 ? "+" : "−"}
                    {Math.round(Math.abs(d) * 100)}%
                  </span>
                )}
              </div>
              {/* the line under the value is always there: a note that comes and goes must not resize the strip */}
              <div className="h-4 truncate text-[11px] text-faint">{c.note}</div>
            </div>
          );
        })}
      </div>
      {beyond && <div className="text-[12px] text-faint">{s.retention(stats.retention_days)}</div>}
    </section>
  );
}
