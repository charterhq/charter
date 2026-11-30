import { RefreshCw, ScrollText } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { Button } from "../arc/button/button";
import { EmptyState } from "../arc/empty-state/empty-state";
import { Skeleton } from "../arc/skeleton/skeleton";
import { useT } from "@/i18n";
import { ApiError } from "@/lib/api";
import { journalRuns, type JournalRun } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { RunPanel } from "./RunPanel";
import { StatusBadge } from "./StatusBadge";
import { money, runMs, seconds, shown, when } from "./format";

// The journal of runs for the platform team: the latest runs, and the run panel with its steps.
// Filters, numbers and the histogram come with the next slices (spec 004).

const LIMIT = 50;
const COLS = "grid-cols-[minmax(84px,auto)_104px_minmax(0,1.2fr)_minmax(0,1fr)_minmax(0,1fr)_minmax(0,1fr)_72px_80px]";
// with the run panel open the feed keeps the columns that tell runs apart
const COMPACT = "grid-cols-[minmax(84px,auto)_104px_minmax(0,1fr)_72px_80px]";

export default function Journal() {
  const t = useT();
  const c = t.journal.cols;
  const [runs, setRuns] = useState<JournalRun[]>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(false);
  const [sel, setSel] = useState<string>();

  const load = useCallback(() => {
    setLoading(true);
    journalRuns(LIMIT)
      .then((f) => {
        setRuns(f.runs);
        setError(undefined);
      })
      .catch((e) => setError(e instanceof ApiError && e.code === "unavailable" ? t.journal.busy : t.journal.failed))
      .finally(() => setLoading(false));
  }, [t]);
  useEffect(load, [load]);

  const run = runs?.find((r) => r.id === sel);
  const step = (d: -1 | 1) => {
    if (!runs) return;
    const i = runs.findIndex((r) => r.id === sel);
    setSel(runs[Math.min(runs.length - 1, Math.max(0, i + d))].id);
  };
  const compact = !!run;
  const cols = compact ? COMPACT : COLS;
  const now = Date.now();

  return (
    <main className="min-h-0 flex-1 overflow-y-auto">
      <div className={cn("grid gap-3 p-3 sm:p-4", run && "lg:grid-cols-[minmax(0,1fr)_minmax(0,560px)]")}>
        <section className="h-fit min-w-0 overflow-hidden rounded-xl border bg-card shadow-panel">
          <div className="flex items-center gap-2 border-b px-3 py-2.5">
            <h1 className="text-[14px] font-semibold">{t.journal.latest(LIMIT)}</h1>
            <Button variant="ghost" size="sm" className="ml-auto" onClick={load} disabled={loading} aria-label={t.journal.refresh}>
              <RefreshCw size={14} className={cn(loading && "animate-spin")} /> {t.journal.refresh}
            </Button>
          </div>
          {error ? (
            <div className="flex flex-col items-center gap-3 px-4 py-10 text-center text-[14px] text-muted-foreground">
              {error}
              <Button variant="secondary" size="sm" onClick={load}>
                {t.journal.retry}
              </Button>
            </div>
          ) : !runs ? (
            <div className="p-4">
              <Skeleton lines={8} label={t.journal.latest(LIMIT)} />
            </div>
          ) : runs.length === 0 ? (
            <EmptyState icon={<ScrollText />} title={t.journal.empty} description={t.journal.emptyHint} className="m-4" />
          ) : (
            <>
              <div className={cn("hidden gap-3 border-b px-3 py-2 text-[12px] text-faint md:grid", cols)}>
                <span>{c.time}</span>
                <span>{c.status}</span>
                <span>{c.agent}</span>
                {!compact && <span>{c.scenario}</span>}
                {!compact && <span>{c.trigger}</span>}
                {!compact && <span>{c.model}</span>}
                <span className="text-right">{c.duration}</span>
                <span className="text-right">{c.cost}</span>
              </div>
              {runs.map((r) => (
                <button
                  key={r.id}
                  onClick={() => setSel(r.id)}
                  aria-current={sel === r.id || undefined}
                  className={cn(
                    "w-full border-b text-left last:border-b-0 hover:bg-surface",
                    sel === r.id && "bg-surface shadow-[inset_2px_0_0_var(--primary)]",
                  )}
                >
                  <div className={cn("hidden items-center gap-3 px-3 py-2 text-[13px] md:grid", cols)}>
                    <span className="tabular-nums text-muted-foreground">{when(r.received_at)}</span>
                    <StatusBadge s={shown(r)} />
                    <span className="truncate font-medium">{r.agent}</span>
                    {!compact && <span className="truncate text-muted-foreground">{r.scenario}</span>}
                    {!compact && <span className="truncate text-muted-foreground">{r.trigger}</span>}
                    {!compact && <span className="truncate text-muted-foreground">{r.model || "–"}</span>}
                    <span className="text-right tabular-nums">{seconds(runMs(r, now))}</span>
                    <span className="text-right tabular-nums">{money(r.cost, r.cost_unknown)}</span>
                  </div>
                  {/* narrow: two lines a run */}
                  <div className="px-3 py-2.5 md:hidden">
                    <div className="flex items-center gap-2 text-[14px]">
                      <StatusBadge s={shown(r)} />
                      <span className="min-w-0 flex-1 truncate font-medium">{r.agent}</span>
                      <span className="tabular-nums text-muted-foreground">{money(r.cost, r.cost_unknown)}</span>
                    </div>
                    <div className="mt-0.5 flex items-center gap-2 text-[12px] text-faint">
                      <span className="shrink-0 tabular-nums">{when(r.received_at)}</span>
                      <span className="min-w-0 truncate">
                        {r.scenario} · {r.trigger}
                      </span>
                      <span className="ml-auto shrink-0 tabular-nums">{seconds(runMs(r, now))}</span>
                    </div>
                  </div>
                </button>
              ))}
            </>
          )}
        </section>
        {run && <RunPanel run={run} onClose={() => setSel(undefined)} onStep={step} />}
      </div>
    </main>
  );
}
