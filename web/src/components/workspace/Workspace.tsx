import { Archive, ArrowUpRight, Copy, FlaskConical, MessageSquarePlus, MoreHorizontal, PanelLeft, PanelRight, Pencil, Wrench } from "lucide-react";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ShadowPlace } from "../agents/Modes";
import { agentSettings, confirmPlace, previewSettings, saveSettings, sendPlaceCode, type SettingChange } from "@/lib/api";
import { Cube } from "../agents/Cube";
import { usePoll } from "../agents/poll";
import type { AgentRow } from "../agents/types";
import { Button } from "../arc/button/button";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import { DropdownMenu } from "../arc/dropdown-menu/dropdown-menu";
import { Boat } from "../Mascot";
import { Approvals, Confirm, Move } from "./Decisions";
import { holds, needed, next, offeredBefore } from "./next";
import { PrepareCard, shown as preparing } from "./Prepare";
import { QuestionCard } from "./Questions";
import { ModeMenu, type Mode } from "./ModeMenu";
import { Rail, small, type RailItem, type RailThread } from "./Rail";
import { AgentPanel, DraftPanel, type AgentTab, type Tab } from "./SidePanel";
import { Talk } from "./Talk";
import { useT, type Messages } from "@/i18n";
import { useEntitlement } from "@/lib/entitlements";
import { openAgent as openAgentPage } from "@/lib/nav";
import { archiveDraft, archiveRoom, changeAgent, draft, moreChat, newFromThis, openTalk, openThread, placeOf, talks, refreshAgents, refreshChat, rename, showNew, useDraft, prefetchRooms, type Draft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";
import { cn } from "@/lib/utils";
import "./workspace.css";

// The chat with agents (spec 025): the list of agents and their threads, the thread, and the panel of the
// agent. A new agent and a change of a draft start the same way: a message in a thread.

const under = (px: number) => window.matchMedia(`(max-width: ${px}px)`).matches;
// how the frame was left: coming back from another section finds it as it was
const kept = { rail: true, side: false, wide: false, tab: "scheme" as Tab, open: undefined as Set<string> | undefined };

export default function Workspace() {
  const t = useT();
  const d = useDraft();
  const search = useSearch();
  const create = useEntitlement("agents.create");
  const asked = search.get("agent");
  // an agent nobody talks to in a chat has a page here; the others have threads
  const published = asked && !talks(d, asked) ? d.agents.find((a) => a.name === asked) : undefined;
  const talking = published ? undefined : d.talking;
  const isNew = !published && d.status === "empty";
  const room = published || isNew ? undefined : d.rooms.find((r) => r.id === d.room);
  // an object of another agent opened to answer it: it is not a draft and has no place in the list
  const own = !d.agent || d.agent === d.builder?.agent || d.drafts.some((x) => x.id === d.id);

  const [rail, setRail] = useState(() => kept.rail && !under(767));
  const [side, setSide] = useState(() => kept.side && !under(1179));
  const [wide, setWide] = useState(kept.wide);
  const [tab, setTab] = useState<Tab>(kept.tab);
  const [agentTab, setAgentTab] = useState<AgentTab>("scheme");
  const items = useMemo(() => list(d, t), [d.drafts, d.talks, d.agents, d.places, d.rooms, d.waits, d.room, d.talking, d.id, d.name, d.builder, t]); // eslint-disable-line react-hooks/exhaustive-deps
  const [open, setOpen] = useState(() => kept.open ?? new Set(d.id ? [d.id] : d.talking ? [] : items[0] ? [items[0].key] : []));
  useEffect(() => void Object.assign(kept, { rail: rail || under(767), side, wide, tab, open }), [rail, side, wide, tab, open]);

  // the list is read again on a beat: another tab, another person or a run may have changed it; only the
  // open draft has a stream
  const elsewhere = d.talks.some((c) => c.running && !c.waiting && c.id !== d.room && (!c.object || c.object !== d.id));
  usePoll(refreshChat, [], { interval: elsewhere ? 4000 : 20_000 });
  usePoll(refreshAgents, [], { interval: 20_000 });

  const itemKey = talking ? (items.find((a) => a.talk === talking || a.agent?.name === talking)?.key ?? talking) : d.id;
  // the thread shown is unfolded in the list; what lay over the chat gives way to it
  useEffect(() => {
    if (itemKey && d.room) setOpen((o) => (o.has(itemKey) ? o : new Set(o).add(itemKey)));
    if (under(767)) setRail(false);
    if (under(1179)) setSide(false);
  }, [itemKey, d.room, d.status, asked]);
  // a field pointed at in the chat opens in the panel
  const focus = d.focus?.n;
  useEffect(() => {
    if (!focus) return;
    setTab("scheme");
    setSide(true);
  }, [focus]);
  // a decision is taken in the chat: a panel lying over it moves away
  const { tr, wait } = next(d);
  const asks = wait?.id ?? (talking ? d.waits[0]?.id : undefined);
  useEffect(() => {
    if (asks && under(1179)) setSide(false);
  }, [asks]); // eslint-disable-line react-hooks/exhaustive-deps

  const fold = (w: boolean) => {
    setWide(w);
    setRail(!w);
  };
  const closeSide = () => {
    setSide(false);
    if (wide) fold(false);
  };
  const row = d.drafts.find((x) => x.id === d.id)?.agent;
  const live = row ? d.agents.find((a) => a.name === row) : undefined;
  const place = talking ? placeOf(d, talking) : undefined;
  const talker = talking ? { name: talking, title: place?.alias || talking, color: place?.color } : undefined;
  const title = talker ? talker.title : published ? published.alias || published.name : live?.alias || live?.name || d.name;
  const whyNot = !d.builder ? t.ws.noBuilder : create.allowed ? undefined : t.entitlements.reason[create.reason ?? "disabled"];
  const panel = published || !isNew;
  const shown = side && panel;
  // who answers in a thread of this agent: it, once it is published and talks; the builder, for whoever may
  // change it. Another agent opened to answer it has no such choice.
  const name = talking ?? row ?? undefined;
  const owns = talking ? !!place?.own : own;
  const pick = (m: Mode) => {
    if (!name) return;
    if (m === "work") void openTalk(name);
    else void changeAgent(name).then((why) => why && draft.set({ notice: t.ws.noChange[why] ?? t.ws.noChange.invalid }));
  };
  const closedTalk = name ? placeOf(d, name)?.talk.closed : undefined;
  const mode = !isNew && !published && (talking || own) && (
    <ModeMenu
      mode={talking ? "work" : "edit"}
      started={!!room}
      locked={{
        ...(!owns ? { edit: t.ws.notYours } : !d.builder ? { edit: t.ws.noBuilder } : {}),
        ...(!name ? { work: t.ws.notReady } : closedTalk === "no_talk" || closedTalk === "object" ? { work: t.ws.noTalk[closedTalk] } : {}),
      }}
      onPick={pick}
    />
  );
  const closedNow = isNew ? whyNot : d.reading ? t.ws.reading(d.reading) : talking && (!place ? t.ws.gone : place.talk.closed) ? (place ? t.ws.closed[place.talk.closed as "paused" | "stopped"] : t.ws.gone) : undefined;

  // The columns change at once (workspace.css); the chat glides from where it stood, moved by the compositor.
  const main = useRef<HTMLElement>(null);
  const stood = useRef<DOMRect>(undefined);
  useEffect(() => {
    const ro = new ResizeObserver(() => (stood.current = main.current?.getBoundingClientRect()));
    ro.observe(main.current!);
    return () => ro.disconnect();
  }, []);
  useLayoutEffect(() => {
    const was = stood.current;
    const now = main.current?.getBoundingClientRect();
    if (!was || !now || document.documentElement.classList.contains("reduce-motion") || window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    const dx = was.left + was.width / 2 - (now.left + now.width / 2);
    if (Math.abs(dx) > 1) main.current!.lastElementChild?.animate([{ transform: `translateX(${dx}px)` }, { transform: "none" }], { duration: 300, easing: "cubic-bezier(0.22, 1, 0.36, 1)" });
  }, [rail, shown, wide]);

  return (
    <div
      aria-busy={d.switching || undefined}
      className="ws min-h-0 flex-1 bg-surface p-2 pl-0 max-md:p-0 dark:bg-background"
      data-rail={rail ? "on" : "off"}
      data-side={shown ? "on" : "off"}
      data-wide={shown && wide ? "on" : undefined}
    >
      <aside className="ws-rail" inert={!rail}>
        <Rail
          items={items}
          open={open}
          current={room?.id}
          item={published?.name ?? (isNew ? undefined : itemKey)}
          creating={isNew && !!d.builder}
          canCreate={!whyNot}
          whyNot={whyNot}
          more={d.next ? moreChat : undefined}
          onToggle={(key) =>
            setOpen((o) => {
              const n = new Set(o);
              if (!n.delete(key)) n.add(key);
              return n;
            })
          }
          onThread={(a, x) => void (x.mode === "work" ? openTalk(undefined, x.id) : openThread(a.object!, x.id))}
          // a published agent is talked to first, a draft is changed
          onNew={(a) => void (a.talk ? openTalk(a.talk) : openThread(a.object!))}
          onAgent={(name) => setParams({ agent: name }, true)}
          onNewAgent={() => {
            setParams({ agent: null });
            if (d.status !== "empty") showNew();
            else if (under(767)) setRail(false);
          }}
          onPoint={(object) => object === d.id && prefetchRooms()}
          onHide={() => setRail(false)}
        />
      </aside>

      {/* another draft being read: this one stays, dimmed after a beat, and the next one replaces it whole */}
      <main ref={main} className={cn("flex min-h-0 min-w-0 flex-col overflow-hidden rounded-xl border bg-card transition-opacity duration-200 max-md:rounded-none max-md:border-0", !rail && "md:ml-2", d.switching && "pointer-events-none opacity-60 delay-200")}>
        <header className="flex h-12 shrink-0 items-center gap-2 px-3">
          {!rail && (
            <button type="button" onClick={() => setRail(true)} aria-label={t.ws.showRail} title={t.ws.showRail} className={small}>
              <PanelLeft size={16} aria-hidden />
            </button>
          )}
          {isNew ? <h1 className="px-1 text-ui font-medium">{d.builder ? t.ws.newAgent : t.ws.agents}</h1> : published ? <h1 className="min-w-0 truncate px-1 text-ui font-medium">{title}</h1> : <Title d={d} title={title} talking={talking} thread={room ? room.title || t.ws.untitled : t.ws.newThread} own={own} inRoom={!!room} canCreate={!whyNot} />}
          <span className="flex-1" />
          {!isNew && !published && !d.live && <Offline />}
          {!isNew && !published && !side && !!d.work?.files.length && !wait && (
            <button
              type="button"
              onClick={() => {
                setTab("changes");
                setSide(true);
              }}
              className="flex h-[30px] shrink-0 items-center gap-1.5 rounded-lg px-2 text-ui text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
            >
              <Wrench size={13} aria-hidden />
              <span className="tabular-nums">{t.ws.changes.count(d.work.files.length)}</span>
            </button>
          )}
          {!isNew && !published && !side && tr && !wait && !preparing(d) && (needed(d) ? offeredBefore(d) : !holds(d, t)) && (
            <span className={cn(!needed(d) && "hidden sm:block")}>
              <Move d={d} />
            </span>
          )}
          {panel && !side && (
            <button type="button" onClick={() => setSide(true)} aria-label={t.ws.openPanel} title={t.ws.openPanel} className={small}>
              <PanelRight size={16} aria-hidden />
            </button>
          )}
        </header>
        {published ? (
          <Published key={published.name} row={published} canChange={!!d.builder} why={placeOf(d, published.name)?.talk.closed} onTry={() => {
            setAgentTab("examples");
            setSide(true);
          }} />
        ) : isNew && !d.builder ? (
          // nobody makes agents here: the published ones are in the list, and no question is asked in vain
          <div className="ws-in m-auto flex max-w-[460px] flex-col items-center px-4 pb-[12vh] text-center">
            <Boat size={56} bob />
            <h2 className="mt-4 text-headline font-semibold tracking-tight text-balance">{t.ws.pick}</h2>
            <p className="mt-2 text-item text-muted-foreground">{t.ws.noBuilder}</p>
          </div>
        ) : (
          <Talk
            key={isNew ? "new" : `${talking ?? d.id}:${d.room}`}
            room={room}
            above={!isNew && (talking ? <Approvals d={d} /> : <><Confirm d={d} />{own && !wait && <QuestionCard key={d.id} d={d} />}{own && !wait && <PrepareCard d={d} move={side ? undefined : <Move d={d} />} />}{own && live && d.stage > 0 && !wait && <AnswerPlace key={live.name} name={live.name} version={live.version} />}</>)}
            closed={closedNow}
            tools={mode}
            suggestions={isNew && !whyNot ? t.ws.starters.map((s) => ({ id: s, label: s })) : undefined}
            who={
              talker ? (
                <>
                  <Cube name={talker.name} color={talker.color} state={room?.running && room.run?.phase !== "waiting" ? "working" : "idle"} size={20} />
                  <b className="max-w-[45%] shrink-0 truncate font-medium text-foreground">{talker.title}</b>
                  <span title={place?.talk.why && t.ws.shadowWhy[place.talk.why]} className="min-w-0 truncate">
                    {place?.talk.mode === "shadow" ? t.ws.worksShadow : t.ws.works}
                  </span>
                </>
              ) : own ? (
                <>
                  <Boat size={20} />
                  <b className="shrink-0 font-medium text-foreground">{t.chat.builder}</b>
                  <span className="min-w-0 truncate">{d.work ? t.ws.changing(d.work.current) : d.stage > 0 ? t.ws.after : t.ws.building}</span>
                </>
              ) : (
                <>
                  <Cube name={d.agent} color={d.agents.find((a) => a.name === d.agent)?.color} state={room?.running ? "working" : "idle"} size={20} />
                  <b className="min-w-0 truncate font-medium text-foreground">{d.agents.find((a) => a.name === d.agent)?.alias || d.agent}</b>
                </>
              )
            }
            start={
              <div className="mb-6 flex flex-col items-center text-center">
                {isNew ? <Boat size={56} bob /> : <Cube name={talker?.name ?? live?.name ?? d.id} color={talker ? talker.color : live?.color} state="idle" size={64} />}
                <h2 className="mt-4 text-headline font-semibold tracking-tight text-balance [overflow-wrap:anywhere]">{isNew ? t.ws.startNew : talker ? t.ws.startWork(title) : own ? (d.work ? t.ws.startChange(title) : t.ws.startEdit(title)) : title}</h2>
                {(isNew || talker) && <p className="mt-1 min-h-5 text-ui text-balance text-faint">{isNew ? t.ws.startNewHint : place?.talk.why && t.ws.shadowWhy[place.talk.why]}</p>}
              </div>
            }
          />
        )}
      </main>

      <aside inert={!shown} className={cn("ws-side", side && wide ? "pl-2" : "min-[1180px]:pl-2")}>
        {talker ? (
          <AgentPanel key={talker.name} row={d.agents.find((a) => a.name === talker.name)} agent={talker} room={room} tab={agentTab} onTab={setAgentTab} wide={wide} onWide={fold} onClose={closeSide} />
        ) : published ? (
          <AgentPanel key={published.name} row={published} agent={{ name: published.name, title, color: published.color }} tab={agentTab} onTab={setAgentTab} wide={wide} onWide={fold} onClose={closeSide} />
        ) : (
          !isNew && <DraftPanel d={d} row={live} badge={live?.version ?? d.stages[d.stage]?.title ?? t.ws.draft} tab={tab} onTab={setTab} wide={wide} onWide={fold} onClose={closeSide} />
        )}
      </aside>
      {rail && <Shade below="md" onClick={() => setRail(false)} label={t.ws.hideRail} />}
      {shown && <Shade below="xl" onClick={() => setSide(false)} label={t.ws.closePanel} />}
    </div>
  );
}

// The answers of an agent just published go nowhere until somebody says where: asked in the thread it was made
// in, where its owner is; put off, it waits on the tab of settings.
const later = new Set<string>();
function AnswerPlace({ name, version }: { name: string; version: string }) {
  const [off, setOff] = useState(later.has(name));
  const { data, refresh } = usePoll(() => agentSettings(name).catch(() => null), [name, version], { interval: 30_000, enabled: !off });
  const actions = useMemo(
    () => ({
      preview: (base: string, changes: SettingChange[]) => previewSettings(name, base, changes),
      save: (base: string, changes: SettingChange[], digest: string) => saveSettings(name, base, changes, digest).finally(() => (refresh(), void refreshAgents())),
      sendCode: (ch: string) => sendPlaceCode(name, ch),
      confirm: (ch: string, code: string) => confirmPlace(name, ch, code),
    }),
    [name, refresh],
  );
  if (off || !data) return null;
  return <ShadowPlace settings={data} name={name} actions={actions} onLater={() => (later.add(name), setOff(true))} />;
}

// list puts the drafts, the published agents and those of others who let the person in into one list. A draft
// an agent was published from is that agent; the open draft shows its threads as the stream tells them, the
// others as the list was last read. The threads of an agent stand together, the last spoken in first.
function list(d: Draft, t: Messages): RailItem[] {
  const rows = new Map(d.agents.map((a) => [a.name, a]));
  const worked = (agent: string): RailThread[] =>
    d.talks
      .filter((c) => c.agent === agent)
      .map((c) => {
        const r = d.talking && c.id === d.room ? d.rooms[0] : undefined;
        return { id: c.id, title: (r?.title ?? c.title) || t.ws.untitled, running: r ? r.running : c.running, waiting: r ? d.waits.length > 0 : c.waiting, mode: "work" };
      });
  const at = new Map(d.talks.map((c) => [c.id, c.updated_at]));
  // a thread the list has not read yet was opened just now
  const sorted = (x: RailThread[]) => x.map((r) => ({ r, at: at.get(r.id) ?? "9" })).sort((a, b) => b.at.localeCompare(a.at)).map(({ r }) => r);
  const published = (name: string) => {
    const [row, place] = [rows.get(name), placeOf(d, name)];
    const talk = talks(d, name) ? name : undefined;
    return { talk, agent: { name, color: row?.color ?? place?.color, state: row?.state }, title: row?.alias || place?.alias || name };
  };
  const drafts = d.drafts.map((o): RailItem => {
    const here = o.id === d.id && d.status === "ready";
    const threads: RailThread[] = here
      ? d.rooms.map((r) => ({ id: r.id, title: r.title || t.ws.untitled, running: r.running || (!r.loaded && d.talks.some((c) => c.id === r.id && c.running)), mode: "edit" }))
      : d.talks.filter((c) => c.object === o.id).map((c) => ({ id: c.id, title: c.title || t.ws.untitled, running: c.running, mode: "edit" }));
    if (o.agent && (rows.has(o.agent) || placeOf(d, o.agent))) return { key: o.id, object: o.id, ...published(o.agent), threads: sorted([...threads, ...worked(o.agent)]) };
    return { key: o.id, object: o.id, title: (here ? d.name : o.title) || t.ws.newAgent, threads };
  });
  const made = new Set(d.drafts.map((o) => o.agent));
  const names = new Set([...d.agents.map((a) => a.name), ...d.places.filter((a) => talks(d, a.name)).map((a) => a.name)]);
  const rest = [...names].filter((n) => !made.has(n) && n !== d.builder?.agent);
  return [...drafts, ...rest.map((n): RailItem => ({ key: n, ...published(n), threads: worked(n) }))];
}

// The menu gives focus back to its button as it closes; what an item opens takes focus after that,
// or the closing menu would blur the name field and close it at once.
const afterMenu = (f: () => void) => setTimeout(f, 50);

// The agent and the thread in the header, and what can be done with them.
function Title({ d, title, talking, thread, own, inRoom, canCreate }: { d: Draft; title: string; talking?: string; thread: string; own: boolean; inRoom: boolean; canCreate: boolean }) {
  const t = useT();
  const [renaming, setRenaming] = useState(false);
  const [archiving, setArchiving] = useState(false);
  const [busy, setBusy] = useState(false);
  if (renaming) return <Rename name={d.name} onDone={() => setRenaming(false)} />;
  return (
    <>
      <div className="flex min-w-0 items-center gap-2 px-1 text-ui">
        <span className="min-w-0 shrink-[2] truncate text-faint">{title}</span>
        <span aria-hidden className="text-faint">
          /
        </span>
        <h1 className="min-w-0 truncate font-medium">{thread}</h1>
      </div>
      <DropdownMenu
        label={t.ws.options}
        align="start"
        items={talking ? [
          ...(inRoom ? [{ key: "thread", label: t.ws.newThread, icon: <MessageSquarePlus size={14} />, onSelect: () => void openTalk(talking) }] : []),
          ...(d.agents.some((a) => a.name === talking) ? [{ key: "page", label: t.ws.page, icon: <ArrowUpRight size={14} />, onSelect: () => openAgentPage(talking) }] : []),
          ...(inRoom && !d.reading ? [{ key: "room", label: t.ws.archiveThread, icon: <Archive size={14} />, separatorBefore: true, onSelect: () => void archiveRoom() }] : []),
        ] : [
          ...(inRoom ? [{ key: "thread", label: t.ws.newThread, icon: <MessageSquarePlus size={14} />, onSelect: () => void openThread(d.id) }] : []),
          ...(own ? [{ key: "copy", label: t.drafts.copy, icon: <Copy size={14} />, disabled: !canCreate, onSelect: () => newFromThis() }] : []),
          { key: "rename", label: t.drafts.rename, icon: <Pencil size={14} />, onSelect: () => afterMenu(() => setRenaming(true)) },
          ...(inRoom ? [{ key: "room", label: t.ws.archiveThread, icon: <Archive size={14} />, separatorBefore: true, onSelect: () => void archiveRoom() }] : []),
          { key: "archive", label: t.ws.archiveDraft, icon: <Archive size={14} />, destructive: true, separatorBefore: !inRoom, onSelect: () => afterMenu(() => setArchiving(true)) },
        ]}
        trigger={
          <button type="button" aria-label={t.ws.options} className={small}>
            <MoreHorizontal size={16} aria-hidden />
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

// Renaming in place of the name: Enter saves, Escape leaves it as it was.
function Rename({ name, onDone }: { name: string; onDone: () => void }) {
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
      className="h-8 min-w-0 max-w-sm flex-1 rounded-lg border bg-surface px-2 text-ui font-medium outline-none focus:border-primary"
    />
  );
}

// Offline says the stream of the core dropped, after a while: a reconnect of a moment is not news.
function Offline() {
  const t = useT();
  const [late, setLate] = useState(false);
  useEffect(() => {
    const id = window.setTimeout(() => setLate(true), 3000);
    return () => window.clearTimeout(id);
  }, []);
  if (!late) return null;
  return (
    <span role="status" title={t.chat.offline} className="flex shrink-0 items-center gap-1.5 text-small text-faint">
      <span aria-hidden className="size-1.5 rounded-full bg-warning" />
      <span className="hidden sm:inline">{t.ws.offline}</span>
    </span>
  );
}

// A published agent without a draft: what it is, the way to change it and to its page. Why it is not changed
// here is said where it was asked.
function Published({ row, canChange, why: closed, onTry }: { row: AgentRow; canChange: boolean; why?: string; onTry: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [why, setWhy] = useState<string>();
  return (
    <div className="flex min-h-0 flex-1 flex-col items-center overflow-y-auto px-4">
      <div className="ws-in my-auto flex w-full max-w-[520px] flex-col items-center pt-4 pb-[12vh] text-center">
        <Cube name={row.name} color={row.color} state={row.state} size={64} />
        <h2 className="mt-4 text-headline font-semibold tracking-tight text-balance [overflow-wrap:anywhere]">{row.alias || row.name}</h2>
        {row.description && <p className="mt-2 text-item text-muted-foreground [overflow-wrap:anywhere]">{row.description}</p>}
        <p className="mt-2 text-ui text-faint">{t.ws.published(row.version, row.owner.name)}</p>
        {(closed === "no_talk" || closed === "object") && <p className="mt-1 text-ui text-faint">{t.ws.noTalk[closed]}</p>}
        <div className="mt-6 flex flex-wrap justify-center gap-2">
          {canChange && !why && (
            <Button
              loading={busy}
              onClick={() => {
                setBusy(true);
                void changeAgent(row.name).then((code) => {
                  setWhy(code);
                  setBusy(false);
                });
              }}
            >
              <Wrench size={14} aria-hidden /> {t.ws.change}
            </Button>
          )}
          <Button variant={canChange ? "secondary" : undefined} onClick={onTry}>
            <FlaskConical size={14} aria-hidden /> {t.ws.examples.try}
          </Button>
          <Button variant="secondary" onClick={() => openAgentPage(row.name)}>
            {t.ws.page} <ArrowUpRight size={15} aria-hidden />
          </Button>
        </div>
        {why && (
          <p role="status" className="ws-in mt-5 rounded-xl border bg-surface/60 px-4 py-3 text-ui text-muted-foreground">
            {t.ws.noChange[why] ?? t.ws.noChange.invalid}
          </p>
        )}
      </div>
    </div>
  );
}

// The dimmed page under a panel that came over it.
function Shade({ below, onClick, label }: { below: "md" | "xl"; onClick: () => void; label: string }) {
  return <button type="button" tabIndex={-1} aria-label={label} onClick={onClick} className={cn("fixed inset-0 z-30 animate-[fade-in_.2s_ease-out] bg-black/25", below === "md" ? "md:hidden" : "min-[1180px]:hidden")} />;
}
