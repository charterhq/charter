import { useVirtualizer } from "@tanstack/react-virtual";
import { Loader2, RefreshCw } from "lucide-react";
import { useEffect, useRef, useSyncExternalStore } from "react";
import { useT } from "@/i18n";
import type { JournalRun } from "@/lib/journal";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { StatusBadge } from "./StatusBadge";
import type { Column } from "./Toolbar";
import { money, runMs, seconds, shown, when } from "./format";

// The feed of the journal: a scroll box with only the rows in view in the DOM; the pages loaded stay
// in memory. The first row loads the runs newer than the top one; the end of the feed loads older pages.

// the width of each column of a wide feed; the time and the outcome always show
const WIDTH: Record<"time" | "status" | Column, string> = {
  time: "108px", // fits the longest month, "20 нояб., 07:52"
  status: "96px",
  outcome: "minmax(0,0.9fr)",
  category: "minmax(0,1.2fr)",
  agent: "minmax(0,1.35fr)",
  owner: "minmax(0,0.9fr)",
  scenario: "minmax(0,1fr)",
  trigger: "minmax(0,0.8fr)",
  duration: "86px",
  cost: "68px",
};
// beside an open run; on a narrow window the name of the agent takes the place of the numbers – the
// panel has them
const COMPACT_SHOWN: Column[] = ["agent", "duration", "cost"];
const NARROW_SHOWN: Column[] = ["agent"];

const media = (q: string) => {
  const m = typeof window !== "undefined" ? window.matchMedia(q) : null;
  const listen = (f: () => void) => {
    m?.addEventListener("change", f);
    return () => m?.removeEventListener("change", f);
  };
  return () => useSyncExternalStore(listen, () => m?.matches ?? true);
};
const useWide = media("(min-width: 768px)");
const useRoomy = media("(min-width: 1400px)");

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
  newer,
  hidden,
  onAtTop,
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
  newer: number;
  hidden: Column[];
  onAtTop?: (top: boolean) => void;
  now: number;
}) {
  const t = useT();
  const c = t.journal.cols;
  // the owner of the agent is the platform's column: an owner sees only their own agents
  const platform = !!useDraft().platform;
  const wide = useWide();
  const roomy = useRoomy();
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
  const show = (c: Column) => (c !== "owner" || platform) && !hidden.includes(c) && (!compact || (roomy ? COMPACT_SHOWN : NARROW_SHOWN).includes(c));
  const shownCols = (["time", "status", "outcome", "category", "agent", "owner", "scenario", "trigger", "duration", "cost"] as const).filter(
    (c) => c === "time" || c === "status" || show(c),
  );
  const template = { gridTemplateColumns: shownCols.map((c) => WIDTH[c]).join(" ") };

  return (
    <div
      ref={box}
      onScroll={(e) => onAtTop?.(e.currentTarget.scrollTop < 8)}
      className="no-scrollbar relative h-[calc(100dvh-148px)] min-h-80 overflow-y-auto overscroll-contain lg:h-auto lg:min-h-0 lg:flex-1">
      <div className="sticky top-0 z-10 hidden gap-3 border-b bg-card px-3 py-2 text-small text-faint md:grid" style={template}>
        {shownCols.map((k) => (
          <span key={k} className={k === "duration" || k === "cost" ? "text-right" : undefined}>
            {c[k]}
          </span>
        ))}
      </div>
      {/* where the newest runs appear; in live mode the runs that came while the feed was scrolled */}
      <button
        onClick={() => {
          box.current?.scrollTo({ top: 0 });
          onRefresh();
        }}
        disabled={refreshing}
        className={cn(
          "flex w-full items-center justify-center gap-2 border-b py-2 text-ui text-muted-foreground hover:bg-surface hover:text-foreground",
          newer > 0 && "font-medium text-info",
        )}
      >
        <RefreshCw size={14} className={cn(refreshing && "animate-spin")} /> {newer > 0 ? t.journal.toolbar.newer(newer) : t.journal.refresh}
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
                <div className="grid h-9 items-center gap-3 px-3 text-ui" style={template}>
                  <span className="truncate tabular-nums text-muted-foreground">{when(r.received_at)}</span>
                  <StatusBadge s={shown(r)} />
                  {show("outcome") && <Outcome r={r} />}
                  {show("category") && <span className={cn("truncate", stuck ? "text-warning" : "text-muted-foreground")}>{t.journal.category[r.category]}</span>}
                  {show("agent") && <span className="truncate font-medium">{r.agent}</span>}
                  {show("owner") && <span className="truncate text-muted-foreground">{r.owner}</span>}
                  {show("scenario") && <span className="truncate text-muted-foreground">{r.scenario}</span>}
                  {show("trigger") && <span className="truncate text-muted-foreground">{t.journal.trigger[r.trigger] ?? r.trigger}</span>}
                  {show("duration") && <span className="text-right whitespace-nowrap tabular-nums">{seconds(runMs(r, now))}</span>}
                  {show("cost") && <span className="text-right tabular-nums">{money(r.cost, r.cost_unknown)}</span>}
                </div>
              ) : (
                <div className="px-3 py-2.5">
                  <div className="flex items-center gap-2 text-item">
                    <StatusBadge s={shown(r)} />
                    <span className="min-w-0 flex-1 truncate font-medium">{r.agent}</span>
                    <span className="tabular-nums text-muted-foreground">{money(r.cost, r.cost_unknown)}</span>
                  </div>
                  <div className="mt-0.5 flex items-center gap-2 text-small text-faint">
                    <span className="shrink-0 tabular-nums">{when(r.received_at)}</span>
                    <span className={cn("min-w-0 truncate", stuck && "text-warning")}>
                      {stuck ? t.journal.category.stuck : `${r.scenario} · ${t.journal.trigger[r.trigger] ?? r.trigger}`}
                    </span>
                    <span className="ml-auto shrink-0 tabular-nums">{seconds(runMs(r, now))}</span>
                  </div>
                </div>
              )}
            </button>
          );
        })}
      </div>
      <div className="flex items-center justify-center gap-2 py-3 text-small text-faint">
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

const DOT: Record<string, string> = { positive: "bg-success", negative: "bg-destructive", neutral: "bg-faint" };

// Outcome is the result of a run in its row: a dot of its effective polarity and its words.
export function Outcome({ r }: { r: JournalRun }) {
  const t = useT();
  if (!r.outcome && !r.polarity) return <span className="text-faint">–</span>;
  const words = r.outcome ? (r.outcome_label ?? r.outcome) : t.journal.polarity[r.polarity!];
  return (
    <span className="flex min-w-0 items-center gap-1.5" title={r.outcome ?? undefined}>
      <span className={cn("size-2 shrink-0 rounded-full", DOT[r.polarity ?? ""] ?? "bg-border-strong")} />
      <span className="truncate">{words}</span>
    </span>
  );
}
