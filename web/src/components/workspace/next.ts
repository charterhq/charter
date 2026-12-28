import type { Transition, Preparation, Message, Question } from "@/lib/api";
import { t as words, type Messages } from "@/i18n";
import type { Draft } from "@/lib/store";
import { callsOf, lastAnswer, stepOf, type Step } from "@/lib/step";
import { asksIn, connectKey } from "./asks";

// What the draft waits for, read from what the core told: the way to the next stage, its preparation, and the
// one next step. Components draw it, nothing here does.

export const PREPARE = "@prepare";

// START_TOOL is the part of an answer that started a scenario over the object, on the word of the person: the
// core writes it with the run it made, or with why it made none, and adds the status when that run ends.
// Without either the answer only offers it: the button starts it.
export const START_TOOL = "charter.start_action";

// byMessage: what the person writes makes the move, there is nothing to press.
const byMessage = (x: Transition) => x.on === "message" && !x.action;

// The transition out of the current stage a person makes, if the package has one, and its open wait.
export function next(d: Draft) {
  const here = d.stages[d.stage]?.id;
  const tr = d.transitions.find((x) => x.from === here && !byMessage(x));
  const wait = tr ? d.waits.find((w) => w.to === tr.to) : undefined;
  return { tr, wait };
}

// reopens says that the next message opens the state again: a published agent is changed by asking.
export const reopens = (d: Draft) => d.transitions.some((x) => x.from === d.stages[d.stage]?.id && byMessage(x));

// holds says why the transition cannot start now, or nothing.
export function holds(d: Draft, t: Messages): string | undefined {
  const { tr } = next(d);
  if (!tr) return;
  // the draft of a published agent: only what the core would refuse, said before it is asked
  if (d.work && tr.action === "@publish") {
    if (d.work.stale) return t.ws.changes.stale(d.work.current);
    if (d.work.conflicts.length) return t.ws.changes.decide(d.work.conflicts.length);
    if (!d.work.files.length) return t.ws.changes.none;
    if (d.work.problems.length) return d.work.problems.join("\n");
  }
  if (tr.requires === "complete" && d.missing.length) return t.canvas.confirmIncomplete;
  if (tr.arguments?.length && tr.prepare && tr.arguments.length === tr.problems?.length) return t.prepare.outdatedText;
  return tr.problems?.length ? tr.problems.join("\n") : undefined;
}

// wayOf is the transition out of the current stage with its preparation. The draft of a published agent has
// none: nothing is built there.
export function wayOf(d: Draft): { tr: Transition; p?: Preparation; running: boolean } | undefined {
  const { tr } = next(d);
  if (!tr?.prepare || d.work) return;
  const p = d.preparation?.to === tr.to ? d.preparation : undefined;
  return { tr, p, running: p?.state === "running" };
}

// asksOf is what the preparation asks the person now: nothing while it goes, it reads the state then.
export function asksOf(d: Draft): Question[] {
  const w = wayOf(d);
  return !w || w.running ? [] : (w.tr.questions ?? []).filter((q) => !q.answer);
}

// clearedBy is what a person answered about a field: it holds over the field, which stays as it was.
export const clearedBy = (d: Draft, field: string) => d.transitions.flatMap((x) => x.questions ?? []).filter((q) => q.answer && q.about === field);

// needed says the button is still "prepare": something holds the transition, or the steps are going.
export const needed = (d: Draft) => {
  const w = wayOf(d);
  return !!w && (w.running || !!w.tr.problems?.length);
};

// early says there is nothing to prepare yet: the first step cannot start on what the draft has.
export const early = (d: Draft) => {
  const w = wayOf(d);
  const first = w?.tr.prepare?.steps[0]?.scenario;
  return !!w && !w.running && !!d.actions.find((a) => a.scenario === first)?.problems?.length;
};

// outcome is what the card says of a preparation that is over, nothing when there is nothing to say: the state
// has changed since, or the person stopped it themselves.
export function outcome(d: Draft): "ready" | "blocked" | "failed" | "stopped" | "outdated" | undefined {
  const w = wayOf(d);
  if (!w?.p || w.running) return;
  const held = !!w.tr.problems?.length;
  switch (w.p.state) {
    case "ready":
      return held ? (w.tr.arguments?.length ? "outdated" : undefined) : "ready";
    case "blocked":
      return held && w.p.rev === d.rev ? "blocked" : undefined;
    case "failed":
      return held ? "failed" : undefined;
    case "stopped":
      return held && w.p.reason ? "stopped" : undefined;
  }
}

const scenarioOf = (p: { input?: Record<string, unknown> }) => String(p.input?.scenario ?? "");

// startable says that the scenario of an offer can start now.
export function startable(d: Draft, scenario: string): boolean {
  if (scenario === PREPARE) return needed(d) && !wayOf(d)!.running && !early(d) && !asksOf(d).length;
  const a = d.actions.find((x) => x.scenario === scenario);
  return !!a && !a.running && !a.problems?.length && (!a.ran || !!a.stale);
}

// offerOf is the first thing an answer offers to start, or a result it waits to be asked about.
const offerOf = (d: Draft, m: Message | undefined) =>
  callsOf(m, START_TOOL).find((p) => (p.state === "output-available" ? (p.output as { status?: string } | undefined)?.status === "ok" && scenarioOf(p) !== PREPARE : startable(d, scenarioOf(p))))?.id;

// connectOf is the first connection the answer asks for that is still to make: by the card that looks at the
// core, and by the call until the card knows.
const connectOf = (d: Draft, m: Message | undefined) =>
  asksIn(m)
    .map((a) => ({ key: connectKey(a.asked), ok: d.connects?.[`${m!.run_id} ${connectKey(a.asked)}`] ?? a.ok }))
    .find((a) => !a.ok)?.key;

// stepNow is the one next step of the open draft.
export function stepNow(d: Draft): Step {
  const room = d.rooms.find((r) => r.id === d.room);
  const last = lastAnswer(room?.messages ?? []);
  const { tr } = next(d);
  return stepOf({
    waits: d.waits.length > 0 || !!d.moving,
    preparing: !!d.preparing || !!wayOf(d)?.running,
    questions: asksOf(d).length > 0,
    answering: !!room?.running,
    connect: d.reading ? undefined : connectOf(d, last),
    offer: d.reading ? undefined : offerOf(d, last),
    blocked: outcome(d) === "blocked",
    open: !!tr && !needed(d) && !holds(d, words()),
  });
}

// offeredBefore: the agent has offered the preparation in this thread and the talk went on; the button of that
// offer is gone with it.
export function offeredBefore(d: Draft): boolean {
  const room = d.rooms.find((r) => r.id === d.room);
  const all = room?.messages ?? [];
  const last = lastAnswer(all);
  const offers = (m: Message | undefined) => callsOf(m, START_TOOL).some((p) => scenarioOf(p) === PREPARE);
  // a long thread is read from its end: the offer may stand in what is not read yet
  return all.some((m) => m !== last && offers(m)) || (!!room?.earlier && !offers(last));
}
