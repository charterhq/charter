import { ChevronDown, ExternalLink, FileText, Maximize2, Minimize2, PanelRight, Wrench } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { AgentFlow } from "../AgentFlow";
import { Crew } from "../agents/Crew";
import { Cube } from "../agents/Cube";
import type { AgentRow } from "../agents/types";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Collapse } from "../blocks/Collapse";
import { ToolCall } from "../blocks/ToolCall";
import { BriefCard } from "../BriefCard";
import { StateView } from "../StateView";
import { Changes, MoveChanges } from "./Changes";
import { Actions, Move } from "./Decisions";
import { DraftSteps } from "./DraftSteps";
import { Earlier } from "./Earlier";
import { holds, next, wayOf } from "./next";
import { Examples } from "./Examples";
import { small } from "./Rail";
import { useScheme } from "./scheme";
import { useT } from "@/i18n";
import { counted, label, refreshViews, type Draft, type Room } from "@/lib/store";
import { cn } from "@/lib/utils";

// The panel on the right: what the agent is made of. A draft shows its fields as the agent they describe,
// the same fields as a list, and what the package renders from them; a published agent its tree.

export type Tab = "scheme" | "changes" | "state" | "views" | "examples";
export type AgentTab = "scheme" | "deeds" | "examples";

// packed says whether the draft makes a package already: before that there is nothing to try.
const packed = (d: Draft) =>
  !!d.work || Object.entries(d.schema?.properties ?? {}).some(([f, p]) => (p as Record<string, unknown>)["x-charter-check"] === "package" && !!(d.brief[f] as unknown[] | undefined)?.length);

type Frame = { wide: boolean; onWide: (w: boolean) => void; onClose: () => void };

function Head({ cube, title, badge, wide, onWide, onClose }: Frame & { cube: ReactNode; title: string; badge?: string }) {
  const t = useT();
  return (
    <header className="flex h-12 shrink-0 items-center gap-2 border-b pr-2 pl-3">
      {cube}
      <h2 className="min-w-0 truncate text-ui font-medium">{title}</h2>
      {badge && <span className="shrink-0 rounded-full border px-1.5 text-caption leading-[18px] text-faint">{badge}</span>}
      <span className="flex-1" />
      <button type="button" onClick={() => onWide(!wide)} aria-label={wide ? t.ws.shrink : t.ws.expand} title={wide ? t.ws.shrink : t.ws.expand} className={cn(small, "max-[1179px]:hidden")}>
        {wide ? <Minimize2 size={15} aria-hidden /> : <Maximize2 size={15} aria-hidden />}
      </button>
      <button type="button" onClick={onClose} aria-label={t.ws.closePanel} title={t.ws.closePanel} className={small}>
        <PanelRight size={16} aria-hidden />
      </button>
    </header>
  );
}

export function DraftPanel({ d, row, badge, tab, onTab, ...frame }: Frame & { d: Draft; row?: AgentRow; badge: string; tab: Tab; onTab: (t: Tab) => void }) {
  const t = useT();
  const live = useScheme(d.work ? row : undefined, JSON.stringify([d.connects, d.rooms.some((r) => r.running)]));
  // what the core derives from the state is read again when the state changes under an open view
  useEffect(() => {
    if (tab === "views") refreshViews();
  }, [d.rev, tab]);
  const tabs: { value: Tab; label: string }[] = [
    { value: "scheme", label: t.ws.scheme },
    ...(d.work ? [{ value: "changes" as const, label: t.ws.changes.tab }] : []),
    { value: "state", label: d.stages[0]?.artifacts?.[0]?.title || t.stages.state },
    ...(d.views.length ? [{ value: "views" as const, label: t.ws.views }] : []),
    ...(packed(d) ? [{ value: "examples" as const, label: t.ws.examples.tab }] : []),
  ];
  const at = tabs.some((x) => x.value === tab) ? tab : "scheme";
  const owners = d.members.filter((m) => m.role === "owner").map((m) => m.person);
  const team = typeof d.attrs.team === "string" ? d.attrs.team : "";
  const fields = d.fields.filter((f) => !f.readonly_model && f.node !== "none");
  const made = d.artifacts.filter((a) => a.ref);
  return (
    <div className="flex h-full flex-col overflow-hidden rounded-xl border bg-card">
      <Head cube={<Cube name={row?.name ?? d.id} color={row?.color} state={d.rooms.some((r) => r.running) ? "working" : "idle"} size={22} />} title={row?.alias || d.name} badge={badge} {...frame} />
      <div className="shrink-0 px-4 pt-4">
        <SegmentedControl fullWidth label={d.name} value={at} onValueChange={(v) => onTab(v as Tab)} options={tabs} />
      </div>
      {/* the frame the card of a field slides over; what scrolls is inside it */}
      <div className="relative min-h-0 flex-1 overflow-hidden">
        <div key={at} className="h-full overflow-y-auto px-4 pt-4 pb-6 [scrollbar-width:none]">
          {d.stages.length > 1 && !d.work && <Stages d={d} />}
          {d.stage === 0 && at !== "changes" && at !== "examples" && <Actions d={d} />}
          {at === "scheme" && packed(d) && <DraftSteps d={d} className={cn("mb-4", frame.wide && "mx-auto max-w-[720px]")} />}
          {/* a published agent is drawn as it runs; what the draft changes is on the tab beside */}
          {at === "scheme" &&
            (d.work && row && live !== "failed" ? (
              live && <Crew key={`${live.topo.digest}:${frame.wide}`} agent={row} topo={live.topo} nodes={live.nodes} access={live.access} column={!frame.wide} />
            ) : (
              <AgentFlow d={d} panel={!frame.wide} />
            ))}
          {at === "changes" && d.work && <Changes d={d} work={d.work} wide={frame.wide} />}
          {at === "state" && (
            <div className={cn("grid gap-2.5", frame.wide && "mx-auto max-w-[720px]")}>
              {fields.map((f) => (
                <BriefCard key={f.name} d={d} field={f} />
              ))}
            </div>
          )}
          {at === "views" && <Views d={d} wide={frame.wide} />}
          {at === "examples" && <Examples of={{ object: d.id }} rev={d.rev} wide={frame.wide} />}
          {(team || owners.length > 0 || made.length > 0) && (
            <p className="mt-5 text-small text-faint [overflow-wrap:anywhere]">
              {[team && t.canvas.team(team), owners.length && t.canvas.owner(owners.join(", "))].filter(Boolean).join(" · ")}
              {made.map((a) => (
                <span key={a.system + a.ref}>
                  {" · "}
                  {a.url ? (
                    <a href={a.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-muted-foreground underline-offset-2 hover:text-foreground hover:underline">
                      {a.title || a.kind || a.system} {a.ref}
                      <ExternalLink size={11} aria-hidden />
                    </a>
                  ) : (
                    `${a.title || a.kind || a.system} ${a.ref}`
                  )}
                </span>
              ))}
            </p>
          )}
        </div>
      </div>
      <Foot d={d} />
    </div>
  );
}

// The foot says how far the stage is from the next one and holds the button that starts it.
function Foot({ d }: { d: Draft }) {
  const t = useT();
  const { tr, wait } = next(d);
  if (!tr && !d.stage) return null;
  const total = counted(d).length;
  const missing = d.missing.map((f) => label(d, f).toLowerCase()).join(", ");
  const w = d.work;
  if (w?.stale)
    return (
      <footer className="flex min-h-[53px] shrink-0 items-center gap-3 border-t px-4 py-2.5">
        <span className="min-w-0 flex-1 text-small leading-snug text-muted-foreground">{t.ws.changes.stale(w.current)}</span>
        <MoveChanges />
      </footer>
    );
  const text = wait
    ? t.ws.waits
    : w && tr?.action === "@publish"
      ? (holds(d, t) ?? `${w.base} → ${w.next_version}`)
    : d.stage > 0
      ? d.labels.frozen || t.canvas.frozen
      : missing
        ? `${t.canvas.progress(total - d.missing.length, total)}. ${t.canvas.missing} ${missing}`
        : wayOf(d)?.running
          ? t.prepare.running
        : tr?.problems?.length
          ? tr.problems.join("; ")
          : t.canvas.ready;
  return (
    <footer className="flex min-h-[53px] shrink-0 items-center gap-3 border-t px-4 py-2.5">
      <span title={text} className="line-clamp-2 min-w-0 flex-1 text-small leading-snug text-muted-foreground">
        {text}
      </span>
      <Move d={d} />
    </footer>
  );
}

function Stages({ d }: { d: Draft }) {
  const t = useT();
  return (
    <ol aria-label={t.canvas.stages} className="mb-5 flex gap-1">
      {d.stages.map((s, i) => (
        <li key={s.id} aria-current={i === d.stage ? "step" : undefined} className="min-w-0 flex-1">
          <span className={cn("block h-1 rounded-full transition-colors duration-500", i < d.stage ? "bg-primary" : i === d.stage ? "bg-primary/45" : "bg-accent")} />
          <span className={cn("mt-1.5 block truncate text-caption", i === d.stage ? "font-medium text-foreground" : "text-faint")}>{s.title}</span>
        </li>
      ))}
    </ol>
  );
}

// What the package renders from the fields: a card each, open to read. One whose stage has not come yet
// shows what the fields already say and is marked as a draft.
function Views({ d, wide }: { d: Draft; wide: boolean }) {
  const t = useT();
  const [open, setOpen] = useState<string | undefined>(d.views[0]?.id);
  const early = (id: string) => {
    const at = d.stages.findIndex((s) => s.artifacts?.some((a) => a.kind === id));
    return at > d.stage;
  };
  return (
    <ul className={cn("space-y-2", wide && "mx-auto max-w-[820px]")}>
      {d.views.map((v) => (
        <li key={v.id} className="overflow-hidden rounded-xl border">
          <button type="button" aria-expanded={open === v.id} onClick={() => setOpen(open === v.id ? undefined : v.id)} className="flex w-full items-center gap-2.5 px-3.5 py-2.5 text-left transition-colors hover:bg-surface/60">
            <FileText size={15} aria-hidden className="shrink-0 text-muted-foreground" />
            <span className="min-w-0 flex-1 truncate text-ui font-medium">{v.title}</span>
            {early(v.id) && <span className="shrink-0 rounded-full border border-dashed border-border-strong px-1.5 text-caption leading-[18px] text-faint">{t.view.draft}</span>}
            <ChevronDown size={15} aria-hidden className={cn("shrink-0 text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open === v.id && "rotate-180")} />
          </button>
          <Collapse open={open === v.id}>
            <div className="border-t bg-surface/40">
              <StateView d={d} view={v} />
            </div>
          </Collapse>
        </li>
      ))}
    </ul>
  );
}

// The panel of a published agent: its tree, its cases to try it on, and in a talk what it did there. Someone else's agent shows the
// deeds only: its tree is its owner's.
export function AgentPanel({ row, agent, room, tab, onTab, ...frame }: Frame & { row?: AgentRow; agent: { name: string; title: string; color?: string }; room?: Room; tab: AgentTab; onTab: (t: AgentTab) => void }) {
  const t = useT();
  const s = useScheme(row);
  const at = !row ? "deeds" : tab === "deeds" && !room ? "scheme" : tab;
  return (
    <div className="flex h-full flex-col overflow-hidden rounded-xl border bg-card">
      <Head cube={<Cube name={agent.name} color={agent.color} state={room?.running ? "working" : (row?.state ?? "idle")} size={22} />} title={agent.title} badge={row?.version} {...frame} />
      {row && (
        <div className="shrink-0 px-4 pt-4">
          <SegmentedControl
            fullWidth
            label={agent.title}
            value={at}
            onValueChange={(v) => onTab(v as AgentTab)}
            options={[
              { value: "scheme", label: t.ws.scheme },
              ...(room ? [{ value: "deeds", label: t.ws.deeds }] : []),
              { value: "examples", label: t.ws.examples.tab },
            ]}
          />
        </div>
      )}
      <div className="min-h-0 flex-1 overflow-y-auto px-4 pt-4 pb-6 [scrollbar-width:none]">
        {at === "deeds" ? (
          <Deeds room={room} />
        ) : at === "examples" ? (
          <Examples of={{ agent: agent.name }} wide={frame.wide} />
        ) : s === "failed" ? (
          <p className="py-10 text-center text-ui text-faint">{t.ws.noScheme}</p>
        ) : (
          s && row && <Crew key={`${s.topo.digest}:${frame.wide}`} agent={row} topo={s.topo} nodes={s.nodes} access={s.access} column={!frame.wide} />
        )}
      </div>
    </div>
  );
}

// The calls the agent made in the thread, as its answers report them.
function Deeds({ room }: { room?: Room }) {
  const t = useT();
  const calls = (room?.messages ?? []).flatMap((m) => (m.parts ?? []).flatMap((p) => (p.type === "tool-call" ? [{ ...p, key: `${m.seq}:${p.id}`, live: m.status === "running" }] : [])));
  const earlier = room?.earlier && <Earlier key={room.messages[0]?.seq} room={room.id} label={t.ws.earlierDeeds} />;
  if (!calls.length && !earlier)
    return (
      <div className="px-4 py-10 text-center text-ui">
        <p className="font-medium text-muted-foreground">{t.ws.noDeeds}</p>
        <p className="mt-1 text-faint">{t.ws.noDeedsHint}</p>
      </div>
    );
  const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));
  return (
    <div className="space-y-1">
      {earlier}
      {calls.map((c) => (
        <ToolCall
          key={c.key}
          icon={<Wrench size={13} />}
          title={c.tool}
          status={c.state === "output-error" ? "error" : c.state === "output-available" ? "done" : c.live ? "running" : "skipped"}
          message={c.state === "output-error" ? c.error : undefined}
          input={Object.fromEntries(Object.entries((c.input ?? {}) as Record<string, unknown>).map(([k, v]) => [k, show(v)]))}
          output={c.output !== undefined ? <pre className="whitespace-pre-wrap [overflow-wrap:anywhere]">{show(c.output)}</pre> : undefined}
          outputText={c.output !== undefined ? show(c.output) : undefined}
        />
      ))}
    </div>
  );
}
