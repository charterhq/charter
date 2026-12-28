import { ArrowRight, Check, ChevronDown, CircleAlert, CircleDashed, LoaderCircle, RotateCcw } from "lucide-react";
import { useEffect, useId, useMemo, useState } from "react";
import { SystemDialog, systemActionsOf } from "../agents/Systems";
import { Button } from "../arc/button/button";
import { Collapse } from "../blocks/Collapse";
import { Shimmer } from "../blocks/Shimmer";
import { useT } from "@/i18n";
import { agentSystem, type Of, type SystemItem } from "@/lib/api";
import { refreshViews, say, startPrepare, stopPrepare, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { asksOf, early, needed, outcome, PREPARE, startable, stepNow, wayOf } from "./next";
import { Trials, useTrials } from "./Trials";

// The preparation of a transition (spec 031): the core runs the steps of the package one after another, the
// person presses once and sees how it goes. Words of the steps come from the package.

// PrepareButton starts it; while it goes the button shows that and nothing can be pressed twice. It is never the
// main one: that stands in the answer that offers the preparation.
export function PrepareButton({ d }: { d: Draft }) {
  const w = wayOf(d);
  if (!w || early(d) || asksOf(d).length) return null;
  const busy = w.running || d.preparing === w.tr.to;
  return (
    <Button size="sm" variant="secondary" disabled={busy || (w.tr.requires === "complete" && !!d.missing.length)} loading={busy} onClick={() => void startPrepare(w.tr.to)}>
      {w.tr.prepare!.label}
    </Button>
  );
}

// shown says the card is open: the header then leaves the button to it.
export const shown = (d: Draft) => !!wayOf(d)?.running || !!outcome(d) || !!asksOf(d).length;

// PrepareCard stands over the prompt box: the steps while it goes, then what came of it. act – the panel with
// the button of the transition is closed, so the card has it.
export function PrepareCard({ d, move }: { d: Draft; move?: React.ReactNode }) {
  const all = useT();
  const t = all.prepare;
  const w = wayOf(d);
  const room = d.rooms.find((r) => r.id === d.room);
  // the questions stand on a card of their own, in the place of what they hold
  const end = asksOf(d).length ? undefined : outcome(d);
  const open = !!w && (w.running || !!end);
  const [notes, setNotes] = useState(false);
  const listId = useId();
  const trials = useTrials(d.id, end === "ready", `${w?.p?.id}:${d.rev}`);
  const p = w?.p;
  const steps = [...(p?.first ? [{ scenario: p.first, label: d.actions?.find((a) => a.scenario === p.first)?.label ?? p.first }] : []), ...(w?.tr.prepare?.steps ?? [])];
  const at = steps.findIndex((s) => s.scenario === p?.step);
  const list = w?.tr.notes ?? [];
  // the package is ready, and the agent may not yet do a part of its work: that goes before "ready"
  const unallowed = end === "ready" ? (w?.tr.midway ?? []) : [];
  const waits = unallowed.filter((m) => m.held === "agreement");
  const allow = useAllow(d);
  const title = w?.running ? (p?.repairing ? t.repairing : t.running) : unallowed.length ? t.unallowed : end ? t[end] : "";
  const why =
    unallowed.length ? (allow.noEvent ? t.unallowedNoEvent : waits.length ? t.unallowedText(waits.map((m) => m.title).join(", ")) : t.unallowedNever(unallowed.map((m) => m.title).join(", "))) : end === "blocked" ? p?.problems?.join("; ") : end === "failed" ? (p?.reason === "invalid" ? t.invalid : t.error) : end === "stopped" ? (p?.reason === "changed" ? t.changed : t.interrupted) : end === "outdated" ? t.outdatedText : undefined;
  const detail = end === "failed" ? p?.detail : end === "outdated" ? w?.tr.arguments?.join("\n") : undefined;
  return (
    <Collapse open={open}>
      {/* nothing is left behind a closed card for a screen reader to find */}
      {open && <section aria-label={w?.tr.prepare?.label} className="mx-auto mb-4 w-full max-w-[680px] overflow-hidden rounded-xl border bg-card shadow-[var(--elevation-raised)]">
        <div className={cn("flex min-h-[58px] items-center gap-3 px-4 py-2.5", (end === "blocked" || end === "outdated" || !!unallowed.length) && "max-sm:flex-wrap")}>
          {w?.running ? (
            <LoaderCircle size={18} className="shrink-0 animate-spin text-muted-foreground motion-reduce:animate-none" aria-hidden />
          ) : unallowed.length ? (
            <CircleAlert size={18} className="shrink-0 text-muted-foreground" aria-hidden />
          ) : end === "ready" ? (
            <Check size={18} className="shrink-0 text-success" aria-hidden />
          ) : (
            <CircleAlert size={18} className={cn("shrink-0", end === "stopped" || end === "outdated" ? "text-muted-foreground" : "text-destructive")} aria-hidden />
          )}
          <div className={cn("min-w-0 flex-1", (end === "blocked" || end === "outdated" || !!unallowed.length) && "max-sm:basis-[calc(100%-40px)]")} role="status">
            <h4 className="text-item font-medium [overflow-wrap:anywhere]">{w?.running ? <Shimmer active>{title}</Shimmer> : title}</h4>
            {w?.running ? (
              <ol className="mt-0.5 flex flex-wrap gap-x-3 text-ui text-muted-foreground">
                {steps.map((s, i) => (
                  <li key={s.scenario} aria-current={i === at ? "step" : undefined} className={cn("flex items-center gap-1", i === at && "text-foreground")}>
                    {i < at ? <Check size={12} className="text-success" aria-label={t.stepDone} /> : <CircleDashed size={12} aria-hidden />}
                    {s.label}
                  </li>
                ))}
              </ol>
            ) : (
              <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">
                {why ?? t.readyText}
                {detail && (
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
            waits.length && !allow.noEvent ? (
              <span className="flex shrink-0 items-center gap-2 max-sm:w-full max-sm:pl-[30px]">
                <Button size="sm" loading={allow.busy} onClick={() => void allow.open(waits.map((m) => m.function))}>
                  {t.allow}
                </Button>
                {move}
              </span>
            ) : (
              move
            )
          ) : (
            end && (
              <span className={cn("flex shrink-0 items-center gap-2", (end === "blocked" || end === "outdated" || !!unallowed.length) && "max-sm:w-full max-sm:pl-[30px]")}>
              {/* what holds it is for the conversation: the builder goes through it with the person */}
              {end === "blocked" && room && !d.reading && (
                <Button size="sm" variant={stepNow(d).kind === "blocked" ? "primary" : "secondary"} disabled={room.running} onClick={() => void say(room.id, all.start.ask(w!.tr.prepare!.label))}>
                  {all.start.askAction}
                </Button>
              )}
              <Button size="sm" variant={end === "outdated" ? "primary" : "secondary"} aria-label={end === "outdated" ? w!.tr.prepare!.label : t.again} disabled={!!d.preparing} onClick={() => void startPrepare(w!.tr.to)}>
                <RotateCcw size={13} aria-hidden /> {end === "blocked" && room ? null : end === "outdated" ? w!.tr.prepare!.label : t.again}
              </Button>
              </span>
            )
          )}
        </div>
        {detail && (
          <Collapse open={notes} id={listId}>
            <p className="max-h-48 overflow-y-auto border-t px-4 py-3 font-mono text-small whitespace-pre-line text-muted-foreground [overflow-wrap:anywhere]">{detail}</p>
          </Collapse>
        )}
        {end === "ready" &&
          (trials.data?.can_try ? (
            <Trials object={d.id} data={trials.data} load={() => void trials.load()} held={p?.trials_held} />
          ) : (
            trials.data && !!p?.trials?.total && <p className="border-t px-4 py-2 text-ui text-muted-foreground">{t.tried(p.trials.done, p.trials.total)}</p>
          ))}
        {end === "ready" && list.length > 0 && (
          <div className="border-t">
            <button
              type="button"
              aria-expanded={notes}
              aria-controls={listId}
              onClick={() => setNotes(!notes)}
              className="flex w-full items-center gap-1.5 px-4 py-2 text-left text-ui text-muted-foreground hover:text-foreground"
            >
              {t.notes(list.length)}
              <ChevronDown size={14} className={cn("transition-transform", notes && "rotate-180")} aria-hidden />
            </button>
            <Collapse open={notes} id={listId}>
              <ul className="max-h-[min(12rem,20dvh)] list-disc space-y-1 overflow-y-auto pb-3 pl-8 pr-4 text-ui text-muted-foreground">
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
      {allow.dialog}
    </Collapse>
  );
}

// useAllow opens the card of the system with the changes the agent waits for already set to go by themselves. noEvent –
// the core cannot allow them yet: no event has said what the agent changes.
function useAllow(d: Draft) {
  const [asked, setAsked] = useState<{ it: SystemItem; auto: string[] }>();
  const [busy, setBusy] = useState(false);
  const [noEvent, setNoEvent] = useState(false);
  useEffect(() => setNoEvent(false), [d.id, d.rev]);
  const of: Of = useMemo(() => ({ agent: d.work?.agent ?? "draft", object: d.id }), [d.work?.agent, d.id]);
  const actions = useMemo(() => systemActionsOf(of, refreshViews), [of]);
  const open = async (functions: string[]) => {
    const [system] = functions[0].split(".");
    const auto = functions.filter((f) => f.startsWith(`${system}.`)).map((f) => f.slice(system.length + 1));
    setBusy(true);
    try {
      const it = await agentSystem(of, system);
      if (it.functions.some((f) => auto.includes(f.name) && f.auto_allowed)) setAsked({ it, auto });
      else setNoEvent(true);
    } catch {
      // the card stays as it was: the person presses again
    } finally {
      setBusy(false);
    }
  };
  return { open, busy, noEvent, dialog: <SystemDialog item={asked?.it} auto={asked?.auto} onClose={() => (setAsked(undefined), refreshViews())} actions={actions} /> };
}

// PrepareRow is the preparation in the answer that started or offered it: one line, the card over the prompt
// box tells the rest.
export function PrepareRow({ d, id, error, label, main, last, onStart }: { d: Draft; id?: string; error?: string; label: string; main: boolean; last: boolean; onStart?: () => Promise<void> }) {
  const u = useT();
  const w = wayOf(d);
  const [pressed, setPressed] = useState(false);
  const name = w?.tr.prepare?.label || label;
  // the answers on the card go on with it under an id of its own: the last answer speaks of the one that goes now
  const mine = !!id && !!w?.p && (last || w.p.id === id);
  const running = mine && w!.running;
  const offered = !id && !error;
  const state = error ? `${u.start.refused}: ${error}` : running ? u.prepare.running : mine ? (asksOf(d).length ? u.prepare.questions(asksOf(d).length) : u.prepare[w!.p!.state === "running" ? "ready" : w!.p!.state]) : offered ? (w && needed(d) ? (onStart ? u.start.offered : u.start.past) : u.start.done) : u.start.done;
  return (
    <section aria-label={name} className="my-3 overflow-hidden rounded-xl border bg-card">
      <div className="flex min-h-[58px] items-center gap-3 px-4 py-2.5">
        <div className="min-w-0 flex-1" role="status">
          <h4 className="truncate text-item font-medium">{name}</h4>
          <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">{state}</p>
        </div>
        {offered && onStart && startable(d, PREPARE) && (
          <Button
            size="sm"
            variant={main ? "primary" : "secondary"}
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
