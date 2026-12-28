import { useEffect, useId, useRef, useState } from "react";
import { Check, ChevronRight, CircleHelp, Minus, X } from "lucide-react";
import { Button } from "../arc/button/button";
import { Checkbox } from "../arc/checkbox/checkbox";
import { formatDateTime, useT } from "@/i18n";
import type { Messages } from "@/i18n/en";
import { api, type ChangeStep, type StepEnd, type Wait } from "@/lib/api";
import { cn } from "@/lib/utils";

// words is what became of a step, for people; asked – while its question is open, when an unticked step is still a choice.
function words(s: StepEnd, all: StepEnd[], t: Messages, asked = false): string {
  const w = t.blocks.step;
  const of = all.find((x) => x.id === s.detail)?.title ?? s.detail ?? "";
  switch (s.state) {
    case "declined":
      if (s.reason === "needs") return w.offNeeds(of);
      if (s.reason === "important") return w.offImportant(of);
      return asked ? w.off : w.person;
    case "skipped":
      return s.reason === "needs" ? w.needs(of) : s.reason === "value" ? w.value(of) : w.condition;
    case "not_run":
      return s.reason === "important" ? w.importantLost(of) : s.reason === "shadow" ? w.shadow : w.stopped;
    case "refused":
      return s.detail ? `${w.refused}: ${s.detail}` : w.refused;
    case "done":
    case "unknown":
    case "rejected":
    case "waiting":
    case "planned":
      return w[s.state];
  }
  return "";
}

const failed = (s: StepEnd) => s.state === "refused" || s.state === "unknown" || (s.state === "skipped" && s.reason !== "condition") || (s.state === "not_run" && s.reason === "important");

function Mark({ s }: { s: StepEnd }) {
  const Icon = s.state === "done" ? Check : s.state === "unknown" ? CircleHelp : s.state === "refused" ? X : Minus;
  return <Icon size={16} aria-hidden className={cn("mt-0.5 shrink-0", s.state === "done" ? "text-success" : s.state === "unknown" ? "text-warning" : s.state === "refused" ? "text-destructive" : "text-faint")} />;
}

// StepsDone are the steps of a run with what became of each.
export function StepsDone({ steps, all = steps, className }: { steps: StepEnd[]; all?: StepEnd[]; className?: string }) {
  const t = useT();
  return (
    <ul className={cn("space-y-1.5 text-ui", className)}>
      {steps.map((s) => (
        <li key={s.id} className="flex min-w-0 gap-2.5">
          <Mark s={s} />
          <span className="min-w-0 [overflow-wrap:anywhere]">
            {s.title}
            {s.by === "model" && s.target && ` · ${s.target}`}
            <span className={cn("text-small", failed(s) ? "text-foreground" : "text-faint")}>
              {" · "}
              {words(s, all, t)}
            </span>
          </span>
        </li>
      ))}
    </ul>
  );
}

const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));

// named is a value with the name the system has for it: "In progress · 31".
const named = (s: ChangeStep, k: string, v: unknown) => (s.shown?.[k] ? `${s.shown[k]} · ${show(v)}` : show(v));

// worded puts words in the place of what a step before is still to give: a mark of the core never goes to a person.
const worded = (s: ChangeStep, text: string, all: StepEnd[], t: Messages) =>
  (s.later ?? []).reduce((out, v) => out.replaceAll(v.mark, `[${t.blocks.laterValue(all.find((x) => x.id === v.step)?.title ?? v.step)}]`), text);

// Value is a value in the details, with what is still to come standing apart from the words of the agent.
function Value({ s, text, all }: { s: ChangeStep; text: string; all: StepEnd[] }) {
  const t = useT();
  const later = s.later ?? [];
  if (!later.some((v) => text.includes(v.mark))) return text;
  return text.split(new RegExp(`(${[...new Set(later.map((v) => v.mark))].join("|")})`)).map((part, i) => {
    const v = later.find((x) => x.mark === part);
    return v ? (
      <span key={i} className="rounded-md border border-dashed px-1.5 py-px text-small text-muted-foreground">
        {t.blocks.laterValue(all.find((x) => x.id === v.step)?.title ?? v.step)}
      </span>
    ) : (
      part
    );
  });
}

// facts are what the core itself says of a change, apart from the values the agent wrote.
function facts(s: ChangeStep, t: Messages): [string, string][] {
  const c = s.change;
  if (!c) return [];
  return (
    [
      [t.blocks.changeTarget, c.target || s.later?.find((v) => `${v.step}.${v.field}` === c.target_from)?.mark],
      [t.blocks.changeTo, c.recipient_title ?? c.recipient],
      [t.blocks.changeAs, c.acts_as ?? t.blocks.changeOwnKey],
      [t.blocks.changeWhere, c.address?.replace(/^https?:\/\//, "")],
    ] as [string, string | undefined][]
  ).filter((x): x is [string, string] => !!x[1]);
}

// brief is a step in one line: what is changed and the values, each once. Everything is in the details.
function brief(s: ChangeStep, all: StepEnd[], t: Messages): string {
  const c = s.change;
  return [...new Set([c?.target, c?.recipient_title, ...Object.entries(s.args ?? {}).filter(([, v]) => !c?.recipient || v !== c.recipient).map(([k, v]) => worded(s, s.shown?.[k] ?? show(v), all, t).replace(/\s+/g, " "))].filter(Boolean))].join(" · ");
}

// Steps is a question about several changes: a tick each, exactly what goes under it, and one answer for all. What falls
// away with an unticked step is said by the core (preview), never guessed here. why – why this person does not answer.
export function Steps({
  wait,
  why,
  onAnswer,
  preview = (ids) => api<{ steps: ChangeStep[] }>("POST", `/waits/${wait.id}/preview`, { steps: ids }).then((r) => r.steps),
  className,
}: {
  wait: Wait;
  why?: string;
  onAnswer: (approve: boolean, steps?: string[]) => Promise<void>;
  preview?: (ids: string[]) => Promise<ChangeStep[]>;
  className?: string;
}) {
  const t = useT();
  const base = useId();
  const given = wait.steps ?? [];
  const asked = given.filter((s) => s.state === "waiting").map((s) => s.id);
  // what the person unticked by hand; what falls with it comes back once the step is ticked again
  const [off, setOff] = useState<string[]>([]);
  const [seen, setSeen] = useState<ChangeStep[]>(given);
  const [open, setOpen] = useState<string[]>(asked.length <= 2 ? asked : []);
  const [busy, setBusy] = useState<"yes" | "no">();
  const [looking, setLooking] = useState(false);
  const [error, setError] = useState(false);
  const turn = useRef(0);
  // the plan moved on while the card was open: a key was taken back, a step is gone
  const plan = given.map((s) => s.id + s.state).join();
  useEffect(() => {
    turn.current++;
    setOff([]);
    setSeen(given);
    setLooking(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [plan]);

  const toggle = (id: string) => {
    const next = off.includes(id) ? off.filter((x) => x !== id) : [...off, id];
    const mine = ++turn.current;
    const [wasOff, wasSeen] = [off, seen];
    setOff(next);
    setLooking(true);
    setError(false);
    preview(asked.filter((x) => !next.includes(x)))
      .then((steps) => mine === turn.current && setSeen(steps))
      .catch(() => {
        if (mine !== turn.current) return;
        setOff(wasOff);
        setSeen(wasSeen);
        setError(true);
      })
      .finally(() => mine === turn.current && setLooking(false));
  };
  const answer = (yes: boolean) => {
    setBusy(yes ? "yes" : "no");
    void onAnswer(yes, yes ? ticked : undefined).finally(() => setBusy(undefined));
  };

  const past = given.filter((s) => !asked.includes(s.id));
  const ticked = seen.filter((s) => s.state === "waiting").map((s) => s.id);
  const owner = given.some((s) => asked.includes(s.id) && s.change);
  return (
    <div role="region" aria-label={t.blocks.several} className={cn("overflow-hidden rounded-xl border bg-card shadow-[var(--elevation-raised)]", className)}>
      <div className="px-4 pt-3.5">
        <h3 className="text-item font-semibold">{t.blocks.several}</h3>
        <p className="mt-0.5 text-small text-faint">
          {why ? "" : `${t.blocks.severalHint} · `}
          {t.canvas.confirmUntil(formatDateTime(wait.deadline))}
        </p>
      </div>
      {past.length > 0 && (
        <div className="mx-4 mt-3">
          <StepsDone steps={past} all={given} />
        </div>
      )}
      <ul className="mx-4 mt-3 max-h-[46vh] divide-y overflow-y-auto rounded-lg border bg-surface/60">
        {asked.map((id) => {
          const s = seen.find((x) => x.id === id) ?? given.find((x) => x.id === id)!;
          const byHand = off.includes(id);
          const on = s.state === "waiting" && !byHand;
          // a step that fell with another cannot be ticked alone
          const fell = !byHand && s.state === "declined";
          const shown = open.includes(id);
          const said = byHand && s.state === "waiting" ? t.blocks.step.off : s.state === "waiting" ? "" : words(s, seen, t, true);
          const rows = [...facts(s, t), ...Object.entries(s.args ?? {}).map(([k, v]) => [k, named(s, k, v)] as [string, string])];
          return (
            <li key={id} className="px-3.5 py-2.5">
              <div className="flex min-w-0 items-start gap-2.5">
                {/* the box is 44px to be hit with a finger: the margins keep the square on the line of the title */}
                {!why && <Checkbox className="-mb-3 -ml-3 -mr-2 -mt-[7px]" checked={on} disabled={fell || !!busy} onCheckedChange={() => toggle(id)} aria-labelledby={`${base}-${id}`} />}
                <button
                  type="button"
                  aria-expanded={shown}
                  aria-label={t.blocks.showArgs(s.title)}
                  onClick={() => setOpen((o) => (o.includes(id) ? o.filter((x) => x !== id) : [...o, id]))}
                  className="flex min-w-0 flex-1 items-start gap-2 text-left outline-none focus-visible:underline"
                >
                  <span className="min-w-0 flex-1">
                    <span id={`${base}-${id}`} className={cn("text-ui font-medium [overflow-wrap:anywhere]", !on && "text-muted-foreground")}>
                      {s.title}
                    </span>
                    {s.important && (
                      <span title={t.blocks.importantHint} className="ml-2 rounded-md border px-1.5 py-px text-caption text-muted-foreground">
                        {t.blocks.important}
                      </span>
                    )}
                    {/* one line under the title always: what goes, or why it does not */}
                    <span className="block truncate text-small text-faint">
                      {said || brief(s, given, t) || " "}
                    </span>
                  </span>
                  <ChevronRight size={16} aria-hidden className={cn("mt-0.5 shrink-0 text-faint transition-transform duration-150", shown && "rotate-90")} />
                </button>
              </div>
              {shown && (
                <dl className={cn("mt-2 space-y-1.5 text-ui", !why && "sm:pl-7")}>
                  {rows.map(([k, v], i) => (
                    // a phone has no room for two columns: the name goes above its value
                    <div key={k + i} className="grid grid-cols-1 gap-0.5 sm:grid-cols-[minmax(0,7rem)_minmax(0,1fr)] sm:gap-3">
                      <dt className="truncate text-muted-foreground">{k}</dt>
                      <dd className="whitespace-pre-wrap [overflow-wrap:anywhere]">
                        <Value s={s} text={v} all={given} />
                      </dd>
                    </div>
                  ))}
                </dl>
              )}
            </li>
          );
        })}
      </ul>
      {owner && <p className="mx-4 mt-2 text-small text-faint">{t.blocks.changeHint}</p>}
      <div className="flex min-h-[52px] flex-wrap items-center justify-end gap-2 px-4 py-2.5">
        {why ? (
          <span className="text-ui text-faint">{why}</span>
        ) : (
          <>
            <span role="status" className="mr-auto text-small text-destructive">
              {error ? t.journal.failed : ""}
            </span>
            <Button size="sm" variant="secondary" disabled={!!busy} loading={busy === "no"} onClick={() => answer(false)}>
              {t.blocks.deny}
            </Button>
            <Button size="sm" disabled={!!busy || looking || ticked.length === 0} loading={busy === "yes"} onClick={() => answer(true)}>
              {t.blocks.allowSome(ticked.length, asked.length)}
            </Button>
          </>
        )}
      </div>
    </div>
  );
}
