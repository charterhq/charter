import { useVirtualizer } from "@tanstack/react-virtual";
import { ChevronRight, Download, MessageSquare, Send, Sparkles, TriangleAlert, Wrench, Zap } from "lucide-react";
import { useEffect, useMemo, useRef, useState, useSyncExternalStore, type KeyboardEvent, type MouseEvent, type ReactNode } from "react";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { useT } from "@/i18n";
import type { JournalEvent, Step, StepKind } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { money, seconds, stepMs } from "./format";
import { plain } from "./gathered";
import { Axis, Bar, scale } from "./Waterfall";

const KIND_ICON: Record<StepKind, ReactNode> = {
  stage: <span className="size-1.5 rounded-full bg-border-strong" />,
  gather: <Download size={13} className="text-tone-teal" />,
  model_call: <Sparkles size={13} className="text-tone-violet" />,
  tool_call: <Wrench size={13} className="text-tone-teal" />,
  action: <Zap size={13} className="text-tone-amber" />,
  delivery: <Send size={12} className="text-tone-sky" />,
  message: <MessageSquare size={12} className="text-tone-sky" />,
};

const STATUS_TEXT: Record<Step["status"], string> = {
  running: "text-info",
  ok: "",
  failed: "text-destructive",
  interrupted: "text-warning",
};

const ROW = 28;
const HEAVY = 0.75; // a leaf step over this share of the time or the cost of the run is marked
const FOLD = 12; // a finished step with more children than this comes folded

const wideQuery = typeof window !== "undefined" ? window.matchMedia("(min-width: 640px)") : null;
const useWide = () =>
  useSyncExternalStore(
    (f) => {
      wideQuery?.addEventListener("change", f);
      return () => wideQuery?.removeEventListener("change", f);
    },
    () => wideQuery?.matches ?? true,
  );

// ordered puts each step under its stage, the stages in the order the run went through them.
export function ordered(steps: Step[]): { step: Step; depth: number }[] {
  const children = new Map<number, Step[]>();
  const roots: Step[] = [];
  const seqs = new Set(steps.map((s) => s.seq));
  for (const s of steps) {
    if (s.parent_seq !== null && seqs.has(s.parent_seq)) children.set(s.parent_seq, [...(children.get(s.parent_seq) ?? []), s]);
    else roots.push(s);
  }
  const out: { step: Step; depth: number }[] = [];
  const walk = (s: Step, depth: number) => {
    out.push({ step: s, depth });
    for (const c of children.get(s.seq) ?? []) walk(c, depth + 1);
  };
  roots.forEach((s) => walk(s, 0));
  return out;
}

export function stepLabel(s: Step, t: ReturnType<typeof useT>): string {
  if (s.kind === "stage") {
    const name = t.journal.stage[s.state] ?? s.state;
    const extra = [s.entry > 1 && t.journal.panel.entry(s.entry), s.attempt > 1 && t.journal.panel.attempt(s.attempt)].filter(Boolean);
    return extra.length ? `${name} · ${extra.join(" · ")}` : name;
  }
  if (s.kind === "model_call" && s.name === "memory") return t.journal.panel.memory;
  if (s.kind === "model_call") return s.model || t.journal.kind.model_call;
  if (s.kind === "delivery") return s.name ? `${t.journal.kind.delivery} · ${s.name}` : t.journal.kind.delivery;
  if (s.kind === "message") {
    const p = t.journal.panel;
    const n = /^thread-(\d+)$/.exec(s.name)?.[1];
    return s.name === "main" ? p.messageMain : s.name === "more" ? p.messageMore : n ? p.messageThread(Number(n)) : s.name || t.journal.kind.message;
  }
  return s.name || t.journal.kind[s.kind];
}

// folding is what the tree knows to fold its nodes: the children of each step, whether a step under
// it failed, and the parent of each step.
function folding(steps: Step[]) {
  const children = new Map<number, number>();
  const parent = new Map<number, number>();
  const seqs = new Set(steps.map((s) => s.seq));
  for (const s of steps) {
    if (s.parent_seq === null || !seqs.has(s.parent_seq)) continue;
    children.set(s.parent_seq, (children.get(s.parent_seq) ?? 0) + 1);
    parent.set(s.seq, s.parent_seq);
  }
  const failedUnder = new Set<number>();
  for (const s of steps) {
    if (s.status !== "failed") continue;
    for (let p = parent.get(s.seq); p !== undefined; p = parent.get(p)) failedUnder.add(p);
  }
  return { children, parent, failedUnder };
}

// StepTree is the tree of steps and their waterfall: one flat list of rows with one selection, only
// the rows in view in the DOM. A narrow screen shows the tree or the waterfall, by tabs. ↑ ↓ move the
// selection, ← → go to the next run.
export function StepTree({
  steps,
  events,
  selected,
  onSelect,
  onRun,
  now,
  view = "tree",
  onView,
}: {
  steps: Step[];
  events: JournalEvent[];
  selected?: number;
  onSelect: (seq: number) => void;
  onRun?: (d: -1 | 1) => void;
  now: number;
  view?: "tree" | "waterfall";
  onView?: (v: "tree" | "waterfall") => void;
}) {
  const t = useT();
  const p = t.journal.panel;
  const wide = useWide();
  const all = useMemo(() => ordered(steps), [steps]);
  const fold = useMemo(() => folding(steps), [steps]);
  // what people opened or folded by hand; the rest folds by itself: a finished step with many
  // children, unless a step under it failed
  const [toggled, setToggled] = useState<Map<number, boolean>>(() => new Map());
  const open = (s: Step) => {
    const own = toggled.get(s.seq);
    if (own !== undefined) return own;
    return s.status === "running" || (fold.children.get(s.seq) ?? 0) <= FOLD || fold.failedUnder.has(s.seq);
  };
  // the selected step is always in view: the steps above it are open
  const lineage = useMemo(() => {
    const out = new Set<number>();
    for (let p = selected === undefined ? undefined : fold.parent.get(selected); p !== undefined; p = fold.parent.get(p)) out.add(p);
    return out;
  }, [selected, fold]);
  const isOpen = (s: Step) => lineage.has(s.seq) || open(s);
  const rows = useMemo(() => {
    const out: typeof all = [];
    let hideBelow = Infinity; // depth under a folded step
    for (const r of all) {
      if (r.depth > hideBelow) continue;
      hideBelow = Infinity;
      out.push(r);
      if (fold.children.has(r.step.seq) && !isOpen(r.step)) hideBelow = r.depth;
    }
    return out;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [all, fold, toggled, lineage]);
  const toggle = (s: Step) => setToggled((m) => new Map(m).set(s.seq, !isOpen(s)));
  const sc = useMemo(() => scale(steps, now), [steps, now]);
  const flagged = useMemo(() => new Set(events.filter((e) => !plain(e)).map((e) => e.step_seq)), [events]);
  const heavy = useMemo(() => {
    const parents = new Set(steps.map((s) => s.parent_seq));
    const total = sc.t1 - sc.t0;
    const cost = steps.reduce((n, s) => n + (s.parent_seq === null ? s.sum.cost : 0), 0);
    return new Set(
      steps
        .filter((s) => s.kind !== "stage" && !parents.has(s.seq))
        .filter((s) => (total > 0 && stepMs(s, now) > HEAVY * total) || (cost > 0 && (s.cost ?? 0) > HEAVY * cost))
        .map((s) => s.seq),
    );
  }, [steps, sc, now]);

  const box = useRef<HTMLDivElement>(null);
  const list = useVirtualizer({ count: rows.length, getScrollElement: () => box.current, estimateSize: () => ROW, overscan: 16 });
  const index = rows.findIndex((r) => r.step.seq === selected);
  // a selection moved by keys stays in view and keeps the focus
  const keyed = useRef(false);
  useEffect(() => {
    if (!keyed.current || index < 0) return;
    keyed.current = false;
    list.scrollToIndex(index, { align: "auto" });
    requestAnimationFrame(() => box.current?.querySelector<HTMLElement>(`[data-seq="${selected}"]`)?.focus({ preventScroll: true }));
  }, [index, selected, list]);

  const onKey = (e: KeyboardEvent) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const d = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0;
    if (d && rows.length) {
      e.preventDefault();
      keyed.current = true;
      onSelect(rows[Math.min(rows.length - 1, Math.max(0, index < 0 ? 0 : index + d))].step.seq);
    } else if (e.key === "Enter" && index >= 0 && fold.children.has(rows[index].step.seq)) {
      e.preventDefault(); // Enter folds or opens the selected step; a click selects
      toggle(rows[index].step);
    } else if (onRun && (e.key === "ArrowLeft" || e.key === "ArrowRight")) {
      e.preventDefault();
      onRun(e.key === "ArrowLeft" ? -1 : 1);
    }
  };

  const showTree = wide || view === "tree";
  const showBars = wide || view === "waterfall";
  const cols = wide
    ? "grid-cols-[minmax(0,1fr)_64px_56px_minmax(120px,38%)]"
    : showTree
      ? "grid-cols-[minmax(0,1fr)_64px_56px]"
      : "grid-cols-[minmax(0,38%)_minmax(0,1fr)]";

  return (
    <div className="space-y-2">
      {!wide && (
        <SegmentedControl
          label={p.views}
          value={view}
          onValueChange={(v) => onView?.(v as "tree" | "waterfall")}
          options={[
            { value: "tree", label: p.tree },
            { value: "waterfall", label: p.waterfall },
          ]}
          fullWidth
        />
      )}
      {showBars && (
        <div className={cn("grid h-4 gap-2 px-2", cols)} aria-hidden="true">
          <span />
          {showTree && <span />}
          {showTree && <span />}
          <Axis sc={sc} />
        </div>
      )}
      <div ref={box} className="no-scrollbar max-h-[min(55vh,520px)] overflow-y-auto overscroll-contain">
        <div role="tree" aria-label={p.steps} onKeyDown={onKey} className="relative text-ui" style={{ height: list.getTotalSize() }}>
          {list.getVirtualItems().map((v) => {
            const { step: s, depth } = rows[v.index];
            const sel = selected === s.seq;
            const isHeavy = heavy.has(s.seq);
            const kids = fold.children.get(s.seq) ?? 0;
            const opened = kids > 0 && isOpen(s);
            return (
              <button
                key={s.seq}
                data-seq={s.seq}
                role="treeitem"
                aria-level={depth + 1}
                aria-selected={sel}
                aria-expanded={kids > 0 ? opened : undefined}
                tabIndex={sel || (index < 0 && v.index === 0) ? 0 : -1}
                onClick={() => onSelect(s.seq)}
                title={isHeavy ? p.heavy : undefined}
                className={cn(
                  "absolute inset-x-0 grid items-center gap-2 rounded-md px-2 text-left hover:bg-surface",
                  cols,
                  sel && "bg-surface shadow-[inset_0_0_0_1px_var(--border-strong)]",
                )}
                style={{ top: v.start, height: ROW }}
              >
                <span className="flex min-w-0 items-center gap-1" style={{ paddingLeft: depth * (showTree ? 16 : 8) }}>
                  {kids > 0 ? (
                    <span
                      role="button"
                      aria-label={opened ? p.collapse : p.expand}
                      title={opened ? p.collapse : p.expand}
                      onClick={(e: MouseEvent) => {
                        e.stopPropagation();
                        toggle(s);
                      }}
                      className="-ml-1 grid size-5 shrink-0 place-items-center rounded text-faint hover:bg-border hover:text-foreground"
                    >
                      <ChevronRight size={13} className={cn("transition-transform duration-150", opened && "rotate-90")} />
                    </span>
                  ) : (
                    <span className="-ml-1 size-5 shrink-0" aria-hidden="true" />
                  )}
                  <span className="grid size-4 shrink-0 place-items-center">{KIND_ICON[s.kind]}</span>
                  <span className={cn("truncate", s.kind === "stage" ? "text-muted-foreground" : "font-medium", STATUS_TEXT[s.status])}>{stepLabel(s, t)}</span>
                  {showTree && s.status !== "ok" && <span className={cn("shrink-0 text-caption", STATUS_TEXT[s.status])}>{t.journal.stepStatus[s.status]}</span>}
                  {kids > 0 && !opened && showTree && <span className="shrink-0 text-caption text-faint">{p.children(kids)}</span>}
                  {kids > 0 && !opened && fold.failedUnder.has(s.seq) && (
                    <span className="size-1.5 shrink-0 rounded-full bg-destructive" title={p.childFailed} aria-label={p.childFailed} />
                  )}
                  {flagged.has(s.seq) && (
                    <span className="shrink-0 text-warning">
                      <TriangleAlert size={12} />
                    </span>
                  )}
                </span>
                {showTree && (
                  <span className={cn("text-right tabular-nums text-faint", isHeavy && (s.cost ?? 0) > 0 && "font-medium text-warning")}>
                    {s.sum.cost || s.sum.cost_unknown ? money(s.sum.cost, s.sum.cost_unknown) : ""}
                  </span>
                )}
                {showTree && <span className={cn("text-right tabular-nums", isHeavy && "font-medium text-warning")}>{seconds(stepMs(s, now))}</span>}
                {showBars && (
                  <span className="h-full">
                    <Bar step={s} sc={sc} now={now} heavy={isHeavy} />
                  </span>
                )}
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}
