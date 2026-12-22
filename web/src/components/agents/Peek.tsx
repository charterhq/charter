import { CircleStop, CornerDownRight, ScrollText, Workflow } from "lucide-react";
import type { CSSProperties, ReactNode } from "react";
import { Button } from "../arc/button/button";
import type { WaitRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// What a card of the overview does right now, opened by a click on it (spec 012, story 3): the run that
// goes on – its step, time, cost, the last call into a system – or what waits for a person with the
// answer at hand, or, at rest, the last run and the day. How the scenario is built is one step further,
// behind "How it works". The same body sits in a popover under the card and in a sheet on a phone.

// a run of one scenario, as the root lists them
// max_steps is a ceiling, not a plan: a run usually ends far below it, so its share is no progress. The
// limit and its bar show only when the run comes near it; the place of the bar stays, nothing jumps.
export const nearLimit = (step: number, max: number) => max > 0 && step >= max * 0.8;
const limitShare = (step: number, max: number) => (max > 0 ? Math.min(1, step / max) : 0);
export const stepBar = (step: number, max: number, label: (n: number, max?: number) => string) =>
  nearLimit(step, max) ? { value: step, max, label: label(step, max) } : { value: 0, max: 1, quiet: true, label: label(step) };

export type PeekRow = { name: string; label: string; doing: string; step: number; max: number; hue: string };

export type PeekRun = { doing: string; step: number; max: number; elapsed?: number; cost?: number; call?: { system: string; what?: string } };

export function Peek({
  title,
  sub,
  hue,
  icon,
  run,
  runs,
  onOpen,
  waits = [],
  waiting = 0,
  rest,
  onJournal,
  onStop,
  onHow,
  onDecide,
}: {
  // a wait is decided on its object, as now (FR-022): the button leads there
  onDecide?: (w: WaitRow) => void;
  title: string;
  sub?: string;
  hue: string;
  icon: ReactNode;
  run?: PeekRun;
  // the root: every scenario that runs now, a click opens its own popover
  runs?: PeekRow[];
  onOpen?: (name: string) => void;
  waits?: WaitRow[];
  waiting?: number;
  rest?: { last: string; day: string };
  onJournal: () => void;
  onStop?: () => void;
  onHow?: () => void;
}) {
  const t = useT();
  const p = t.crew.peek;
  const shown = waits.slice(0, 2);
  return (
    <div className="grid gap-3 text-[13px]" style={{ "--hue": hue } as CSSProperties}>
      <div className="flex items-start gap-2.5">
        <span className="grid size-7 shrink-0 place-items-center rounded-md border bg-card text-[var(--hue)]">{icon}</span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-[14px] font-medium">{title}</div>
          {sub && <div className="truncate text-[12px] text-faint">{sub}</div>}
        </div>
        {onHow && (
          <button type="button" onClick={onHow} className="flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[12px] text-muted-foreground hover:bg-accent hover:text-foreground">
            <Workflow size={13} /> {p.how}
          </button>
        )}
      </div>

      {run && (
        <section className="grid gap-2 rounded-lg bg-muted/50 p-3">
          <div className="text-foreground">{run.doing}</div>
          <div className="flex items-center gap-2.5">
            <span className={cn("h-1 flex-1 overflow-hidden rounded-full bg-muted", !nearLimit(run.step, run.max) && "opacity-0")}>
              <span className="crew-bar block h-full rounded-full bg-[var(--hue)]" style={{ transform: `scaleX(${limitShare(run.step, run.max)})` }} />
            </span>
            <span className="shrink-0 text-[12px] text-faint tabular-nums">{t.crew.step(run.step, nearLimit(run.step, run.max) ? run.max : undefined)}</span>
          </div>
          <dl className="grid grid-cols-2 gap-2 pt-1">
            <Fact k={p.elapsed} v={run.elapsed === undefined ? "—" : p.seconds(run.elapsed)} />
            <Fact k={p.cost} v={run.cost === undefined ? "—" : `$${run.cost.toFixed(2)}`} />
          </dl>
          {run.call && (
            <div className="flex min-w-0 items-center gap-1.5 border-t pt-2 text-[12px]">
              <CornerDownRight size={13} className="shrink-0 text-faint" />
              <span className="shrink-0 font-medium">{run.call.system}</span>
              {run.call.what && <span className="truncate text-faint">{run.call.what}</span>}
            </div>
          )}
        </section>
      )}

      {runs && runs.length > 0 && (
        <section className="grid gap-1.5">
          {runs.map((r) => (
            <button
              key={r.name}
              type="button"
              onClick={() => onOpen?.(r.name)}
              className="grid gap-1.5 rounded-lg bg-muted/50 p-3 text-left transition-colors hover:bg-muted"
              style={{ "--hue": r.hue } as CSSProperties}
            >
              <div className="flex items-baseline justify-between gap-2">
                <span className="truncate font-medium">{r.label}</span>
                <span className="shrink-0 text-[12px] text-faint tabular-nums">{t.crew.step(r.step, nearLimit(r.step, r.max) ? r.max : undefined)}</span>
              </div>
              <div className="truncate text-muted-foreground">{r.doing}</div>
              <span className={cn("h-1 overflow-hidden rounded-full bg-muted", !nearLimit(r.step, r.max) && "opacity-0")}>
                <span className="crew-bar block h-full rounded-full bg-[var(--hue)]" style={{ transform: `scaleX(${limitShare(r.step, r.max)})` }} />
              </span>
            </button>
          ))}
        </section>
      )}

      {waiting > 0 && (
        <section className="grid gap-2">
          <div className="text-[12px] font-medium text-warning">{p.waits(waiting)}</div>
          {shown.map((w) => (
            <div key={w.id} className="grid gap-2 rounded-lg border border-warning/30 bg-warning/5 p-3">
              <div className="min-w-0">
                <div className="truncate font-medium">{w.label}</div>
                {w.object && <div className="truncate text-[12px] text-faint">{w.object.title}</div>}
              </div>
              {onDecide && (
                <Button size="sm" variant="secondary" onClick={() => onDecide(w)}>
                  {p.decide}
                </Button>
              )}
            </div>
          ))}
          {waiting > shown.length && <div className="text-[12px] text-faint">{p.more(waiting - shown.length)}</div>}
        </section>
      )}

      {!run && !runs?.length && !waiting && rest && (
        <dl className="grid grid-cols-2 gap-2">
          <Fact k={p.last} v={rest.last} />
          <Fact k={p.today} v={rest.day} />
        </dl>
      )}

      <div className="flex flex-wrap gap-2 border-t pt-3">
        <Button size="sm" variant="secondary" onClick={onJournal}>
          <ScrollText size={14} /> {p.journal}
        </Button>
        {onStop && (
          <Button size="sm" variant="ghost" onClick={onStop}>
            <CircleStop size={14} /> {p.stop}
          </Button>
        )}
      </div>
    </div>
  );
}

function Fact({ k, v }: { k: string; v: string }) {
  return (
    <div className="min-w-0">
      <dt className="text-[12px] text-faint">{k}</dt>
      <dd className={cn("truncate tabular-nums")}>{v}</dd>
    </div>
  );
}
