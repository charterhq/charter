import { Tooltip } from "@/components/arc/tooltip/tooltip";
import { locale, useT } from "@/i18n";
import type { Numbers, Stats } from "@/lib/journal";
import { fadeX } from "@/lib/scroll-fade";
import { cn } from "@/lib/utils";
import { seconds, short } from "./format";

// The numbers of the window with their change to the window of the same length before it. The change
// shows only past 5% and with a window before that had runs; its color says whether it is better.
// The numbers of the benefit come with the results of runs (a later slice).

const THRESHOLD = 0.05;
const MIN_BASE = 20; // a share of fewer runs with results is noise: it and its change are hidden

type Better = "up" | "down" | null;
type Cell = { key: string; label: string; value: string; now: number | null; before: number | null; better: Better; exact: (v: number) => string; note?: string; hint?: string };

// The strip shows a figure in its short form; the hint of a cell has it whole, with the one before.
const count = (v: number) => v.toLocaleString(locale());
const dollars = (v: number) => `$${v.toFixed(v < 1 ? 4 : 2)}`;
const exactPercent = (v: number) => `${(v * 100).toFixed(1)}%`;

const share = (n: number, of: number) => (of > 0 ? n / of : null);
const percent = (v: number | null) => (v === null ? "–" : `${(v * 100).toFixed(v >= 0.995 || v < 0.1 ? 1 : 0)}%`);

// change is the relative change shown, or null when it is not.
export function change(now: number | null, before: number | null): number | null {
  if (now === null || before === null || before === 0) return null;
  const d = (now - before) / Math.abs(before);
  return Math.abs(d) < THRESHOLD ? null : d;
}

// delta is the change as it is shown: a percent, and from twice as many on – how many times, since
// +506% is neither short nor read at a glance.
export function delta(d: number): string {
  if (d < 1) return `${d > 0 ? "+" : "−"}${Math.round(Math.abs(d) * 100)}%`;
  const times = d + 1;
  return times > 999 ? "×999+" : `×${times.toFixed(times < 9.95 ? 1 : 0)}`;
}

// costOfBenefit is the money of agents with results per positive run, or null when it is not counted.
function costOfBenefit(n: Numbers, blocked: boolean): number | null {
  if (blocked || n.declared_positive === 0 || n.declared_base < MIN_BASE) return null;
  return n.declared_cost / n.declared_positive;
}

function cells(w: Numbers, p: Numbers, t: ReturnType<typeof useT>, blocked: boolean): Cell[] {
  const s = t.journal.stats;
  const ok = share(w.ok, w.finished), okBefore = p.runs ? share(p.ok, p.finished) : null;
  const stuck = share(w.stuck, w.runs), stuckBefore = p.runs ? share(p.stuck, p.runs) : null;
  const has = p.runs > 0;
  return [
    { key: "runs", label: s.runs, value: short.count(w.runs), now: w.runs, before: has ? p.runs : null, better: null, exact: count },
    { key: "ok", label: s.success, value: percent(ok), now: ok, before: okBefore, better: "up", exact: exactPercent },
    { key: "p50", label: s.p50, value: w.finished ? short.seconds(w.p50_ms) : "–", now: w.finished ? w.p50_ms : null, before: p.finished ? p.p50_ms : null, better: "down", exact: seconds },
    { key: "p95", label: s.p95, value: w.finished ? short.seconds(w.p95_ms) : "–", now: w.finished ? w.p95_ms : null, before: p.finished ? p.p95_ms : null, better: "down", exact: seconds },
    { key: "tokens", label: s.tokens, value: short.count(w.tokens_in + w.tokens_out), now: w.tokens_in + w.tokens_out, before: has ? p.tokens_in + p.tokens_out : null, better: null, exact: count },
    {
      key: "cost",
      label: s.cost,
      value: short.money(w.cost),
      now: w.cost,
      before: has ? p.cost : null,
      better: "down",
      exact: dollars,
      note: w.cost_unknown_runs ? s.costUnknown(w.cost_unknown_runs) : undefined,
    },
    ...benefit(w, p, t, blocked),
    { key: "stuck", label: s.stuck, value: percent(stuck), now: stuck, before: stuckBefore, better: "down", exact: exactPercent, note: w.stuck ? String(w.stuck) : undefined },
  ];
}

// benefit are the numbers of the results: a share of positive runs and of runs without a result over
// the runs with results, the cost of the benefit and of a positive run.
function benefit(w: Numbers, p: Numbers, t: ReturnType<typeof useT>, blocked: boolean): Cell[] {
  const s = t.journal.stats;
  const big = (n: Numbers) => n.benefit_base >= MIN_BASE;
  const pos = big(w) ? share(w.positive, w.benefit_base) : null;
  const posBefore = big(p) ? share(p.positive, p.benefit_base) : null;
  const none = big(w) ? share(w.no_outcome, w.benefit_base) : null;
  const noneBefore = big(p) ? share(p.no_outcome, p.benefit_base) : null;
  const baseNote = w.benefit_base ? (big(w) ? s.ofBase(w.benefit_base) : s.smallBase(w.benefit_base)) : undefined;
  const bc = costOfBenefit(w, blocked), bcBefore = costOfBenefit(p, blocked);
  const pc = w.positive_known ? w.positive_cost / w.positive_known : null;
  const pcBefore = p.positive_known ? p.positive_cost / p.positive_known : null;
  return [
    { key: "positive", label: s.positive, value: percent(pos), now: pos, before: posBefore, better: "up", exact: exactPercent, note: baseNote },
    {
      key: "benefit",
      label: s.benefitCost,
      value: bc === null ? "–" : short.money(bc),
      now: bc,
      before: bc === null ? null : bcBefore,
      better: "down",
      exact: dollars,
      hint: blocked ? s.noBenefitCost : s.benefitCostHint,
    },
    { key: "positiveCost", label: s.positiveCost, value: pc === null ? "–" : short.money(pc), now: pc, before: pcBefore, better: "down", exact: dollars, hint: s.positiveCostHint },
    { key: "none", label: s.noOutcome, value: percent(none), now: none, before: noneBefore, better: "down", exact: exactPercent, note: baseNote },
  ];
}

// Whole is the hint of a cell: the figure in full, the one of the window before, the note and what it counts.
function Whole({ c }: { c: Cell }) {
  const s = useT().journal.stats;
  return (
    <div className="space-y-0.5">
      <div className="text-muted-foreground">{c.label}</div>
      <div className="font-medium tabular-nums">{c.now === null ? c.value : c.exact(c.now)}</div>
      {c.now !== null && c.before !== null && <div className="tabular-nums text-muted-foreground">{s.before(c.exact(c.before))}</div>}
      {c.note && <div className="text-muted-foreground">{c.note}</div>}
      {c.hint && <div className="pt-1 text-small text-muted-foreground">{c.hint}</div>}
    </div>
  );
}

export function StatStrip({ stats, windowDays, blocked = false }: { stats?: Stats; windowDays: number; blocked?: boolean }) {
  const t = useT();
  const s = t.journal.stats;
  if (!stats) return <div className="h-[86px] rounded-xl border bg-card shadow-panel" aria-busy="true" aria-label={s.title} />;
  const list = cells(stats.window, stats.previous, t, blocked);
  const beyond = stats.retention_days > 0 && windowDays > stats.retention_days;
  return (
    <section aria-label={s.title} className="space-y-1.5">
      {/* the numbers stay in one row on any width, so the strip keeps its height when a run panel opens
          beside it; a row too narrow for them scrolls and fades at the edges its numbers go under */}
      <div className="overflow-hidden rounded-xl border bg-card shadow-panel">
      <div ref={fadeX} className="no-scrollbar scroll-fade-x flex overflow-x-auto">
        {list.map((c, i) => {
          const d = change(c.now, c.before);
          const good = d === null || c.better === null ? null : (d > 0) === (c.better === "up");
          return (
            <Tooltip key={c.key} side="bottom" content={<Whole c={c} />}>
              {/* a cell is never narrower than its figure with the change; the label and the note are cut instead */}
              <div tabIndex={0} className={cn("flex-[1_0_136px] px-3 py-2.5 outline-none focus-visible:bg-surface", i > 0 && "border-l")}>
                <div className={cn("w-0 min-w-full truncate text-caption text-faint", c.hint && "underline decoration-dotted underline-offset-2")}>{c.label}</div>
                <div className="mt-0.5 flex items-baseline gap-1.5 whitespace-nowrap">
                  <span className="text-heading font-semibold tabular-nums">{c.value}</span>
                  {d !== null && (
                    <span
                      className={cn(
                        "rounded-full px-1.5 text-caption tabular-nums",
                        good === null ? "bg-surface text-muted-foreground" : good ? "bg-success/12 text-success" : "bg-destructive/12 text-destructive",
                      )}
                    >
                      {delta(d)}
                    </span>
                  )}
                </div>
                {/* the line under the value is always there: a note that comes and goes must not resize the strip */}
                <div className="h-4 w-0 min-w-full truncate text-caption text-faint">{c.note}</div>
              </div>
            </Tooltip>
          );
        })}
      </div>
      </div>
      {beyond && <div className="text-small text-faint">{s.retention(stats.retention_days)}</div>}
    </section>
  );
}
