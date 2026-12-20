import { useEntitlement } from "@/lib/entitlements";
import { Archive, Check, ChevronDown, CircleDashed, Copy, ExternalLink, Lock, Pencil, Plus, RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { AgentFlow } from "./AgentFlow";
import { Button } from "./arc/button/button";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { Collapse } from "./blocks/Collapse";
import { Boat } from "./Mascot";
import { StateView } from "./StateView";
import { formatDateTime, useT } from "@/i18n";
import { cn } from "@/lib/utils";
import type { PublishSummary, Stage, Wait } from "@/lib/api";
import { PublishIntegrations } from "./PublishIntegrations";
import { answerWait, archiveDraft, counted, label, newAgent, newFromThis, openDraft, refreshDrafts, rename, startAction, startTransition, useDraft, type Draft } from "@/lib/store";

// The canvas shows one artifact of a stage at a time: the first one is the state, drawn as the agent it
// describes; an artifact the package has a view for shows that view; the rest appear at their stage.
// The header holds the draft (its menu switches drafts), the stage, how full the state is and the next action.
// Every word about the object comes from the package: stage and artifact titles, labels, transitions.
type Open = { stage: number; artifact: number };

const kindAt = (stages: Stage[], o: Open) => stages[o.stage]?.artifacts?.[o.artifact]?.kind ?? "";
const titleAt = (stages: Stage[], o: Open) => stages[o.stage]?.artifacts?.[o.artifact]?.title ?? "";
// An artifact with a view opens before its stage too, as a read-only draft of what the state already says.
const early = (d: Draft, o: Open) => o.stage > d.stage && d.views.some((v) => v.id === kindAt(d.stages, o));

export function Canvas() {
  const t = useT();
  const d = useDraft();
  const [open, setOpen] = useState<Open>({ stage: 0, artifact: 0 });
  const content = useRef<HTMLDivElement>(null);
  const show = (o: Open) => {
    content.current?.scrollTo({ top: 0 });
    setOpen(o);
  };
  // The chat pointed at a field: the state comes to the front.
  const focusN = d.focus?.n ?? 0;
  useEffect(() => {
    if (focusN) setOpen({ stage: 0, artifact: 0 });
  }, [focusN]);
  const owners = d.members.filter((m) => m.role === "owner").map((m) => m.person);
  const team = typeof d.attrs.team === "string" ? d.attrs.team : "";
  const kind = kindAt(d.stages, open);
  const made = d.artifacts.filter((a) => a.ref).map((a) => `${a.title || a.kind || a.system} ${a.ref}`);
  const flow = open.stage === 0 && open.artifact === 0;
  const view = flow ? undefined : d.views.find((v) => v.id === kind);

  return (
    <section className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border bg-card shadow-panel">
      {/* The same height as the header of the chat next to it: the two panels line up. */}
      <header className="flex h-11 shrink-0 items-center gap-2 border-b px-2 sm:px-3">
        <DraftMenu d={d} />
        <p className="hidden min-w-0 truncate text-[12px] text-faint xl:block">
          {[team && t.canvas.team(team), owners.length && t.canvas.owner(owners.join(", ")), ...made].filter(Boolean).join(" · ")}
        </p>
        <Bar d={d} open={open} onOpen={show} />
      </header>

      <div className="relative min-h-0 flex-1">
        <div className="pointer-events-none absolute inset-x-0 top-3 z-10 flex flex-col items-center px-3">
          <div className="pointer-events-auto w-[min(560px,100%)]">
            <Confirm d={d} />
          </div>
          {d.stage === 0 && <Actions d={d} />}
          {d.stage > 0 && <p className="hidden max-w-md text-center text-[12px] text-faint sm:block">{d.labels.frozen || t.canvas.frozen}</p>}
        </div>
        <div
          ref={content}
          className="h-full overflow-y-auto"
          style={{
            backgroundColor: "var(--background)",
            backgroundImage: "radial-gradient(color-mix(in oklab, var(--foreground) 13%, transparent) 1px, transparent 1px)",
            backgroundSize: "18px 18px",
          }}
        >
          {flow ? (
            <AgentFlow d={d} />
          ) : (
            <div className={cn("px-4 pb-6 sm:px-8", d.stage === 0 && d.actions.length ? "pt-16" : "pt-12")}>
              {view ? <StateView d={d} view={view} early={open.stage > d.stage} /> : <Later artifact={titleAt(d.stages, open)} />}
            </div>
          )}
        </div>
      </div>
    </section>
  );
}

// Floats over the canvas like a pending change: the stage and its artifacts, the count, the action.
function Bar({ d, open, onOpen }: { d: Draft; open: Open; onOpen: (o: Open) => void }) {
  const t = useT();
  const total = counted(d).length;
  const filled = total - d.missing.length;
  const items = d.stages.flatMap((s, i) =>
    (s.artifacts ?? []).map((a, j) => {
      const o = { stage: i, artifact: j };
      const draftOnly = early(d, o);
      return {
        key: s.id + a.kind + j,
        label: `${i + 1}. ${s.title} · ${a.title}`,
        disabled: i > d.stage && !draftOnly,
        checked: open.stage === i && open.artifact === j,
        separatorBefore: j === 0 && i > 0,
        icon: i > d.stage ? draftOnly ? <CircleDashed size={13} /> : <Lock size={13} /> : undefined,
        onSelect: () => onOpen(o),
      };
    }),
  );
  const missing = d.missing.map((f) => label(d, f).toLowerCase()).join(", ");
  const { tr } = next(d);
  return (
    <div className="ml-auto flex shrink-0 items-center gap-1">
      <DropdownMenu
        label={t.canvas.stages}
        align="end"
        width="280px"
        items={items}
        trigger={
          <button
            type="button"
            className="flex h-8 min-w-0 items-center gap-2 rounded-lg px-2 text-[13px] font-medium hover:bg-surface data-[state=open]:bg-surface"
          >
            <span className="grid size-5 shrink-0 place-items-center rounded-full bg-primary text-[11px] text-primary-foreground tabular-nums">{d.stage + 1}</span>
            <span className="hidden truncate md:inline">{d.stages[open.stage]?.title}</span>
            <span className="hidden truncate text-faint 2xl:inline">· {titleAt(d.stages, open)}</span>
            <ChevronDown size={14} className="shrink-0 text-faint" aria-hidden />
          </button>
        }
      />
      {/* After the request the count is done; on a phone the tab already shows it. */}
      <span className={cn("hidden h-5 w-px bg-border sm:block", d.stage > 0 && "sm:hidden")} aria-hidden />
      <span title={missing ? `${t.canvas.missing} ${missing}` : (tr?.hint ?? t.canvas.ready)} className={cn("hidden shrink-0 whitespace-nowrap px-1.5 sm:block", d.stage > 0 && "sm:hidden")}>
        <Progress value={filled} total={total} />
      </span>
      {d.stage > 0 ? <Sent d={d} /> : <Move d={d} />}
    </div>
  );
}

// The menu gives focus back to its button as it closes; what an item opens takes focus after that,
// or the closing menu would blur the name field and close the dialog at once.
const afterMenu = (f: () => void) => setTimeout(f, 50);

// The draft: its name opens the menu of the person's drafts – switch, start another, rename, archive.
function DraftMenu({ d }: { d: Draft }) {
  const t = useT();
  const create = useEntitlement("agents.create");
  const [renaming, setRenaming] = useState(false);
  const [archiving, setArchiving] = useState(false);
  const [busy, setBusy] = useState(false);
  if (renaming) return <Title name={d.name} onDone={() => setRenaming(false)} />;
  const others = d.drafts.some((o) => o.id === d.id) ? d.drafts : [{ id: d.id, title: d.name, stage: "", missing: d.missing.length, updated_at: "" }, ...d.drafts];
  const items = [
    ...others.map((o) => ({
      key: o.id,
      label: o.title || t.store.newAgent,
      hint: <span className="tabular-nums">{t.drafts.left(o.id === d.id ? d.missing.length : o.missing)}</span>,
      checked: o.id === d.id,
      onSelect: () => o.id !== d.id && void openDraft(o.id),
    })),
    { key: "new", label: t.drafts.new, icon: <Plus size={14} />, separatorBefore: true, disabled: !create.allowed,
      hint: create.allowed ? undefined : t.entitlements.reason[create.reason ?? "disabled"], onSelect: () => void newAgent() },
    { key: "copy", label: t.drafts.copy, icon: <Copy size={14} />, onSelect: () => void newFromThis() },
    { key: "rename", label: t.drafts.rename, icon: <Pencil size={14} />, onSelect: () => afterMenu(() => setRenaming(true)) },
    { key: "archive", label: t.drafts.archive, icon: <Archive size={14} />, destructive: true, onSelect: () => afterMenu(() => setArchiving(true)) },
  ];
  return (
    <>
      <DropdownMenu
        label={t.drafts.menu}
        align="start"
        width="18rem"
        header={<span className="text-[12px] text-faint">{t.drafts.mine}</span>}
        items={items}
        trigger={
          <button
            type="button"
            onPointerDown={() => void refreshDrafts().catch(() => undefined)}
            className="flex h-8 min-w-0 items-center gap-2 rounded-lg px-1.5 hover:bg-surface data-[state=open]:bg-surface"
          >
            <Boat size={22} />
            <span className="min-w-0 truncate text-[15px] font-semibold tracking-tight">{d.name}</span>
            <ChevronDown size={14} className="shrink-0 text-faint" aria-hidden />
          </button>
        }
      />
      <Dialog open={archiving} onOpenChange={setArchiving}>
        <DialogContent title={t.drafts.archiveTitle(d.name)} description={t.drafts.archiveText} closeLabel={t.graph.close} className="w-[min(440px,calc(100vw-2rem))]">
          <div className="flex justify-end gap-2">
            <Button variant="secondary" disabled={busy} onClick={() => setArchiving(false)}>
              {t.canvas.cancel}
            </Button>
            <Button
              variant="danger"
              loading={busy}
              onClick={async () => {
                setBusy(true);
                await archiveDraft();
                setBusy(false);
                setArchiving(false);
              }}
            >
              {t.drafts.archive}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}

// Renaming the draft in place of its name: Enter saves, Escape leaves it as it was.
function Title({ name, onDone }: { name: string; onDone: () => void }) {
  const t = useT();
  const [text, setText] = useState(name);
  const cancelled = useRef(false);
  return (
    <input
      autoFocus
      value={text}
      aria-label={t.canvas.agentName}
      onFocus={(e) => e.currentTarget.select()}
      onChange={(e) => setText(e.target.value)}
      onBlur={() => {
        if (!cancelled.current && text.trim() && text.trim() !== name) void rename(text.trim());
        onDone();
      }}
      onKeyDown={(e) => {
        if (e.key === "Enter") e.currentTarget.blur();
        if (e.key === "Escape") {
          cancelled.current = true;
          e.currentTarget.blur();
        }
      }}
      className="h-8 min-w-0 max-w-sm flex-1 rounded-lg border bg-surface px-2 text-[15px] font-semibold tracking-tight outline-none focus:border-primary"
    />
  );
}

// The transition out of the current stage, if the package has one, and its open wait.
function next(d: Draft) {
  const here = d.stages[d.stage]?.id;
  const tr = d.transitions.find((x) => x.from === here);
  const wait = tr ? d.waits.find((w) => w.to === tr.to) : undefined;
  return { tr, wait };
}

// Move starts the transition: the core prepares its parameters, people confirm them above.
function Move({ d }: { d: Draft }) {
  const t = useT();
  const { tr, wait } = next(d);
  if (!tr || wait) return null;
  const incomplete = tr.requires === "complete" && d.missing.length > 0;
  const problems = tr.problems ?? [];
  const preparing = d.moving === tr.to;
  const hint = incomplete ? t.canvas.confirmIncomplete : problems.length ? problems.join("\n") : undefined;
  return (
    // A disabled button gets no hover, so the hint sits on a wrapper.
    <span title={hint} className="shrink-0">
      <Button size="sm" disabled={incomplete || problems.length > 0 || preparing} loading={preparing} onClick={() => void startTransition(tr.to)}>
        {preparing ? (
          t.canvas.confirmPreparing
        ) : (
          <>
            <span className="sm:hidden">{t.graph.confirmShort}</span>
            <span className="hidden sm:inline">{tr.label || t.canvas.move}</span>
          </>
        )}
      </Button>
    </span>
  );
}

// Actions are the scenarios of the package people start over the object, reviews say: a chip each,
// with whether it looked at the state as it is now. What they wrote comes back as fields and views.
function Actions({ d }: { d: Draft }) {
  const t = useT();
  if (!d.actions.length) return null;
  return (
    <div className="pointer-events-auto flex max-w-full flex-wrap items-center justify-center gap-1.5">
      {d.actions.map((a) => {
        const state = a.running ? t.canvas.actionRunning : !a.ran ? t.canvas.actionNever : a.stale ? t.canvas.actionStale : t.canvas.actionFresh;
        const fresh = !a.running && a.ran > 0 && !a.stale;
        return (
          <button
            key={a.scenario}
            type="button"
            disabled={a.running}
            onClick={() => void startAction(a.scenario)}
            title={`${a.label}: ${state}`}
            className="flex items-center gap-1.5 rounded-full border bg-popover px-2.5 py-1 text-[12px] text-muted-foreground shadow-resting hover:text-foreground disabled:opacity-70"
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
  );
}

// Confirm shows what the transition will do, exactly the parameters the core will send, and lets the
// people in its approvers answer. It opens at the top of the canvas when the wait opens, like the details of a pending change.
function Confirm({ d }: { d: Draft }) {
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
        <div className="mb-2 rounded-xl border bg-popover px-4 py-4 shadow-floating" role="region" aria-label={t.canvas.confirmTitle(to)}>
          <h3 className="text-[15px] font-semibold">{t.canvas.confirmTitle(to)}</h3>
          <p className="mt-0.5 text-[13px] text-faint">
            {w.summary ? t.canvas.publishWhat : t.canvas.confirmWhat(w.tool ?? "")} · {t.canvas.confirmUntil(formatDateTime(w.deadline))}
          </p>
          {/* the publish summary is a few rows and is read whole; raw action arguments may be long */}
          <dl className={cn("mt-3 space-y-1.5 rounded-lg border bg-card px-3.5 py-3 text-[13px]", !w.summary && "max-h-56 overflow-y-auto")}>
            {(w.summary ? summaryRows(w.summary, t) : Object.entries(w.action ?? {})).map(([k, v]) => (
              // a phone has no room for two columns: the name goes above its value
              <div key={k} className="grid grid-cols-1 gap-0.5 sm:grid-cols-[minmax(0,9rem)_minmax(0,1fr)] sm:gap-3">
                <dt className="truncate text-muted-foreground">{k}</dt>
                <dd className="whitespace-pre-wrap [overflow-wrap:anywhere]">{typeof v === "string" ? v : JSON.stringify(v, null, 2)}</dd>
              </div>
            ))}
          </dl>
          {w.summary?.integrations && <PublishIntegrations items={w.summary.integrations} />}
          <div className="mt-3 flex flex-wrap items-center justify-end gap-2">
            {mine ? (
              <>
                <Button variant="secondary" disabled={busy} onClick={() => void answer(false)}>
                  {t.canvas.cancel}
                </Button>
                <Button loading={busy} onClick={() => void answer(true)}>
                  {t.canvas.confirmSend}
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

// Sent says the object moved on and links what the transition made.
function Sent({ d }: { d: Draft }) {
  const t = useT();
  const here = d.stages[d.stage]?.id;
  const made = d.artifacts.filter((a) => a.stage === here && a.url);
  return (
    <span className="flex min-w-0 items-center gap-x-3 px-1.5 text-[13px] text-muted-foreground">
      <Check size={14} aria-hidden className="shrink-0 text-success" />
      <span className="hidden truncate sm:inline">{t.canvas.sent(d.stages[d.stage]?.title ?? "")}</span>
      {made.map((a) => (
        <a key={a.system + a.ref} href={a.url} target="_blank" rel="noreferrer" className="inline-flex shrink-0 items-center gap-1 text-foreground underline-offset-2 hover:underline">
          {a.title || a.ref}
          <ExternalLink size={12} aria-hidden />
        </a>
      ))}
    </span>
  );
}

function Later({ artifact }: { artifact: string }) {
  const t = useT();
  return (
    <div className="grid h-full place-items-center text-center">
      <div>
        <Boat size={48} />
        <p className="mt-3 text-[15px] font-semibold">{artifact}</p>
        <p className="mt-1 text-[14px] text-faint">{t.canvas.later}</p>
      </div>
    </div>
  );
}

function Progress({ value, total }: { value: number; total: number }) {
  const t = useT();
  const r = 9;
  const c = 2 * Math.PI * r;
  return (
    <div className="flex items-center gap-2 text-[13px] font-medium tabular-nums text-muted-foreground">
      <svg width="20" height="20" viewBox="0 0 24 24" className="-rotate-90" aria-hidden>
        <circle cx="12" cy="12" r={r} fill="none" stroke="var(--border-strong)" strokeWidth="2.5" />
        <circle
          cx="12"
          cy="12"
          r={r}
          fill="none"
          stroke={total && value === total ? "var(--success)" : "var(--primary)"}
          strokeWidth="2.5"
          strokeLinecap="round"
          strokeDasharray={c}
          strokeDashoffset={c * (1 - (total ? value / total : 0))}
          style={{ transition: "stroke-dashoffset .5s, stroke .3s" }}
        />
      </svg>
      {t.canvas.progress(value, total)}
    </div>
  );
}
