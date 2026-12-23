import { ArrowRight, Check, ChevronDown, CircleAlert, CircleDashed, LoaderCircle, RotateCcw } from "lucide-react";
import { useId, useState } from "react";
import { Button } from "../arc/button/button";
import { Collapse } from "../blocks/Collapse";
import { Shimmer } from "../blocks/Shimmer";
import { useT } from "@/i18n";
import type { Preparation, Transition } from "@/lib/api";
import { say, startPrepare, stopPrepare, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { Trials, useTrials } from "./Trials";

// The preparation of a transition (spec 031): the core runs the steps of the package one after another, the
// person presses once and sees how it goes. Words of the steps come from the package.

export const PREPARE = "@prepare";

// wayOf is the transition out of the current stage with its preparation. The draft of a published agent has
// none: nothing is built there.
export function wayOf(d: Draft): { tr: Transition; p?: Preparation; running: boolean } | undefined {
  const here = d.stages[d.stage]?.id;
  const tr = d.transitions.find((x) => x.from === here);
  if (!tr?.prepare || d.work) return;
  const p = d.preparation?.to === tr.to ? d.preparation : undefined;
  return { tr, p, running: p?.state === "running" };
}

// needed says the button is still "prepare": something holds the transition, or the steps are going.
export const needed = (d: Draft) => {
  const w = wayOf(d);
  return !!w && (w.running || !!w.tr.problems?.length);
};

// early says there is nothing to prepare yet: the first step cannot start on what the draft has.
const early = (d: Draft) => {
  const w = wayOf(d);
  const first = w?.tr.prepare?.steps[0]?.scenario;
  return !!w && !w.running && !!d.actions.find((a) => a.scenario === first)?.problems?.length;
};

// PrepareButton starts it; while it goes the button shows that and nothing can be pressed twice.
export function PrepareButton({ d }: { d: Draft }) {
  const w = wayOf(d);
  if (!w || early(d)) return null;
  const busy = w.running || d.preparing === w.tr.to;
  return (
    <Button size="sm" disabled={busy || (w.tr.requires === "complete" && !!d.missing.length)} loading={busy} onClick={() => void startPrepare(w.tr.to)}>
      {w.tr.prepare!.label}
    </Button>
  );
}

// outcome is what the card says of a preparation that is over, nothing when there is nothing to say: the state
// has changed since, or the person stopped it themselves.
function outcome(d: Draft): "ready" | "blocked" | "failed" | "stopped" | undefined {
  const w = wayOf(d);
  if (!w?.p || w.running) return;
  const held = !!w.tr.problems?.length;
  switch (w.p.state) {
    case "ready":
      return held ? undefined : "ready";
    case "blocked":
      return held && w.p.rev === d.rev ? "blocked" : undefined;
    case "failed":
      return held ? "failed" : undefined;
    case "stopped":
      return held && w.p.reason ? "stopped" : undefined;
  }
}

// shown says the card is open: the header then leaves the button to it.
export const shown = (d: Draft) => !!wayOf(d)?.running || !!outcome(d);

// PrepareCard stands over the prompt box: the steps while it goes, then what came of it. act – the panel with
// the button of the transition is closed, so the card has it.
export function PrepareCard({ d, move }: { d: Draft; move?: React.ReactNode }) {
  const all = useT();
  const t = all.prepare;
  const w = wayOf(d);
  const room = d.rooms.find((r) => r.id === d.room);
  const end = outcome(d);
  const open = !!w && (w.running || !!end);
  const [notes, setNotes] = useState(false);
  const listId = useId();
  const trials = useTrials(d.id, end === "ready", `${w?.p?.id}:${d.rev}`);
  const steps = w?.tr.prepare?.steps ?? [];
  const p = w?.p;
  const at = steps.findIndex((s) => s.scenario === p?.step);
  const list = w?.tr.notes ?? [];
  const title = w?.running ? (p?.repairing ? t.repairing : t.running) : end ? t[end] : "";
  const why =
    end === "blocked" ? p?.problems?.join("; ") : end === "failed" ? (p?.reason === "invalid" ? t.invalid : t.error) : end === "stopped" ? (p?.reason === "changed" ? t.changed : t.interrupted) : undefined;
  return (
    <Collapse open={open}>
      {/* nothing is left behind a closed card for a screen reader to find */}
      {open && <section aria-label={w?.tr.prepare?.label} className="mx-auto mb-4 w-full max-w-[680px] overflow-hidden rounded-xl border bg-card shadow-[var(--elevation-raised)]">
        <div className={cn("flex min-h-[58px] items-center gap-3 px-4 py-2.5", end === "blocked" && "max-sm:flex-wrap")}>
          {w?.running ? (
            <LoaderCircle size={18} className="shrink-0 animate-spin text-muted-foreground motion-reduce:animate-none" aria-hidden />
          ) : end === "ready" ? (
            <Check size={18} className="shrink-0 text-success" aria-hidden />
          ) : (
            <CircleAlert size={18} className={cn("shrink-0", end === "stopped" ? "text-muted-foreground" : "text-destructive")} aria-hidden />
          )}
          <div className={cn("min-w-0 flex-1", end === "blocked" && "max-sm:basis-[calc(100%-40px)]")} role="status">
            <h4 className="text-[14px] font-medium [overflow-wrap:anywhere]">{w?.running ? <Shimmer active>{title}</Shimmer> : title}</h4>
            {w?.running ? (
              <ol className="mt-0.5 flex flex-wrap gap-x-3 text-[13px] text-muted-foreground">
                {steps.map((s, i) => (
                  <li key={s.scenario} aria-current={i === at ? "step" : undefined} className={cn("flex items-center gap-1", i === at && "text-foreground")}>
                    {i < at ? <Check size={12} className="text-success" aria-label={t.stepDone} /> : <CircleDashed size={12} aria-hidden />}
                    {s.label}
                  </li>
                ))}
              </ol>
            ) : (
              <p className="text-[13px] text-muted-foreground [overflow-wrap:anywhere]">
                {why ?? t.readyText}
                {end === "failed" && p?.detail && (
                  <button type="button" aria-expanded={notes} aria-controls={listId} onClick={() => setNotes(!notes)} className="ml-1.5 underline underline-offset-2 hover:text-foreground">
                    {t.details}
                  </button>
                )}
                {end === "blocked" && p?.restored ? ` ${t.restored}` : ""}
              </p>
            )}
          </div>
          {w?.running ? (
            <Button size="sm" variant="secondary" onClick={() => void stopPrepare()}>
              {t.stop}
            </Button>
          ) : end === "ready" ? (
            move
          ) : (
            end && (
              <span className={cn("flex shrink-0 items-center gap-2", end === "blocked" && "max-sm:w-full max-sm:pl-[30px]")}>
              {/* what holds it is for the conversation: the builder goes through it with the person */}
              {end === "blocked" && room && !d.reading && (
                <Button size="sm" disabled={room.running} onClick={() => void say(room.id, all.start.ask(w!.tr.prepare!.label))}>
                  {all.start.askAction}
                </Button>
              )}
              <Button size="sm" variant="secondary" aria-label={t.again} disabled={!!d.preparing} onClick={() => void startPrepare(w!.tr.to)}>
                <RotateCcw size={13} aria-hidden /> {end === "blocked" && room ? null : t.again}
              </Button>
              </span>
            )
          )}
        </div>
        {end === "failed" && p?.detail && (
          <Collapse open={notes} id={listId}>
            <p className="max-h-48 overflow-y-auto border-t px-4 py-3 font-mono text-[12px] text-muted-foreground [overflow-wrap:anywhere]">{p.detail}</p>
          </Collapse>
        )}
        {end === "ready" &&
          (trials.data?.can_try ? (
            <Trials object={d.id} data={trials.data} load={() => void trials.load()} held={p?.trials_held} />
          ) : (
            trials.data && !!p?.trials?.total && <p className="border-t px-4 py-2 text-[13px] text-muted-foreground">{t.tried(p.trials.done, p.trials.total)}</p>
          ))}
        {end === "ready" && list.length > 0 && (
          <div className="border-t">
            <button
              type="button"
              aria-expanded={notes}
              aria-controls={listId}
              onClick={() => setNotes(!notes)}
              className="flex w-full items-center gap-1.5 px-4 py-2 text-left text-[13px] text-muted-foreground hover:text-foreground"
            >
              {t.notes(list.length)}
              <ChevronDown size={14} className={cn("transition-transform", notes && "rotate-180")} aria-hidden />
            </button>
            <Collapse open={notes} id={listId}>
              <ul className="max-h-48 list-disc space-y-1 overflow-y-auto pb-3 pl-8 pr-4 text-[13px] text-muted-foreground">
                {list.map((n) => (
                  <li key={n} className="[overflow-wrap:anywhere]">
                    {n}
                  </li>
                ))}
              </ul>
            </Collapse>
          </div>
        )}
      </section>}
    </Collapse>
  );
}

// PrepareRow is the preparation in the answer that started or offered it: one line, the card over the prompt
// box tells the rest.
export function PrepareRow({ d, id, error, label, onStart }: { d: Draft; id?: string; error?: string; label: string; onStart?: () => Promise<void> }) {
  const u = useT();
  const w = wayOf(d);
  const [pressed, setPressed] = useState(false);
  const name = w?.tr.prepare?.label || label;
  const mine = !!id && w?.p?.id === id;
  const running = mine && w!.running;
  const offered = !id && !error;
  const state = error ? `${u.start.refused}: ${error}` : running ? u.prepare.running : mine ? u.prepare[w!.p!.state === "running" ? "ready" : w!.p!.state] : offered ? (w && needed(d) ? u.start.offered : u.start.done) : u.start.done;
  return (
    <section aria-label={name} className="my-3 overflow-hidden rounded-xl border bg-card">
      <div className="flex min-h-[58px] items-center gap-3 px-4 py-2.5">
        <div className="min-w-0 flex-1" role="status">
          <h4 className="truncate text-[14px] font-medium">{name}</h4>
          <p className="text-[13px] text-muted-foreground [overflow-wrap:anywhere]">{state}</p>
        </div>
        {offered && onStart && needed(d) && !w!.running && !early(d) && (
          <Button
            size="sm"
            disabled={pressed}
            onClick={async () => {
              setPressed(true);
              await onStart();
              setPressed(false);
            }}
          >
            {u.start.start} <ArrowRight size={14} aria-hidden />
          </Button>
        )}
      </div>
    </section>
  );
}
