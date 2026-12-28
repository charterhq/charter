import { useEntitlement } from "@/lib/entitlements";
import { ArrowUpRight, ChevronDown, CircleAlert, Layers, Palette, Pause, Play, ScrollText, Search, Square, UserRoundCog, X } from "lucide-react";
import { useMemo, useState } from "react";
import { Badge, type BadgeTone } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { DropdownMenu } from "../arc/dropdown-menu/dropdown-menu";
import { Pending } from "../Pending";
import { ContextMenu, type MenuEntry } from "../ui/context-menu";
import type { DialogKind } from "./AgentParts";
import { openJournal } from "@/lib/nav";
import { agentFields } from "@/lib/palette/agents";
import { match } from "@/lib/palette/match";
import { Cube } from "./Cube";
import { useCubeState } from "./done";
import { STATE_DOT, agentSwitch, failedBefore, holdOf, type AgentMode, type AgentRow, type AgentState, type WaitRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The box of agents (spec 012, story 1 and 2): a cube per agent with its state, mode and counters, and
// over them the waits a person can decide. A view only: data comes through props, so the same screen
// runs on mocks in ?kit=agents and on the API in the app.

const STATES: AgentState[] = ["working", "waiting", "broken", "paused", "stopped", "idle"];
const MODES: Exclude<AgentMode, "">[] = ["live", "shadow", "awaiting_grant", "mixed"];

export const STATE_TONE: Record<AgentState, BadgeTone> = {
  working: "info",
  waiting: "warning",
  broken: "danger",
  stopped: "neutral",
  paused: "neutral",
  idle: "neutral",
  unknown: "neutral",
};
const MODE_TONE: Record<Exclude<AgentMode, "">, BadgeTone> = { live: "success", shadow: "neutral", awaiting_grant: "warning", mixed: "neutral" };

// One height and radius for the controls of a row (UI rule: steady controls).
const CONTROL = "h-9 rounded-[10px] border bg-card text-ui";

export function AgentsView({
  agents,
  waits,
  platform,
  transfer = platform,
  failed,
  stale,
  onRetry,
  onOpen,
  onPoint,
  onOpenWait,
  onCreate,
  onMenu,
  waitsTotal,
  onMoreWaits,
  query: queryProp,
  onQuery,
  stateFilter,
  onStateFilter,
}: {
  // the search and the state filter, kept by the container (in the address); the view's own on mocks
  query?: string;
  onQuery?: (q: string) => void;
  stateFilter?: AgentState | "";
  onStateFilter?: (s: AgentState | "") => void;
  waitsTotal?: number;
  // asks the next page of the waits; none while it is asked or when all are shown
  onMoreWaits?: () => void;
  agents: AgentRow[] | undefined;
  waits: WaitRow[];
  platform: boolean;
  // transfer: who sees can hand an agent to another member (the administrators of the organization)
  transfer?: boolean;
  failed?: boolean;
  // the time of the agents shown when the core stopped answering after them
  stale?: string;
  onRetry?: () => void;
  onOpen?: (name: string) => void;
  // pointing at an agent: its page can be asked for ahead
  onPoint?: (a: AgentRow) => void;
  onOpenWait?: (w: WaitRow) => void;
  onCreate?: () => void;
  // a right click on an agent asks for one of the dialogs of its page
  onMenu?: (a: AgentRow, kind: DialogKind) => void;
}) {
  const t = useT();
  const v = t.agentsView;
  const create = useEntitlement("agents.create");
  const [ownQuery, setOwnQuery] = useState("");
  const [ownState, setOwnState] = useState<AgentState | "">("");
  const query = onQuery ? (queryProp ?? "") : ownQuery;
  const setQuery = onQuery ?? setOwnQuery;
  const state = onStateFilter ? (stateFilter ?? "") : ownState;
  const setState = onStateFilter ?? setOwnState;
  const [mode, setMode] = useState<AgentMode | "all">("all");

  const counts = useMemo(() => {
    const c: Partial<Record<AgentState, number>> = {};
    for (const a of agents ?? []) c[a.state] = (c[a.state] ?? 0) + 1;
    return c;
  }, [agents]);
  // the search is the palette's (FR-010): every word meets the alias, the name or the description, in
  // either keyboard layout and with one typo – so "All N in Agents" from the palette shows those N here
  const shown = useMemo(
    () => match(query, (agents ?? []).filter((a) => (!state || a.state === state) && (mode === "all" || a.mode === mode)), agentFields),
    [agents, query, state, mode],
  );

  if (!agents && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-body text-faint">
          {v.failed_}
          <Button variant="secondary" size="sm" onClick={onRetry}>
            {v.retry}
          </Button>
        </div>
      </main>
    );
  }
  // the same loading screen as the app's and the journal's: a reload shows one, not one after another
  if (!agents) {
    return <Pending label={t.app.loadingAgents} />;
  }
  if (agents.length === 0) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex max-w-sm flex-col items-center gap-3">
          <Cube name="empty" color="graphite" state="idle" size={72} />
          <h1 className="text-heading font-semibold">{v.empty}</h1>
          <p className="text-item text-muted-foreground">{v.emptyText}</p>
          <Button size="sm" onClick={onCreate} disabled={!create.allowed}>
            {v.create}
          </Button>
          <p className="min-h-5 text-ui text-muted-foreground">{create.allowed ? "" : t.entitlements.reason[create.reason ?? "disabled"]}
          {!create.allowed && create.limit?.used != null && ` · ${t.entitlements.used(create.limit.used, create.limit.limit)}`}</p>
        </div>
      </main>
    );
  }

  const filtered = query !== "" || state !== "" || mode !== "all";
  return (
    <main className="flex-1 overflow-y-auto">
      <div className="mx-auto w-full max-w-6xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{v.title}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{platform ? v.hintPlatform : v.hint}</p>
        {stale && (
          <p role="status" className="mt-4 flex items-center gap-2 rounded-[10px] bg-warning/10 px-3 py-2 text-ui text-warning">
            <CircleAlert size={14} className="shrink-0" />
            {v.stale(stale)}
          </p>
        )}

        {waits.length > 0 && <Waits waits={waits} total={waitsTotal ?? waits.length} onOpen={onOpenWait} onMore={onMoreWaits} />}

        <div className="mt-5 flex flex-wrap items-center gap-2">
          <label className={cn(CONTROL, "flex min-w-0 flex-1 items-center gap-2 px-3 sm:max-w-xs focus-within:ring-2 focus-within:ring-ring/40")}>
            <Search size={15} className="shrink-0 text-faint" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={v.search}
              aria-label={v.search}
              className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-faint"
            />
            {query && (
              <button type="button" aria-label={v.reset} onClick={() => setQuery("")} className="text-faint hover:text-foreground">
                <X size={14} />
              </button>
            )}
          </label>
          <span className="sm:order-last sm:ml-auto">
            <DropdownMenu
              label={mode === "all" ? v.modeAll : v.modes[mode as Exclude<AgentMode, "">]}
              icon={<Layers size={14} />}
              align="end"
              items={[
                { key: "all", label: v.modeAll, checked: mode === "all", onSelect: () => setMode("all") },
                ...MODES.map((m) => ({ key: m, label: v.modes[m], hint: v.modeHint[m], checked: mode === m, onSelect: () => setMode(m) })),
              ]}
            />
          </span>
          <div className="-mx-4 flex w-[calc(100%+2rem)] gap-1.5 overflow-x-auto px-4 sm:mx-0 sm:w-auto sm:px-0 [scrollbar-width:none]">
            <Chip active={state === ""} onClick={() => setState("")}>
              {v.allStates} <span className="tabular-nums text-faint">{agents.length}</span>
            </Chip>
            {STATES.filter((s) => counts[s] || s === state).map((s) => (
              <Chip key={s} active={state === s} onClick={() => setState(state === s ? "" : s)}>
                <Dot state={s} />
                {v.states[s]} <span className="tabular-nums text-faint">{counts[s] ?? 0}</span>
              </Chip>
            ))}
          </div>
        </div>

        {shown.length === 0 ? (
          <div className="mt-10 flex flex-col items-center gap-3 text-center text-item text-faint">
            {v.nothingFound}
            {filtered && (
              <Button
                variant="secondary"
                size="sm"
                onClick={() => {
                  setQuery("");
                  setState("");
                  setMode("all");
                }}
              >
                {v.reset}
              </Button>
            )}
          </div>
        ) : (
          <ul className="mt-4 grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-3">
            {shown.map((a) => (
              <li key={a.name}>
                <AgentCard a={a} platform={platform} transfer={transfer} onOpen={onOpen} onPoint={onPoint} onMenu={onMenu} />
              </li>
            ))}
          </ul>
        )}
      </div>
    </main>
  );
}

function Chip({ active, onClick, children }: { active: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={cn(
        CONTROL,
        "flex shrink-0 items-center gap-1.5 px-3 transition-colors",
        active ? "border-foreground/25 bg-accent text-foreground" : "text-muted-foreground hover:bg-accent/60",
      )}
    >
      {children}
    </button>
  );
}


function Dot({ state }: { state: AgentState }) {
  return <span aria-hidden className={cn("size-1.5 shrink-0 rounded-full", STATE_DOT[state])} />;
}

// AgentCard opens the page of its agent on a click; a right click (a long press) opens the menu of what
// the page does in its header: stop or start, alias and colour, transfer, the journal.
function AgentCard({
  a,
  platform,
  transfer,
  onOpen,
  onPoint,
  onMenu,
}: {
  a: AgentRow;
  platform: boolean;
  transfer: boolean;
  onOpen?: (name: string) => void;
  onPoint?: (a: AgentRow) => void;
  onMenu?: (a: AgentRow, kind: DialogKind) => void;
}) {
  const t = useT();
  const v = t.agentsView;
  const p = t.agentPage;
  const off = a.switches.filter((s) => s.connection !== "" && s.state !== "on").length;
  const cube = useCubeState(a);
  const hold = holdOf(agentSwitch(a));
  // on: pause or stop; paused: start or stop; stopped: start – the switch goes up one way, back through start
  const menu: MenuEntry[] = [
    { label: v.open, icon: <ArrowUpRight size={14} />, onSelect: () => onOpen?.(a.name) },
    { label: p.openJournal, icon: <ScrollText size={14} />, onSelect: () => openJournal(a.name) },
    hold === "on"
      ? { label: p.pause, icon: <Pause size={14} />, separatorBefore: true, onSelect: () => onMenu?.(a, "pause") }
      : { label: p.start, icon: <Play size={14} />, separatorBefore: true, onSelect: () => onMenu?.(a, "start") },
    ...(hold !== "off" ? [{ label: p.stop, icon: <Square size={14} />, onSelect: () => onMenu?.(a, "stop") }] : []),
    { label: p.aliasColor, icon: <Palette size={14} />, separatorBefore: true, onSelect: () => onMenu?.(a, "settings") },
    ...(transfer ? [{ label: p.transfer, icon: <UserRoundCog size={14} />, onSelect: () => onMenu?.(a, "transfer") }] : []),
  ];
  const card = (
    <button
      type="button"
      onClick={() => onOpen?.(a.name)}
      onPointerEnter={() => onPoint?.(a)}
      onFocus={() => onPoint?.(a)}
      className="group flex h-full w-full flex-col gap-3 rounded-xl border bg-card p-4 text-left shadow-panel transition-colors hover:border-foreground/20"
    >
      <div className="flex w-full items-start gap-3">
        <Cube name={a.name} color={a.color} state={cube} size={48} className="-my-1" />
        <div className="min-w-0 flex-1">
          <div className="truncate text-body font-medium">{a.alias || a.name}</div>
          <div className="truncate font-mono text-small text-faint">
            {a.alias ? `${a.name} · ` : ""}
            {a.version}
          </div>
        </div>
        {a.mode && (
          <span title={v.modeHint[a.mode]} className="shrink-0">
            <Badge size="sm" tone={MODE_TONE[a.mode]} outline={a.mode === "mixed"}>
              {v.modes[a.mode]}
            </Badge>
          </span>
        )}
      </div>

      <StatusLine a={a} off={off} />

      <div className="mt-auto flex w-full items-center gap-3 border-t pt-3 text-small text-muted-foreground">
        {a.day ? (
          <span className="tabular-nums">
            <span className="text-foreground">{a.day.runs}</span> {v.runs(a.day.runs)}
            {a.day.failed > 0 && (
              <>
                {" · "}
                <span className="text-destructive">{a.day.failed}</span> {v.failed}
              </>
            )}
            <span className="text-faint"> · {v.day}</span>
          </span>
        ) : (
          <span className="text-faint">–</span>
        )}
        {a.open && a.open.waiting > 0 && (
          <Badge size="sm" tone="warning" dot>
            {a.open.waiting} {v.waits}
          </Badge>
        )}
        {platform && (
          <span className="ml-auto truncate text-faint" title={v.owner}>
            {a.owner.name}
          </span>
        )}
      </div>
    </button>
  );
  return onMenu ? (
    <ContextMenu items={menu} label={v.menu(a.alias || a.name)}>
      {card}
    </ContextMenu>
  ) : (
    card
  );
}

// One line under the name: what the agent does now, or why it is not doing anything. Always one line high.
function StatusLine({ a, off }: { a: AgentRow; off: number }) {
  const t = useT();
  const v = t.agentsView;
  const sw = agentSwitch(a);
  let text: string;
  if ((a.state === "stopped" || a.state === "paused") && sw && sw.state !== "on")
    text = `${(holdOf(sw) === "paused" ? v.pausedBy : v.stoppedBy)(sw.changed_by ?? "–", ago(sw.changed_at, v))}${sw.reason ? ` – ${sw.reason}` : ""}`;
  else if (a.state === "working" && a.now) text = a.now.running > 1 ? `${a.now.label} · ${a.now.running}` : a.now.label;
  else if (a.state === "broken" && a.open && a.open.stuck > 0) text = v.stuck(a.open.stuck);
  else if (a.state === "broken" && a.last_finished) text = `${v.states.broken}: ${a.last_finished.status} · ${ago(a.last_finished.at, v)}`;
  else if (a.state === "unknown") text = v.stateHint.unknown;
  else if (a.last_run_at) text = v.lastRun(ago(a.last_run_at, v));
  else text = v.neverRan;
  if (failedBefore(a)) text += ` · ${v.failedBefore}`;
  return (
    <div className="flex w-full min-w-0 items-center gap-2 text-ui" title={a.description}>
      <span className="flex shrink-0 items-center gap-1.5 font-medium" title={v.stateHint[a.state]}>
        <Dot state={a.state} />
        <span className={cn(a.state === "broken" && "text-destructive", a.state === "idle" && "text-muted-foreground")}>{v.states[a.state]}</span>
      </span>
      <span className="min-w-0 truncate text-muted-foreground">{text}</span>
      {off > 0 && a.state !== "stopped" && <span className="ml-auto shrink-0 text-small text-faint">{v.connectionOff(off)}</span>}
    </div>
  );
}

// The plaque "Waiting for you": collapsed to a line with the count, opens into the list. No waits – no plaque.
function Waits({ waits, total, onOpen, onMore }: { waits: WaitRow[]; total: number; onOpen?: (w: WaitRow) => void; onMore?: () => void }) {
  const t = useT();
  const v = t.agentsView;
  const [open, setOpen] = useState(true);
  return (
    <section className="mt-5 overflow-hidden rounded-xl border bg-card shadow-panel">
      <button type="button" onClick={() => setOpen(!open)} aria-expanded={open} className="flex w-full items-center gap-2 px-4 py-3 text-left">
        <span className="size-2 rounded-full bg-warning" aria-hidden />
        <span className="text-item font-medium">{v.waitsTitle}</span>
        <span className="tabular-nums text-item text-muted-foreground">{Math.max(total, waits.length)}</span>
        <ChevronDown size={16} className={cn("ml-auto text-faint transition-transform", open && "rotate-180")} />
      </button>
      {open && (
        <ul className="divide-y border-t">
          {waits.map((w) => (
            <li key={w.id}>
              <button
                type="button"
                onClick={() => onOpen?.(w)}
                className="flex w-full flex-col gap-1 px-4 py-2.5 text-left hover:bg-accent/50 sm:flex-row sm:items-center sm:gap-3"
              >
                <span className="flex min-w-0 items-center gap-2 sm:w-56 sm:shrink-0">
                  <Cube name={w.agent.name} color={w.agent.color} state="waiting" size={22} still />
                  <span className="truncate text-ui font-medium">{w.agent.alias || w.agent.name}</span>
                </span>
                <span className="flex min-w-0 flex-1 items-center gap-2 text-ui">
                  <Badge size="sm">{v.waitKind[w.kind]}</Badge>
                  <span className="truncate">{w.label}</span>
                  <span className="hidden truncate text-muted-foreground md:inline">· {w.object ? w.object.title : v.noObject}</span>
                </span>
                <span className="flex shrink-0 items-center gap-2 text-small text-faint">
                  <span className="truncate md:hidden">{w.object ? w.object.title : v.noObject} ·</span>
                  {v.initiator(w.initiator)}
                  <span className="tabular-nums text-warning">{waited(w.since, v)}</span>
                </span>
              </button>
            </li>
          ))}
          {total > waits.length && (
            <li className="flex items-center gap-3 px-4 py-2 text-small text-faint">
              {v.waitsMore(total - waits.length)}
              <Button size="sm" variant="ghost" className="ml-auto" disabled={!onMore} onClick={onMore}>
                {v.waitsShowMore}
              </Button>
            </li>
          )}
        </ul>
      )}
    </section>
  );
}

type V = ReturnType<typeof useT>["agentsView"];
function minutes(iso?: string) {
  return iso ? Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 60000)) : 0;
}
function ago(iso: string | undefined, v: V) {
  const m = minutes(iso);
  if (m < 1) return v.ago.now;
  if (m < 60) return v.ago.min(m);
  if (m < 60 * 24) return v.ago.h(Math.round(m / 60));
  return v.ago.d(Math.round(m / 1440));
}
function waited(iso: string, v: V) {
  const m = Math.max(1, minutes(iso));
  if (m < 60) return v.waiting.min(m);
  if (m < 60 * 24) return v.waiting.h(Math.round(m / 60));
  return v.waiting.d(Math.round(m / 1440));
}
