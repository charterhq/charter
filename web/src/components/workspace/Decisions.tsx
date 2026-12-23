import { Check, CircleDashed, RefreshCw } from "lucide-react";
import { useEffect, useState } from "react";
import { Button } from "../arc/button/button";
import { Approval } from "../blocks/Approval";
import { Collapse } from "../blocks/Collapse";
import { PublishIntegrations } from "../PublishIntegrations";
import { formatDateTime, useT } from "@/i18n";
import type { PublishSummary, Wait } from "@/lib/api";
import { answerWait, say, startAction, startTransition, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { needed, PrepareButton, wayOf } from "./Prepare";

// What people decide about an object: the way to its next stage, the checks they start over it, and the
// card that asks to confirm. Every word about the object comes from the package.

// The transition out of the current stage, if the package has one, and its open wait.
export function next(d: Draft) {
  const here = d.stages[d.stage]?.id;
  const tr = d.transitions.find((x) => x.from === here);
  const wait = tr ? d.waits.find((w) => w.to === tr.to) : undefined;
  return { tr, wait };
}

// Move starts the transition: the core prepares its parameters, people confirm them over the prompt box.
export function Move({ d }: { d: Draft }) {
  const t = useT();
  const { tr, wait } = next(d);
  if (!tr || wait) return null;
  if (needed(d)) return <PrepareButton d={d} />;
  const preparing = d.moving === tr.to;
  const why = holds(d, t);
  return (
    // a disabled button gets no hover, so the hint sits on a wrapper
    <span title={why ?? tr.hint} className="shrink-0">
      <Button size="sm" disabled={!!why || preparing} loading={preparing} onClick={() => void startTransition(tr.to)}>
        {preparing ? t.canvas.confirmPreparing : tr.label || t.canvas.move}
      </Button>
    </span>
  );
}

// holds says why the transition cannot start now, or nothing.
export function holds(d: Draft, t: ReturnType<typeof useT>): string | undefined {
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
  return tr.problems?.length ? tr.problems.join("\n") : undefined;
}

// Actions are the scenarios of the package people start over the object, reviews say: a chip each,
// with whether it looked at the state as it is now. What they wrote comes back as fields and views.
export function Actions({ d }: { d: Draft }) {
  const t = useT();
  // over the draft of a published agent only the checks that make sense there
  // the steps of the preparation run by its one button
  const steps = wayOf(d)?.tr.prepare?.steps ?? [];
  const actions = d.work ? d.actions.filter((a) => !a.problems?.length) : d.actions.filter((a) => !steps.some((s) => s.scenario === a.scenario));
  // one that cannot start yet says what holds it, in place, and the agent of the conversation helps with it
  const [asked, setAsked] = useState<string>();
  const held = actions.find((a) => a.scenario === asked && a.problems?.length && !a.running);
  const room = d.rooms.find((r) => r.id === d.room);
  if (!actions.length) return null;
  return (
    <div className="mb-4">
    <div className="flex flex-wrap gap-1.5">
      {actions.map((a) => {
        const state = a.running ? t.canvas.actionRunning : !a.ran ? t.canvas.actionNever : a.stale ? t.canvas.actionStale : t.canvas.actionFresh;
        const fresh = !a.running && a.ran > 0 && !a.stale;
        return (
          <button
            key={a.scenario}
            type="button"
            disabled={a.running}
            aria-expanded={a.problems?.length ? held === a : undefined}
            onClick={() => (a.problems?.length ? setAsked(held === a ? undefined : a.scenario) : void startAction(a.scenario))}
            title={`${a.label}: ${state}`}
            className="flex items-center gap-1.5 rounded-full border bg-card px-2.5 py-1 text-[12px] text-muted-foreground hover:text-foreground disabled:opacity-70"
          >
            {a.running ? (
              <RefreshCw size={12} className="animate-spin" aria-hidden />
            ) : fresh ? (
              <Check size={12} className="text-success" aria-hidden />
            ) : (
              <CircleDashed size={12} aria-hidden />
            )}
            {a.label}
          </button>
        );
      })}
    </div>
    {held && (
      <div role="region" aria-label={held.label} className="mt-2 rounded-xl border bg-surface/50 px-3.5 py-3 text-[12.5px]">
        <ul className="max-h-48 space-y-1.5 overflow-y-auto text-muted-foreground">
          {held.problems!.map((p) => (
            <li key={p} className="line-clamp-3 [overflow-wrap:anywhere]">{p}</li>
          ))}
        </ul>
        {room && !d.reading && (
          <Button size="sm" variant="secondary" className="mt-3" disabled={room.running} onClick={() => { setAsked(undefined); void say(room.id, t.start.ask(held.label)); }}>
            {t.start.askAction}
          </Button>
        )}
      </div>
    )}
    </div>
  );
}

// Confirm shows what the transition will do, exactly the parameters the core will send, and lets the
// people in its approvers answer. It stands over the prompt box while the wait is open.
export function Confirm({ d }: { d: Draft }) {
  const t = useT();
  const { tr, wait } = next(d);
  const [last, setLast] = useState<Wait | undefined>(wait);
  useEffect(() => {
    if (wait) setLast(wait);
  }, [wait]);
  const w = wait ?? last;
  const roles = w?.approvers ?? tr?.approvers ?? ["owner"];
  // a role by the approvers of the scenario; the platform answers any wait, and the core checks again
  const mine = d.members.some((m) => m.person === d.me && roles.includes(m.role)) || !!d.platform;
  const to = d.stages.find((s) => s.id === w?.to)?.title ?? w?.to ?? "";
  const title = w?.summary ? t.canvas.publishTitle(w.summary.agent, w.summary.version) : t.canvas.confirmTitle(to);
  const [busy, setBusy] = useState(false);
  const answer = async (approve: boolean) => {
    if (!w) return;
    setBusy(true);
    await answerWait(w, approve);
    setBusy(false);
  };
  return (
    <Collapse open={!!wait}>
      {w && (
        <div className="mx-auto mb-4 max-h-[52vh] w-full max-w-[680px] overflow-y-auto rounded-xl border bg-card px-4 py-4 shadow-[var(--elevation-raised)]" role="region" aria-label={title}>
          <h3 className="text-[15px] font-semibold [overflow-wrap:anywhere]">{title}</h3>
          <p className="mt-0.5 text-[13px] text-faint">
            {w.summary ? t.canvas.publishWhat : t.canvas.confirmWhat(w.tool ?? "")} · {t.canvas.confirmUntil(formatDateTime(w.deadline))}
          </p>
          {/* the publish summary is a few rows and is read whole; raw action arguments may be long */}
          <dl className={cn("mt-3 space-y-1.5 rounded-lg border bg-surface/60 px-3.5 py-3 text-[13px]", !w.summary && "max-h-56 overflow-y-auto")}>
            {(w.summary ? summaryRows(w.summary, t) : Object.entries(w.action ?? {})).map(([k, v]) => (
              // a phone has no room for two columns: the name goes above its value
              <div key={k} className="grid grid-cols-1 gap-0.5 sm:grid-cols-[minmax(0,9rem)_minmax(0,1fr)] sm:gap-3">
                <dt className="truncate text-muted-foreground">{k}</dt>
                <dd className="whitespace-pre-wrap [overflow-wrap:anywhere]">{typeof v === "string" ? v : JSON.stringify(v, null, 2)}</dd>
              </div>
            ))}
          </dl>
          {d.work && w.summary && (
            <p className="mt-2 px-1 text-[12.5px] text-faint">
              {t.ws.changes.publishes(d.work.files.length)}: <span className="font-mono text-[12px] text-muted-foreground">{d.work.files.map((f) => f.path).join(", ")}</span>
            </p>
          )}
          {w.summary?.integrations && <PublishIntegrations items={w.summary.integrations} />}
          <div className="mt-3 flex flex-wrap items-center justify-end gap-2">
            {mine ? (
              <>
                <Button variant="secondary" disabled={busy} onClick={() => void answer(false)}>
                  {t.canvas.cancel}
                </Button>
                <Button loading={busy} onClick={() => void answer(true)}>
                  {(w.summary && tr?.label) || t.canvas.confirmSend}
                </Button>
              </>
            ) : (
              <span className="text-[13px] text-faint">{t.canvas.confirmWaiting(roles.join(", "))}</span>
            )}
          </div>
        </div>
      )}
    </Collapse>
  );
}

// Approvals are the actions of the talk that wait for a person, a card each over the prompt box.
export function Approvals({ d }: { d: Draft }) {
  const t = useT();
  const [last, setLast] = useState(d.waits);
  useEffect(() => {
    if (d.waits.length) setLast(d.waits);
  }, [d.waits]);
  return (
    <Collapse open={d.waits.length > 0}>
      <div className="mx-auto w-full max-w-[680px] space-y-2 pb-4">
        {(d.waits.length ? d.waits : last).map((w) => (
          <Approval key={w.id} wait={w} why={d.reading || w.distinct ? t.blocks.approveOther : w.approvers?.length && !w.approvers.includes("owner") ? t.canvas.confirmWaiting(w.approvers.join(", ")) : undefined} onAnswer={(yes) => answerWait(w, yes)} />
        ))}
      </div>
    </Collapse>
  );
}

// summaryRows puts what a publication does into the rows of the confirmation: the agent, where it
// starts, what it may call and as whom, the connections and their status.
function summaryRows(p: PublishSummary, t: ReturnType<typeof useT>): [string, string][] {
  const list = (xs: string[]) => (xs.length ? xs.join("\n") : t.canvas.publishNone);
  return [
    [t.canvas.publishAgent, `${p.agent} ${p.version} · ${p.new ? t.canvas.publishNew : t.canvas.publishNext}`],
    [t.canvas.publishLaunches, list(p.launches)],
    [t.canvas.publishTools, list(p.tools.map((x) => (x.functions.length ? `${x.tool}: ${x.functions.join(", ")}` : x.tool)))],
    [t.canvas.publishIdentities, list(p.identities)],
    [t.canvas.publishConnections, list(p.connections.map((c) => `${c.name} · ${t.canvas.publishMode(c.effective)}${c.pending.length ? ` · ${t.canvas.publishPending(c.pending)}` : ""}`))],
    [t.canvas.publishModel, p.model_class],
    [
      t.canvas.publishSkills,
      list(
        (p.skills ?? []).map(
          (s) =>
            (s.source ? t.canvas.publishSkillFrom(s.name, s.source, s.version) : t.canvas.publishSkillPackage(s.name)) +
            (s.owner_version ? ` · ${t.canvas.publishSkillOwner(s.owner_version)}` : ""),
        ),
      ),
    ],
    // most agents run no scripts: the row is there only when the package has some
    ...(!p.functions?.length ? [] : [[
      t.canvas.publishScripts,
      list(
        p.functions.map(
          (f) =>
            `${f.name} · ${f.runtime}${(f.pools ?? []).map((p) => ` · ${t.canvas.publishScriptPool(p.name, p.runner)}`).join("")}` +
            `${f.visible === false ? ` · ${t.canvas.publishScriptHidden}` : ""}\n` +
            [f.skill && f.commit ? t.canvas.publishScriptFrom(f.path, f.skill, f.commit.slice(0, 8)) : f.path, shortDigest(f.digest)].join(" · ") +
            (f.endpoints.length ? "\n" + t.canvas.publishScriptReads(f.endpoints.map((e) => (e.origin ? `${e.name} (${e.origin}${e.prefixes.join(", ")})` : e.name)).join("; ")) : ""),
        ),
      ),
    ] as [string, string]]),
  ];
}

// shortDigest keeps the algorithm and 12 hex digits: enough to tell versions apart by eye.
function shortDigest(d: string): string {
  const [alg, hex] = d.includes(":") ? d.split(":", 2) : ["", d];
  return (alg ? alg + ":" : "") + hex.slice(0, 12);
}
