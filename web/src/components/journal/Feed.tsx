import { useVirtualizer } from "@tanstack/react-virtual";
import { Loader2, RefreshCw } from "lucide-react";
import { useEffect, useRef, useSyncExternalStore } from "react";
import { useT } from "@/i18n";
import type { JournalRun } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { StatusBadge } from "./StatusBadge";
import { money, runMs, seconds, shown, when } from "./format";

// The feed of the journal: a scroll box with only the rows in view in the DOM; the pages loaded stay
// in memory. The first row loads the runs newer than the top one; the end of the feed loads older pages.

const COLS = "grid-cols-[minmax(84px,auto)_104px_minmax(0,1fr)_minmax(0,1.2fr)_minmax(0,1fr)_minmax(0,0.8fr)_72px_80px]";
const COMPACT = "grid-cols-[minmax(84px,auto)_104px_minmax(0,1fr)_72px_80px]";

const wideQuery = typeof window !== "undefined" ? window.matchMedia("(min-width: 768px)") : null;
const useWide = () =>
  useSyncExternalStore(
    (f) => {
      wideQuery?.addEventListener("change", f);
      return () => wideQuery?.removeEventListener("change", f);
    },
    () => wideQuery?.matches ?? true,
  );

export function Feed({
  runs,
  selected,
  onSelect,
  compact,
  more,
  loadingMore,
  onMore,
  refreshing,
  onRefresh,
  now,
}: {
  runs: JournalRun[];
  selected?: string;
  onSelect: (id: string) => void;
  compact: boolean;
  more: boolean;
  loadingMore: boolean;
  onMore: () => void;
  refreshing: boolean;
  onRefresh: () => void;
  now: number;
}) {
  const t = useT();
  const c = t.journal.cols;
  const wide = useWide();
  const box = useRef<HTMLDivElement>(null);
  const rows = useVirtualizer({
    count: runs.length,
    getScrollElement: () => box.current,
    estimateSize: () => (wide ? 37 : 59),
    getItemKey: (i) => runs[i].id,
    overscan: 12,
  });
  const items = rows.getVirtualItems();
  const last = items.at(-1)?.index ?? 0;
  useEffect(() => {
    if (more && !loadingMore && runs.length > 0 && last >= runs.length - 8) onMore();
  }, [last, more, loadingMore, runs.length, onMore]);
  const cols = compact ? COMPACT : COLS;

  return (
    <div ref={box} className="no-scrollbar relative h-[calc(100dvh-148px)] min-h-80 overflow-y-auto overscroll-contain lg:h-auto lg:min-h-0 lg:flex-1">
      <div className={cn("sticky top-0 z-10 hidden gap-3 border-b bg-card px-3 py-2 text-[12px] text-faint md:grid", cols)}>
        <span>{c.time}</span>
        <span>{c.status}</span>
        {!compact && <span>{c.category}</span>}
        <span>{c.agent}</span>
        {!compact && <span>{c.scenario}</span>}
        {!compact && <span>{c.trigger}</span>}
        <span className="text-right">{c.duration}</span>
        <span className="text-right">{c.cost}</span>
      </div>
      {/* where the newest runs appear */}
      <button
        onClick={onRefresh}
        disabled={refreshing}
        className="flex w-full items-center justify-center gap-2 border-b py-2 text-[13px] text-muted-foreground hover:bg-surface hover:text-foreground"
      >
        <RefreshCw size={14} className={cn(refreshing && "animate-spin")} /> {t.journal.refresh}
      </button>
      <div className="relative" style={{ height: rows.getTotalSize() }}>
        {items.map((it) => {
          const r = runs[it.index];
          const stuck = r.category === "stuck";
          return (
            <button
              key={it.key}
              data-index={it.index}
              ref={rows.measureElement}
              onClick={() => onSelect(r.id)}
              aria-current={selected === r.id || undefined}
              className={cn(
                "absolute left-0 top-0 w-full border-b text-left hover:bg-surface",
                selected === r.id && "bg-surface shadow-[inset_2px_0_0_var(--primary)]",
                stuck && "bg-warning/10",
              )}
              style={{ transform: `translateY(${it.start}px)` }}
            >
              {wide ? (
                <div className={cn("grid h-9 items-center gap-3 px-3 text-[13px]", cols)}>
                  <span className="tabular-nums text-muted-foreground">{when(r.received_at)}</span>
                  <StatusBadge s={shown(r)} />
                  {!compact && <span className={cn("truncate", stuck ? "text-warning" : "text-muted-foreground")}>{t.journal.category[r.category]}</span>}
                  <span className="truncate font-medium">{r.agent}</span>
                  {!compact && <span className="truncate text-muted-foreground">{r.scenario}</span>}
                  {!compact && <span className="truncate text-muted-foreground">{r.trigger}</span>}
                  <span className="text-right tabular-nums">{seconds(runMs(r, now))}</span>
                  <span className="text-right tabular-nums">{money(r.cost, r.cost_unknown)}</span>
                </div>
              ) : (
                <div className="px-3 py-2.5">
                  <div className="flex items-center gap-2 text-[14px]">
                    <StatusBadge s={shown(r)} />
                    <span className="min-w-0 flex-1 truncate font-medium">{r.agent}</span>
                    <span className="tabular-nums text-muted-foreground">{money(r.cost, r.cost_unknown)}</span>
                  </div>
                  <div className="mt-0.5 flex items-center gap-2 text-[12px] text-faint">
                    <span className="shrink-0 tabular-nums">{when(r.received_at)}</span>
                    <span className={cn("min-w-0 truncate", stuck && "text-warning")}>
                      {stuck ? t.journal.category.stuck : `${r.scenario} · ${r.trigger}`}
                    </span>
                    <span className="ml-auto shrink-0 tabular-nums">{seconds(runMs(r, now))}</span>
                  </div>
                </div>
              )}
            </button>
          );
        })}
      </div>
      <div className="flex items-center justify-center gap-2 py-3 text-[12px] text-faint">
        {more || loadingMore ? (
          <>
            <Loader2 size={13} className="animate-spin" /> {t.journal.older}
          </>
        ) : (
          t.journal.all(runs.length)
        )}
      </div>
    </div>
  );
}
