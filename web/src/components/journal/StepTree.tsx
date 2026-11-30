import { ChevronRight, Sparkles, TriangleAlert, Wrench, Zap } from "lucide-react";
import type { ReactNode } from "react";
import { useT } from "@/i18n";
import type { JournalEvent, Step, StepKind } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { money, seconds, stepMs, tokens } from "./format";

const KIND_ICON: Record<StepKind, ReactNode> = {
  stage: <span className="size-1.5 rounded-full bg-border-strong" />,
  model_call: <Sparkles size={13} className="text-tone-violet" />,
  tool_call: <Wrench size={13} className="text-tone-teal" />,
  action: <Zap size={13} className="text-tone-amber" />,
  delivery: <ChevronRight size={13} className="text-tone-sky" />,
};

const STATUS_TEXT: Record<Step["status"], string> = {
  running: "text-info",
  ok: "",
  failed: "text-destructive",
  interrupted: "text-warning",
};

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
    const extra = [s.entry > 1 && t.journal.panel.entry(s.entry), s.attempt > 1 && t.journal.panel.attempt(s.attempt)].filter(Boolean);
    return extra.length ? `${s.state} · ${extra.join(" · ")}` : s.state;
  }
  if (s.kind === "model_call") return s.model || t.journal.kind.model_call;
  return s.name || t.journal.kind[s.kind];
}

export function StepTree({
  steps,
  events,
  selected,
  onSelect,
  now,
}: {
  steps: Step[];
  events: JournalEvent[];
  selected?: number;
  onSelect: (seq: number) => void;
  now: number;
}) {
  const t = useT();
  const flagged = new Set(events.map((e) => e.step_seq));
  return (
    <div role="tree" aria-label={t.journal.panel.steps} className="text-[13px]">
      {ordered(steps).map(({ step: s, depth }) => (
        <button
          key={s.seq}
          role="treeitem"
          aria-selected={selected === s.seq}
          onClick={() => onSelect(s.seq)}
          className={cn(
            "flex w-full items-center gap-2 rounded-md px-2 py-1 text-left hover:bg-surface",
            selected === s.seq && "bg-surface shadow-[inset_0_0_0_1px_var(--border-strong)]",
          )}
        >
          <span className="flex min-w-0 flex-1 items-center gap-1.5" style={{ paddingLeft: depth * 16 }}>
            <span className="grid size-4 shrink-0 place-items-center">{KIND_ICON[s.kind]}</span>
            <span className={cn("truncate", s.kind === "stage" ? "text-muted-foreground" : "font-medium", STATUS_TEXT[s.status])}>{stepLabel(s, t)}</span>
            {s.status !== "ok" && <span className={cn("shrink-0 text-[11px]", STATUS_TEXT[s.status])}>{t.journal.stepStatus[s.status]}</span>}
            {flagged.has(s.seq) && (
              <span className="shrink-0 text-warning">
                <TriangleAlert size={12} />
              </span>
            )}
          </span>
          <span className="hidden w-14 shrink-0 text-right tabular-nums text-faint sm:inline">{tokens(s.sum.tokens_in + s.sum.tokens_out)}</span>
          <span className="w-16 shrink-0 text-right tabular-nums text-faint">{s.sum.cost || s.sum.cost_unknown ? money(s.sum.cost, s.sum.cost_unknown) : ""}</span>
          <span className="w-14 shrink-0 text-right tabular-nums">{seconds(stepMs(s, now))}</span>
        </button>
      ))}
    </div>
  );
}
