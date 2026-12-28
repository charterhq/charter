import { useSyncExternalStore } from "react";
import type { AgentRow } from "@/components/agents/types";
import type { Attached } from "./attachments";
import { loadEntitlements } from "./entitlements";
import { forget, remember as rememberRecent } from "./palette/recent";
import { onLang, t } from "@/i18n";
import { param, setParams } from "./url";
import { orgId, setOrgs } from "./org";
import {
  ApiError,
  agents as listAgents,
  api,
  uploadFile,
  onEntitlementDenied,
  onSessionEnd,
  subscribe,
  type Conversation,
  type Field,
  type FieldSource,
  type Member,
  type Me,
  type Message,
  type MessagePart,
  type QuotedAnswer,
  type SentPart,
  type ObjectEvent,
  agentDraft,
  openAgentDraft,
  rebaseDraft,
  resetDraft,
  resolveDraft,
  type AgentDraft,
  type Builder,
  type ChatAgent,
  type ChatDraft,
  type ChatList,
  type ChatTalk,
  type ObjectView,
  type Preparation,
  type Stage,
  type TalkView,
  type Artifact,
  type ObjectAction,
  type ObjectLabels,
  type ObjectViewText,
  type Transition,
  type Wait,
  type Answered,
  type TalkMemory,
  type Question,
} from "./api";

// The draft agent is a business object of the builder agent in the core; the brief is its state.
// The store mirrors the object: a snapshot from GET /v1/objects/{id}, then its event stream.
// The UI decides nothing: what is missing, where a value came from, the stages – all come from the core.

// One stage with the state, shown while a package names none; its title follows the interface language.
const defaultStages = (): Stage[] => [{ id: "", title: t().stages.draft, artifacts: [{ kind: "state", title: t().stages.state }] }];

export type BriefField = string;

// A room is one conversation with the builder. The memory is the brief, not the room: every room
// sees the whole brief and what it lacks, so rooms stay short and their order does not matter.
export type Room = {
  id: string;
  title: string;
  messages: Message[];
  loaded: boolean;
  // The core has messages before the first one here: they are read as the person scrolls up to them.
  earlier?: boolean;
  // How much of the thread the agent remembers; the notes themselves are read when asked for.
  memory?: TalkMemory;
  // A run answering this room is under way: the chat shows "typing".
  running: boolean;
  // The last run about this room as the object's stream reports it: the chat shows its phase.
  run?: RoomRun;
};

// Phases of a run from the object's events; "sending" is the UI's own until the core takes the message.
export type RoomRun = { id?: string; phase: "sending" | "accepted" | "running" | "waiting" | "done"; status?: string; error?: string };

export type Draft = {
  // empty: no draft is open, the place of a new agent. It is made with the first message, not before.
  status: "loading" | "ready" | "login" | "error" | "empty";
  error?: string;
  // Another draft is being read: the open one stays on screen, dimmed, until the next one is whole.
  switching?: boolean;
  // A short notice: an edit that lost to a newer one, a stream that dropped.
  notice?: string;
  me?: string;
  // the full name and the email the provider gives, if any
  meName?: string;
  // where the films of the lessons are (GET /v1/me); empty – they are off
  learnMedia?: string;
  version?: string;
  meEmail?: string;
  // the platform team sees the journal of every run
  platform?: boolean;
  // a person signed in, and not a token: only they have keys
  person?: boolean;
  // spec 022: the person administers the organization of the tab; is a member of no organization, or
  // not of the one the address names
  admin?: boolean;
  noOrg?: boolean;
  id: string;
  // A talk with this agent is open, or the place of a new one (no room): there is no object then.
  talking?: string;
  // the talk of another person, open to an administrator to read: opened_by
  reading?: string;
  // the agent the object belongs to: the builder for a draft, another one for an object opened to answer
  agent: string;
  name: string;
  attrs: Record<string, unknown>;
  members: Member[];
  fields: Field[];
  schema?: Record<string, any>;
  brief: Record<string, unknown>;
  sources: Record<string, FieldSource>;
  missing: string[];
  rev: number;
  stages: Stage[];
  stage: number;
  transitions: Transition[];
  labels: ObjectLabels;
  views: ObjectViewText[];
  actions: ObjectAction[];
  artifacts: Artifact[];
  waits: Wait[];
  // A transition asked for and not yet waiting: the run is preparing its parameters.
  moving?: string;
  // the publication asked for takes the place of the one that waits: its card stays where it is
  replacing?: boolean;
  // The latest preparation of a transition, and one asked for that the core has not answered yet.
  preparation?: Preparation;
  preparing?: string;
  // the revision the transitions, with their questions, were read at
  readAt: number;
  // What the cards of the last answers know of the connections they ask for: "<run> <kind> <name>" – made or not.
  connects?: Record<string, boolean>;
  rooms: Room[];
  room: string;
  live: boolean;
  // The field the builder filled last: the canvas highlights it for a moment.
  lastFilled?: BriefField;
  // A request to show a field on the canvas; `n` grows so the same field can be asked twice.
  focus?: { field: BriefField; n: number };
  // The draft of a published agent: what it changes; undefined – the object is the draft of none.
  work?: AgentDraft;
  // The first message is on its way: the object and its thread are being made.
  starting?: boolean;
  // What the prompt box opens with: words given elsewhere (the palette) or a message that did not go.
  words?: string;
  // An answer of the agent that goes with the first message of the next thread of its draft ("fix this"), and
  // what of it the person took away.
  quote?: QuotedAnswer & { conversation: string; omit: string[] };
  // The list of the chat: the drafts of the person, newest first, the threads about them, and where the
  // next page starts. builder: whom a new agent is made with; null – nobody here.
  builder: Builder | null;
  drafts: ChatDraft[];
  talks: ChatTalk[];
  next: string | null;
  // The published agents the person owns, or all of them for an administrator.
  agents: AgentRow[];
  // The agents the person sees in the chat, with those of others who let the person in.
  places: ChatAgent[];
};

const empty: Draft = {
  status: "loading",
  id: "",
  agent: "",
  name: "",
  attrs: {},
  members: [],
  fields: [],
  brief: {},
  sources: {},
  missing: [],
  rev: 0,
  readAt: 0,
  stages: defaultStages(),
  stage: 0,
  transitions: [],
  labels: {},
  views: [],
  actions: [],
  artifacts: [],
  waits: [],
  rooms: [],
  room: "",
  live: false,
  builder: null,
  drafts: [],
  talks: [],
  next: null,
  agents: [],
  places: [],
  // named, so that a screen set to empty keeps nothing of the last one
  switching: false,
  talking: undefined,
  reading: undefined,
  schema: undefined,
  work: undefined,
  moving: undefined,
  replacing: undefined,
  lastFilled: undefined,
  focus: undefined,
  words: undefined,
  quote: undefined,
};

// fresh is an empty screen for the same person: nothing of the last draft stays but who they are and the list.
const fresh = (): Draft => ({
  ...empty, me: state.me, learnMedia: state.learnMedia, version: state.version, meName: state.meName, meEmail: state.meEmail, platform: state.platform, person: state.person, admin: state.admin, noOrg: state.noOrg,
  builder: state.builder, drafts: state.drafts, talks: state.talks, next: state.next, agents: state.agents, places: state.places,
});

let state: Draft = empty;
const listeners = new Set<() => void>();

export const draft = {
  get: () => state,
  set(patch: Partial<Draft> | ((d: Draft) => Partial<Draft>)) {
    state = { ...state, ...(typeof patch === "function" ? patch(state) : patch) };
    listeners.forEach((l) => l());
  },
  subscribe(l: () => void) {
    listeners.add(l);
    return () => listeners.delete(l);
  },
};

export function useDraft() {
  return useSyncExternalStore(draft.subscribe, draft.get);
}

// Fields that count toward "N of M": the ones the schema requires.
export function counted(d: Draft): Field[] {
  return d.fields.filter((f) => f.required || (f.min_items ?? 0) > 0);
}

export const label = (d: Draft, f: BriefField) => d.fields.find((x) => x.name === f)?.title || f;
export const question = (d: Draft, f: BriefField) => d.fields.find((x) => x.name === f)?.question ?? "";
// "cases/c3" → "cases": a message names paths, a card is a field.
export const fieldOf = (path: string) => path.split("/")[0];

// Titles of the parts of an object field or of collection items, from the schema.
export function partTitles(d: Draft, f: BriefField): Record<string, string> {
  const p = d.schema?.properties?.[f];
  const props = (p?.type === "array" ? p.items?.properties : p?.properties) ?? {};
  return Object.fromEntries(Object.entries(props).map(([k, v]: [string, any]) => [k, v?.title || k]));
}

// Chat → panel: point at the field.
export function focusField(field: BriefField) {
  draft.set((d) => ({ focus: { field, n: (d.focus?.n ?? 0) + 1 } }));
}

// Panel → chat: open the room a value came from.
export function showRoom(id: string) {
  if (draft.get().rooms.some((r) => r.id === id)) void selectRoom(id);
}

// The default stages are ours, so they switch language with the interface; the package's stay as they are.
let ownStages = true;
onLang(() => {
  if (ownStages) draft.set({ stages: defaultStages() });
});

function fromSnapshot(o: ObjectView): Partial<Draft> {
  ownStages = !o.stages.length;
  const stages = ownStages ? defaultStages() : o.stages;
  const known = new Map(state.rooms.map((r) => [r.id, r]));
  return {
    id: o.id,
    agent: o.agent,
    name: o.title || t().store.newAgent,
    attrs: o.attrs,
    members: o.members,
    fields: o.fields,
    schema: (o as ObjectView & { schema?: Record<string, any> }).schema,
    brief: o.state,
    sources: o.sources,
    missing: o.missing,
    rev: o.rev,
    readAt: o.rev,
    stages,
    stage: Math.max(0, stages.findIndex((s) => s.id === o.stage)),
    transitions: o.transitions ?? [],
    preparation: o.preparation,
    preparing: undefined,
    labels: o.labels ?? {},
    views: o.views ?? [],
    actions: o.actions ?? [],
    artifacts: o.artifacts ?? [],
    waits: o.waits ?? [],
    rooms: o.conversations.map((c) => ({ ...(known.get(c.id) ?? newRoom(c)), title: c.title })),
  };
}

function newRoom(c: Conversation): Room {
  return { id: c.id, title: c.title, messages: [], loaded: false, running: false };
}

let unsubscribe: (() => void) | undefined;

// pathOf is where the calls about a room go: a conversation about the object, or a talk.
const pathOf = (object: string, room: string) => (object ? `/objects/${object}` : "") + `/conversations/${room}`;

// messagesOf reads a page of the messages of a conversation: the newest, or the ones before a seq. Earlier ones come
// in smaller pages: they are drawn while the person scrolls, and a big one is felt on a slow computer.
const PAGE = 50;
const EARLIER = 20;
const messagesOf = (object: string, room: string, before?: number) =>
  api<{ messages: Message[] }>("GET", `${pathOf(object, room)}/messages?limit=${before ? `${EARLIER}&before=${before}` : PAGE}`).then((r) => r.messages);

// memoryOf reads how much of a conversation the agent remembers. A thread opens without it too.
export const memoryOf = (object: string, room: string) => api<TalkMemory>("GET", `${pathOf(object, room)}/memory`).catch(() => undefined);

// roomOf reads what a room opens with, in one step.
const roomOf = (object: string, room: string) => Promise.all([messagesOf(object, room), memoryOf(object, room)]).then(([messages, memory]) => ({ messages, memory }));
type Opening = { messages: Message[]; memory?: TalkMemory };

const firstSeq = (messages: Message[]) => messages.find((m) => m.seq)?.seq ?? 0;

// opened puts the newest page into a room. What the stream brought before it and the page does not reach is left
// for the pages to come: between the two there may be messages nobody has read.
function opened(r: Room, { messages: page, memory }: Opening): Room {
  const earlier = page.length === PAGE;
  const from = earlier ? firstSeq(page) : 0;
  return { ...r, loaded: true, earlier, memory: memory ?? r.memory, messages: merge(page, r.messages.filter((m) => !m.seq || m.seq >= from)) };
}

// loadEarlier reads the page before the first message of a room; why it did not come is said in a notice.
const reading = new Map<string, Promise<void>>();
export function loadEarlier(roomId: string): Promise<void> {
  const under = reading.get(roomId);
  if (under) return under;
  const object = state.id;
  const r = state.rooms.find((x) => x.id === roomId);
  if (!r?.earlier) return Promise.resolve();
  const before = firstSeq(r.messages);
  const read = messagesOf(object, roomId, before)
    .then(
      // the thread was read anew meanwhile: this page is not the one before it any more
      (page) => updateRoom(roomId, (x) => (firstSeq(x.messages) === before ? { earlier: page.length === EARLIER, messages: merge(page, x.messages) } : {})),
      (e) => draft.set({ notice: e instanceof Error ? e.message : String(e) }),
    )
    .finally(() => reading.delete(roomId));
  reading.set(roomId, read);
  return read;
}

// arrived takes the messages of a room that opens. An answer under way: its events before the snapshot are gone.
function arrived(r: Room, page: Opening): Room {
  const said = page.messages.at(-1);
  const running = said?.status === "running" || (said?.role === "user" && state.talks.some((c) => c.id === r.id && c.running));
  return { ...opened(r, page), running };
}

// load reads the snapshot of an object and the messages of its open conversation, puts them on screen
// in one step and follows its events from there. Until then the screen keeps what it shows (another
// draft, dimmed); of two loads under way the later one wins.
// asked names the thread to open; "" is the place of a new one, and nothing opens the one spoken in last.
let loads = 0;
async function load(id: string, asked?: string) {
  const n = ++loads;
  const o = await api<ObjectView>("GET", `/objects/${id}`);
  if (n !== loads) return;
  const work = o.base ? await agentDraft(o.id).catch(() => undefined) : undefined;
  if (n !== loads) return;
  const same = o.id === state.id;
  const snap: Partial<Draft> = { ...fromSnapshot(o), work };
  const rooms = snap.rooms ?? [];
  const has = (r?: string) => !!r && rooms.some((x) => x.id === r);
  const last = state.talks.find((c) => c.object === o.id && has(c.id))?.id ?? rooms[0]?.id ?? "";
  const room = asked === "" || (asked === undefined && same && state.room === "") ? "" : has(asked) ? asked! : same && has(state.room) ? state.room : last;
  const open = rooms.find((r) => r.id === room);
  let ready = rooms;
  if (open && !open.loaded) {
    const page = await roomOf(o.id, room).catch(() => undefined);
    if (n !== loads) return;
    if (page) ready = rooms.map((r) => (r.id === room ? arrived(r, page) : r));
  }
  unsubscribe?.();
  // another draft starts clean: nothing of the last one stays but the person and the list
  draft.set({ ...(same ? {} : fresh()), ...snap, rooms: ready, room, status: "ready", error: undefined, switching: false });
  remember(o.id, room);
  const own = o.agent === state.builder?.agent;
  rememberRecent(state.me, { kind: own ? "draft" : "object", id: o.id, title: o.title || t().store.newAgent, subtitle: own ? undefined : o.agent });
  unsubscribe = subscribe(`/objects/${o.id}`, o.last_seq, {
    event: apply,
    reset: () => void load(o.id).catch(fail),
    status: (live) => draft.set({ live }),
  });
  if (open && !ready.find((r) => r.id === room)?.loaded) await selectRoom(room);
}

// placeOf is where the person talks to an agent; talks says whether there is anything to say to it here at
// all: a paused one has its thread, closed for a while.
export const placeOf = (d: Draft, agent: string) => d.places.find((a) => a.name === agent);
export const talks = (d: Draft, agent: string) => {
  const p = placeOf(d, agent);
  return !!p && p.talk.closed !== "no_talk" && p.talk.closed !== "object";
};

// openTalk opens a talk with an agent, or without a room the place of a new one. The screen keeps what it
// shows until the talk is read, as with a draft.
export async function openTalk(agent?: string, room?: string) {
  const n = ++loads;
  let open: Partial<Draft> = { agent, talking: agent, live: true };
  let after = 0;
  if (room) {
    if (state.status === "ready" || state.status === "empty") draft.set({ switching: true });
    try {
      const v = await api<TalkView>("GET", `/conversations/${room}`);
      if (n !== loads) return;
      const page = await roomOf("", room);
      if (n !== loads) return;
      const r = arrived({ id: v.id, title: v.title, messages: [], loaded: false, running: false }, page);
      const waiting = v.waits.length > 0;
      open = { agent: v.agent, talking: v.agent, reading: v.own ? undefined : v.opened_by, waits: v.waits, room: v.id,
        rooms: [{ ...r, running: v.running, run: v.running ? { phase: waiting ? "waiting" : "running" } : undefined }] };
      after = v.last_seq;
    } catch (e) {
      if (n !== loads) return;
      if (e instanceof ApiError && e.status === 401) return fail(e);
      draft.set({ switching: false, notice: e instanceof Error ? e.message : String(e) });
      if (state.status === "loading") throw e;
      return;
    }
  }
  unsubscribe?.();
  unsubscribe = undefined;
  draft.set({ ...fresh(), ...open, status: "ready" });
  setPlace({ [DRAFT_PARAM]: null, [THREAD_PARAM]: room ?? null, agent: room ? null : (agent ?? null) }, !room);
  if (room)
    unsubscribe = subscribe(`/conversations/${room}`, after, {
      event: apply,
      reset: () => void openTalk(undefined, room).catch(fail),
      status: (live) => draft.set({ live }),
    });
}

// stopTalk cuts the answer under way.
export async function stopTalk() {
  try {
    await api("POST", `/conversations/${state.room}/stop`);
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

onEntitlementDenied(() => void loadEntitlements());
// loginRefused is the text of a login the organization refused (spec 021): the core sends the browser
// back with login_error in the address, and it is what the login screen says before anything else.
function loginRefused(): string | undefined {
  return param("login_error") === "entitlement_denied" ? t().entitlements.loginRefused : undefined;
}

// loginReason is what the login screen says. A session ends only for a person who was in: the first
// requests of a page opened without one are refused too, and that is not news.
const loginReason = () => loginRefused() ?? (draft.get().me ? t().store.sessionEnded : undefined);

onSessionEnd(() => {
  unsubscribe?.();
  unsubscribe = undefined;
  draft.set({ status: "login", error: loginReason() });
});

function fail(e: unknown) {
  if (e instanceof ApiError && e.status === 401) {
    draft.set({ status: "login", error: loginReason() });
    return;
  }
  draft.set({ status: "error", error: e instanceof Error ? e.message : String(e) });
}

// boot opens the draft and the thread named in the address, else the thread spoken in last, else the place
// of a new agent: a draft is made by the person, not by opening the page. Calls
// while one is under way share it: React runs effects twice in development, and two boots would create two drafts.
let booting: Promise<void> | undefined;
export function boot() {
  booting ??= start().finally(() => {
    booting = undefined;
    followed = true;
  });
  return booting;
}

async function start() {
  draft.set({ status: "loading", error: undefined });
  try {
    // who signed in first: the organization of the tab names every request after
    const me = await api<Me>("GET", "/me");
    setOrgs(me.organizations ?? [], me.organization?.id);
    const current = me.organizations?.find((o) => o.id === orgId());
    const noOrg = me.kind === "person" && !current;
    draft.set({ me: me.person, learnMedia: me.learn_media, version: me.version, meName: me.account?.name, meEmail: me.account?.email, platform: !!me.platform, person: me.kind === "person",
      admin: current ? current.role === "admin" : me.role === "admin", noOrg });
    if (noOrg) {
      draft.set({ status: "empty" });
      return;
    }
    await loadEntitlements();
    // the agents ask the journal too: the list does not wait for them longer than a moment
    const named = refreshAgents();
    await refreshChat();
    await Promise.race([named, new Promise((r) => setTimeout(r, 1200))]);
    const asked = param(DRAFT_PARAM);
    if (asked === NEW) return showNew();
    const [thread, agent] = [param(THREAD_PARAM), param("view") ? null : param("agent")];
    if (!asked && thread)
      try {
        return await openTalk(undefined, thread);
      } catch (e) {
        // a talk that is gone or of someone else: the last one opens instead
        if (!(e instanceof ApiError) || e.status !== 404) throw e;
        draft.set({ notice: undefined });
      }
    if (!asked && agent && talks(state, agent)) return await openTalk(agent);
    if (asked) {
      try {
        await load(asked, param(THREAD_PARAM) ?? undefined);
        return;
      } catch (e) {
        // a draft archived or not shared with this person: the newest one opens instead
        if (!(e instanceof ApiError) || e.status !== 404) throw e;
        forget(state.me, "object", asked);
        forget(state.me, "draft", asked);
      }
    }
    const last = [...state.talks].sort((a, b) => b.updated_at.localeCompare(a.updated_at))[0];
    if (last?.object) await load(last.object, last.id);
    else if (last) await openTalk(undefined, last.id);
    else if (state.drafts[0]) await load(state.drafts[0].id);
    else showNew();
    // the page of an agent nobody talks to stands over what was opened last
    if (agent) setParams({ agent });
  } catch (e) {
    fail(e);
  }
}

// showNew is the place of a new agent; words are what its prompt box opens with.
export function showNew(words?: string) {
  loads++; // a draft being read does not come over it
  unsubscribe?.();
  unsubscribe = undefined;
  draft.set({ ...fresh(), status: "empty", words });
  setPlace({ [DRAFT_PARAM]: NEW, [THREAD_PARAM]: null, agent: null });
}

// The open draft and thread are kept in the address, so a reload or a shared link comes back to them.
const DRAFT_PARAM = "draft";
const THREAD_PARAM = "thread";
const NEW = "new";

// setPlace writes what the chat shows into the address. "agent" is also a parameter of the other sections
// (the page of an agent, a filter of the journal): the chat reads under them and leaves theirs alone.
function setPlace({ agent, ...rest }: Record<string, string | null>, push = false) {
  if (param("view")) setParams(rest);
  else setParams(agent === undefined ? rest : { ...rest, agent }, push);
}

function remember(id: string, room: string) {
  setParams({ [DRAFT_PARAM]: id, [THREAD_PARAM]: room || null });
}

// changed sets what a repeated read brought, only when it differs: a beat that brought nothing draws nothing.
function changed(patch: Partial<Draft>) {
  const differs = Object.entries(patch).some(([k, v]) => JSON.stringify(v) !== JSON.stringify(state[k as keyof Draft]));
  if (differs) draft.set(patch);
}

// refreshChat reads the list again, as many drafts as are shown.
export async function refreshChat() {
  const list = await api<ChatList>("GET", `/chat?limit=${Math.min(200, Math.max(50, state.drafts.length))}`);
  changed({ builder: list.builder, drafts: list.drafts, talks: list.conversations, places: list.agents, next: list.next });
}

// moreChat adds the next page of drafts.
export async function moreChat() {
  if (!state.next) return;
  const list = await api<ChatList>("GET", `/chat?before=${encodeURIComponent(state.next)}`);
  draft.set((d) => {
    const had = new Set(d.drafts.map((x) => x.id));
    const more = list.drafts.filter((x) => !had.has(x.id));
    return { drafts: [...d.drafts, ...more], talks: [...d.talks, ...list.conversations.filter((c) => !c.object || !had.has(c.object))], next: list.next };
  });
}

// refreshAgents reads the published agents; without an answer the list keeps the ones it has.
export async function refreshAgents() {
  try {
    const { agents } = await listAgents();
    changed({ agents });
  } catch {
    // the names and the cubes of the drafts stand without them
  }
}

// openThread opens a thread of a draft; without one, the place of a new thread about it.
export async function openThread(object: string, room?: string) {
  setPlace({ agent: null });
  if (object !== state.id || state.status !== "ready") return openDraft(object, room ?? "");
  loads++;
  if (room) {
    draft.set({ quote: undefined });
    await selectRoom(room);
  } else {
    selecting++;
    draft.set({ room: "", quote: undefined });
  }
  if (state.id === object) remember(object, state.room);
}

// openDraft switches to another draft: its rooms, its brief, its stream. A draft that cannot be made
// leaves the open one as it was and says why.
export async function openDraft(id: string | (() => Promise<string>), room?: string) {
  // a draft on screen stays there, dimmed, while the next one is made and read
  const shown = state.status === "ready" || state.status === "empty";
  if (shown) draft.set({ switching: true });
  let target: string;
  try {
    target = typeof id === "string" ? id : await id();
  } catch (e) {
    draft.set({ switching: false, notice: e instanceof Error ? e.message : String(e) });
    return;
  }
  try {
    if (!shown) draft.set(fresh());
    await load(target, room);
    void refreshChat().catch(() => undefined);
  } catch (e) {
    // a draft that cannot be read leaves the open one as it was and says why
    if (shown && !(e instanceof ApiError && e.status === 401)) {
      draft.set({ switching: false, notice: e instanceof Error ? e.message : String(e) });
      if (state.status === "ready") remember(state.id, state.room);
      else setParams({ [DRAFT_PARAM]: NEW, [THREAD_PARAM]: null });
    } else fail(e);
  }
}

// The draft named in the address opens when the address changes (a wait or an object opened from
// another section, Back), the same way the list opens one.
let followed = false;
export function followAddress(asked: string | null, room: string | null, agent: string | null) {
  if (!followed || state.starting || (state.status !== "ready" && state.status !== "empty")) return;
  if (!asked) {
    if (room) {
      if (!state.talking || room !== state.room) void openTalk(undefined, room);
    } else if (agent && talks(state, agent) && (state.talking !== agent || state.room)) void openTalk(agent);
    return;
  }
  if (asked === NEW) {
    if (state.status === "ready") showNew();
  } else if (asked !== state.id || state.status === "empty") void openDraft(asked, room ?? undefined);
  else if (room && room !== state.room) void selectRoom(room);
}

const createObject = (b: Builder, title: string, from?: string) =>
  api<ObjectView>("POST", `/agents/${b.agent}/objects`, { connection: b.connection, title, ...(from ? { from } : {}) });

// newFromThis starts another draft as a copy of the open one; what is copied the package's schema says.
export function newFromThis() {
  const [from, b] = [state.id, state.builder];
  // a draft without a name gives none to its copy: the agent names it as any other
  const title = state.drafts.find((o) => o.id === from)?.title ?? "";
  if (b) void openDraft(async () => (await createObject(b, title, from)).id, "");
}

// newAgent opens the place of a new agent.
export const newAgent = () => showNew();

// newAgentSaying starts another draft with text as the person's first message; when it does not go, the
// text waits in the prompt box.
export function newAgentSaying(text: string) {
  showNew(text);
  return startThread(text);
}

// What the first message of a thread has made so far. It takes up to four calls – the object, the
// thread, the files, the message – and one that failed is tried again from where it stopped: no second
// draft, no file sent twice. target is the draft the thread is about, "" for a new agent.
type Begun = { target: string; object?: string; room?: string; message: string; parts: Map<string, SentPart> };
let begun: Begun | undefined;

// startThread sends the first message of a thread; the screen moves to the thread once it went. False
// when it did not: the notice says why, and the words stay where they were typed.
export async function startThread(text: string, items: Attached[] = []): Promise<boolean> {
  if (state.starting) return false;
  if (state.talking) return startTalk(state.talking, text);
  const target = state.status === "ready" ? state.id : "";
  if (begun?.target !== target) begun = { target, object: target || undefined, message: crypto.randomUUID(), parts: new Map() };
  const b = begun!;
  draft.set({ starting: true });
  try {
    if (!b.object) {
      if (!state.builder) throw new Error(t().ws.noBuilder);
      b.object = (await createObject(state.builder, "")).id;
    }
    b.room ??= (await api<{ conversation: Conversation }>("POST", `/objects/${b.object}/conversations`, {})).conversation.id;
    for (const a of items) {
      if (b.parts.has(a.key)) continue;
      if (a.kind === "link") b.parts.set(a.key, { type: "link", url: a.url! });
      else if (a.file) b.parts.set(a.key, { type: "file", id: (await uploadFile(b.object, b.room, a.file, () => {}, new AbortController().signal, a.pasted !== undefined)).id });
    }
    const parts = items.flatMap((a) => b.parts.get(a.key) ?? []);
    const q = state.quote;
    if (q && target) parts.push({ type: "quote", conversation: q.conversation, run_id: q.run_id, omit: q.omit });
    await api("POST", `/objects/${b.object}/conversations/${b.room}/messages`, { message_id: b.message, text, ...(parts.length ? { parts } : {}) });
  } catch (e) {
    draft.set({ starting: false, notice: notSent(e) });
    return false;
  }
  begun = undefined;
  await refreshChat().catch(() => undefined);
  // whoever went elsewhere meanwhile stays there: the thread is in the list
  const here = target ? state.id === target && !state.room : state.status === "empty";
  if (here) {
    await load(b.object, b.room).catch(fail);
    draft.set({ quote: undefined });
  }
  draft.set({ starting: false });
  return true;
}

// startTalk sends the first message of a talk, which makes it; sent again after a failure, it is the same
// message to the core.
let first: { agent: string; text: string; id: string } | undefined;
async function startTalk(agent: string, text: string): Promise<boolean> {
  if (first?.agent !== agent || first.text !== text) first = { agent, text, id: crypto.randomUUID() };
  draft.set({ starting: true });
  let id: string;
  try {
    id = (await api<{ conversation: { id: string } }>("POST", `/agents/${encodeURIComponent(agent)}/conversations`, { message_id: first.id, text })).conversation.id;
  } catch (e) {
    draft.set({ starting: false, notice: notSent(e) });
    void refreshChat().catch(() => undefined); // it may have been paused or taken away meanwhile
    return false;
  }
  first = undefined;
  await refreshChat().catch(() => undefined);
  if (state.talking === agent && !state.room) await openTalk(undefined, id).catch(fail);
  draft.set({ starting: false });
  return true;
}

// archiveDraft sends the open draft to the archive and opens the next newest, or the place of a new one.
export async function archiveDraft() {
  const id = state.id;
  try {
    await api("DELETE", `/objects/${id}`);
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
    return;
  }
  draft.set((d) => ({ drafts: d.drafts.filter((o) => o.id !== id), talks: d.talks.filter((c) => c.object !== id) }));
  if (state.drafts[0]) await openDraft(state.drafts[0].id);
  else showNew();
}

// archiveRoom takes the open thread off the list and opens the next one of the draft.
export async function archiveRoom() {
  const [object, room] = [state.id, state.room];
  try {
    await api("PATCH", pathOf(object, room), { archived: true });
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
    return;
  }
  draft.set((d) => ({ rooms: d.rooms.filter((r) => r.id !== room), talks: d.talks.filter((c) => c.id !== room) }));
  if (state.talking && !object) await openTalk(state.talking, state.talks.find((c) => c.agent === state.talking)?.id);
  else if (state.id === object) await openThread(object, state.rooms[0]?.id);
}

// selectRoom switches to a room once its messages are here: until then the last room stays on screen.
// Of two switches under way the later one wins.
let selecting = 0;
export async function selectRoom(id: string) {
  const n = ++selecting;
  const object = state.id;
  const room = state.rooms.find((r) => r.id === id);
  if (!room || room.loaded) {
    draft.set({ room: id });
    remember(object, id);
    return;
  }
  const page = await roomOf(object, id);
  if (state.id !== object) return;
  draft.set((d) => ({
    ...(n === selecting ? { room: id } : {}),
    rooms: d.rooms.map((r) => (r.id === id ? opened(r, page) : r)),
  }));
  if (n === selecting) remember(object, id);
}

// prefetchRooms reads the messages of the rooms not read yet, so a switch to one shows it at once; the
// list calls it when a draft is pointed at.
const fetching = new Set<string>();
export function prefetchRooms() {
  const object = state.id;
  for (const r of state.rooms) {
    if (r.loaded || fetching.has(r.id)) continue;
    fetching.add(r.id);
    void roomOf(object, r.id)
      .then((page) => {
        if (state.id === object) updateRoom(r.id, (x) => (x.loaded ? {} : opened(x, page)));
      })
      .catch(() => undefined)
      .finally(() => fetching.delete(r.id));
  }
}

// notSent says why a message did not go; files are only in a talk about an object.
function notSent(e: unknown): string {
  if (e instanceof ApiError && e.code === "too_large") return state.talking ? t().attach.messageTooLargeTalk : t().attach.messageTooLarge;
  return e instanceof Error ? e.message : String(e);
}

// say sends a message with the files and links attached to it; shown are the parts the person saw. It is on
// screen at once and the core's copy from the stream takes its place. False when it did not go.
export async function say(roomId: string, text: string, sent: SentPart[] = [], shown: MessagePart[] = []): Promise<boolean> {
  const id = crypto.randomUUID();
  const mine: Message = { seq: 0, message_id: id, conversation: roomId, role: "user", author: state.me ?? "", text, fields: [], at: new Date().toISOString(), parts: shown };
  updateRoom(roomId, (r) => ({ messages: [...r.messages, mine], running: true, run: { phase: "sending" } }));
  try {
    await api("POST", `${pathOf(state.id, roomId)}/messages`, sent.length ? { message_id: id, text, parts: sent } : { message_id: id, text });
    return true;
  } catch (e) {
    updateRoom(roomId, (r) => ({ messages: r.messages.filter((m) => m.message_id !== id), running: false, run: undefined }));
    draft.set({ notice: notSent(e) });
    return false;
  }
}

// refreshViews reads again what the core derives from the state: views, the checks of transitions and
// when each action last ran. The stream carries the state, not these; a change of the state or the end
// of an action asks for them, a few changes in a row ask once.
let derivedTimer: ReturnType<typeof setTimeout> | undefined;
export function refreshViews() {
  clearTimeout(derivedTimer);
  derivedTimer = setTimeout(() => {
    if (!state.id) return;
    api<ObjectView>("GET", `/objects/${state.id}`)
      .then(async (o) => {
        const work = o.base ? await agentDraft(o.id).catch(() => state.work) : undefined;
        if (state.id === o.id) draft.set({ views: o.views ?? [], transitions: o.transitions ?? [], readAt: o.rev, preparation: o.preparation, actions: o.actions ?? [], work });
      })
      .catch(() => undefined); // they keep their last value
  }, 300);
}

// changeAgent opens the draft of a published agent and the place of a new thread about it. The code of the
// refusal when there is no draft: the screen says why where it was asked.
export async function changeAgent(agent: string): Promise<string | undefined> {
  const had = state.drafts.find((o) => o.agent === agent);
  if (had) return void (await openThread(had.id));
  try {
    const d = await openAgentDraft(agent);
    await refreshChat().catch(() => undefined);
    await openThread(d.object_id);
  } catch (e) {
    if (e instanceof ApiError) return e.code || "invalid";
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

// fixAnswer takes the answer of a run of the open talk to the draft of the agent: the place of a new thread
// with the answer attached. The code of the refusal, as changeAgent.
export async function fixAnswer(run: string): Promise<string | undefined> {
  const { talking: agent, room: conversation, rooms } = state;
  const said = rooms.find((r) => r.id === conversation)?.messages.filter((m) => m.run_id === run) ?? [];
  if (!agent || !said.length) return;
  const answers = said.filter((m) => m.role === "agent");
  const calls = answers.flatMap((m) => (m.parts ?? []).flatMap((p) => (p.type === "tool-call" ? [{ id: p.id, tool: p.tool, input: p.input, output: p.output, error: p.error }] : [])));
  const why = await changeAgent(agent);
  if (why) return why;
  if (state.status !== "ready" || state.talking || state.work?.agent !== agent) return; // the draft did not open: the notice says why
  draft.set({
    room: "",
    quote: { agent, conversation, run_id: run, omit: [], question: said.find((m) => m.role === "user")?.text, answer: answers.map((m) => m.text).filter(Boolean).join("\n\n"), calls },
  });
}

// omitQuote takes a piece of the quote away; without one, or with nothing left, the whole of it.
export function omitQuote(piece?: string) {
  draft.set((d) => {
    const q = d.quote;
    if (!q || !piece) return { quote: undefined };
    const next = {
      ...q,
      omit: [...q.omit, piece],
      question: piece === "question" ? undefined : q.question,
      answer: piece === "answer" ? undefined : q.answer,
      calls: q.calls?.filter((c) => c.id !== piece),
    };
    return { quote: next.question || next.answer || next.calls?.length ? next : undefined };
  });
}

// These change the draft as a whole: the answer is the draft after it.
async function changeWork(f: (object: string) => Promise<AgentDraft>) {
  const id = state.id;
  try {
    const work = await f(id);
    if (state.id === id) draft.set({ work });
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}
export const moveChanges = () => changeWork(rebaseDraft);
export const takeSide = (path: string, take: "draft" | "base") => changeWork((id) => resolveDraft(id, path, take));
export const forgetChanges = (path?: string) => changeWork((id) => resetDraft(id, path));

// startAction starts a scenario of the package over the object, a review: its result comes in the stream.
export async function startAction(scenario: string) {
  draft.set((s) => ({ actions: s.actions.map((a) => (a.scenario === scenario ? { ...a, running: true } : a)) }));
  try {
    await api("POST", `/objects/${state.id}/runs`, { scenario, rev: state.rev });
  } catch (e) {
    draft.set((s) => ({
      actions: s.actions.map((a) => (a.scenario === scenario ? { ...a, running: false } : a)),
      notice: t().store.actionFailed(e instanceof Error ? e.message : String(e)),
    }));
  }
}

// startOffered presses the button of an offer in an answer: the card of the offer becomes the card of the run.
export async function startOffered(scenario: string, answer: string) {
  try {
    await api("POST", `/objects/${state.id}/runs`, { scenario, answer });
  } catch (e) {
    draft.set({ notice: t().store.actionFailed(e instanceof Error ? e.message : String(e)) });
  }
}

// startPrepare runs everything the package has before the transition; how it goes comes in the stream.
export async function startPrepare(to: string) {
  const id = state.id;
  const set = (x: Parameters<typeof draft.set>[0]) => state.id === id && draft.set(x); // another draft may be open by the answer
  set({ preparing: to });
  try {
    const p = await api<Preparation>("POST", `/objects/${id}/prepare`, { to });
    // the stream may have told more by now; without an id nothing was left to do
    set((s) => ({ preparing: undefined, preparation: !p.id || s.preparation?.id === p.id ? s.preparation : p }));
    if (p.state !== "running" && state.id === id) refreshViews();
  } catch (e) {
    const why = e instanceof ApiError && Array.isArray(e.body.problems) ? (e.body.problems as string[]).join("; ") : e instanceof Error ? e.message : String(e);
    set({ preparing: undefined, notice: t().prepare.refused(why) });
  }
}

// answerQuestions writes what the person said to the questions of the preparation: the core goes on with it when none is
// left. true – they are written.
export async function answerQuestions(to: string, answers: Record<string, { option?: string; text?: string }>): Promise<boolean> {
  const id = state.id;
  const set = (x: Parameters<typeof draft.set>[0]) => state.id === id && draft.set(x);
  try {
    const a = await api<Answered>("POST", `/objects/${id}/answers`, { to, rev: state.readAt, answers });
    set((s) => ({
      transitions: s.transitions.map((x) => (x.to === to ? { ...x, questions: x.questions?.map((q) => (answers[q.id] ? { ...q, answer: answers[q.id].option ?? answers[q.id].text } : q)) } : x)),
      preparation: !a.preparation || s.preparation?.id === a.preparation.id ? s.preparation : a.preparation,
      notice: a.refused ? t().prepare.keptNotGoing(a.refused) : s.notice,
    }));
    if (state.id === id) refreshViews();
    return true;
  } catch (e) {
    const closed = e instanceof ApiError && e.code === "question_closed";
    set((s) => ({
      notice: closed ? t().prepare.questionsChanged : e instanceof Error ? e.message : String(e),
      transitions: closed ? s.transitions.map((x) => (x.to === to ? { ...x, questions: e.body.questions as Question[] } : x)) : s.transitions,
    }));
    if (closed && state.id === id) refreshViews();
    return false;
  }
}

export async function stopPrepare() {
  const id = state.id;
  try {
    const preparation = await api<Preparation>("DELETE", `/objects/${id}/prepare`);
    if (state.id === id) draft.set({ preparation });
  } catch (e) {
    // it ended a moment before
    if (state.id === id && !(e instanceof ApiError && e.code === "no_preparation")) draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

// editField saves a value by hand. It conflicts only when the same field changed since this copy.
export async function editField(field: BriefField, value: unknown) {
  try {
    const o = await api<ObjectView>("PATCH", `/objects/${state.id}/state`, {
      fields: { [field]: { value, rev: state.sources[field]?.rev ?? 0 } },
    });
    draft.set({ ...fromSnapshot(o), lastFilled: field });
  } catch (e) {
    if (e instanceof ApiError && e.code === "field_conflict") {
      draft.set((d) => ({ notice: t().store.fieldConflict(label(d, field)), brief: { ...d.brief, [field]: e.body.current } }));
      return;
    }
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

// startTransition asks the core to move the object on: the run prepares the parameters, people
// confirm them when the wait opens.
// places: where the answers of a new agent go while it is in shadow; asked for again with others, the core puts a new
// confirmation in the place of the open one. true – it is asked for.
export async function startTransition(to: string, places?: Record<string, string>): Promise<boolean> {
  draft.set((s) => ({ moving: to, replacing: s.waits.some((w) => w.to === to) }));
  try {
    await api("POST", `/objects/${state.id}/transitions`, { to, rev: state.rev, places });
    return true;
  } catch (e) {
    draft.set({ moving: undefined, notice: e instanceof Error ? e.message : String(e) });
    return false;
  }
}

// answerWait confirms or refuses the parameters of a wait; the stream reports how it ended.
export async function answerWait(w: Wait, approve: boolean, steps?: string[]) {
  try {
    await api("POST", `/waits/${w.id}/resolve`, { decision: approve ? "approve" : "reject", fingerprint: w.fingerprint, steps });
  } catch (e) {
    draft.set({ notice: e instanceof ApiError && e.code === "agent_closed" ? t().store.agentClosed : e instanceof Error ? e.message : String(e) });
  }
}

export async function rename(title: string) {
  try {
    const o = await api<ObjectView>("PATCH", `/objects/${state.id}`, { title });
    draft.set((d) => ({ name: o.title, drafts: d.drafts.map((x) => (x.id === o.id ? { ...x, title: o.title } : x)) }));
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

function upsertRoom(c: Conversation, patch: Partial<Room> = {}) {
  draft.set((d) => {
    const exists = d.rooms.some((r) => r.id === c.id);
    return {
      rooms: exists
        ? d.rooms.map((r) => (r.id === c.id ? { ...r, title: c.title || r.title, ...patch } : r))
        : [{ ...newRoom(c), ...patch }, ...d.rooms],
    };
  });
}

function updateRoom(id: string, patch: (r: Room) => Partial<Room>) {
  draft.set((d) => ({ rooms: d.rooms.map((r) => (r.id === id ? { ...r, ...patch(r) } : r)) }));
}

// merge keeps one copy of each message: the core's copy replaces the optimistic one by message_id.
function merge(core: Message[], local: Message[]): Message[] {
  const out = [...core];
  for (const m of local) {
    if (m.seq && out.some((x) => x.seq === m.seq)) continue;
    if (!m.seq && out.some((x) => x.message_id && x.message_id === m.message_id)) continue;
    out.push(m);
  }
  return out.sort((a, b) => (a.seq || Infinity) - (b.seq || Infinity));
}

function addMessage(m: Message) {
  // the stream does not carry the reader's rating: the copy here keeps it
  updateRoom(m.conversation, (r) => {
    // a change of a message before the pages read here comes with its own page
    if (r.earlier && m.seq && m.seq < firstSeq(r.messages)) return {};
    const had = r.messages.find((x) => x.seq && x.seq === m.seq);
    return { messages: merge([had?.rating && !("rating" in m) ? { ...m, rating: had.rating } : m], r.messages) };
  });
}

// rate gives the reader's rating to an agent's answer, or takes it back; on a refusal the rating
// goes back to what it was and the reason comes as a notice.
export async function rate(roomId: string, seq: number, value: "up" | "down" | undefined) {
  const id = draft.get().id;
  const room = draft.get().rooms.find((r) => r.id === roomId);
  const before = room?.messages.find((m) => m.seq === seq)?.rating;
  const set = (v: "up" | "down" | undefined) =>
    updateRoom(roomId, (r) => ({ messages: r.messages.map((m) => (m.seq === seq ? { ...m, rating: v } : m)) }));
  set(value);
  try {
    await api("PUT", `${pathOf(id, roomId)}/messages/${seq}/rating`, { value: value ?? null });
  } catch (e) {
    set(before);
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
  }
}

// apply folds an event of the object into the store.
function apply(e: ObjectEvent) {
  const d = e.data;
  switch (e.type) {
    case "object":
      draft.set((s) => ({
        name: d.title || s.name,
        attrs: d.attrs ?? s.attrs,
        drafts: d.title === undefined ? s.drafts : s.drafts.map((x) => (x.id === s.id ? { ...x, title: d.title } : x)),
      }));
      break;
    case "members":
      draft.set({ members: d.members });
      break;
    case "conversation":
      if (d.archived_at) draft.set((s) => ({ rooms: s.rooms.filter((r) => r.id !== d.id) }));
      else {
        upsertRoom(d);
        draft.set((s) => ({ talks: s.talks.map((c) => (c.id === d.id ? { ...c, title: d.title || c.title } : c)) }));
      }
      break;
    case "message":
      addMessage(d);
      break;
    case "memory":
      updateRoom(d.conversation, () => ({ memory: d }));
      break;
    case "wait.opened":
      draft.set((s) => ({ waits: [...s.waits.filter((w) => w.id !== d.id), d], moving: undefined }));
      break;
    case "wait.closed":
      draft.set((s) => ({ waits: s.waits.filter((w) => w.id !== d.wait_id) }));
      break;
    case "artifact":
      draft.set((s) => ({ artifacts: [...s.artifacts, d] }));
      break;
    case "stage":
      draft.set((s) => ({ stage: Math.max(0, s.stages.findIndex((x) => x.id === d.to)), moving: undefined }));
      // a new stage may be a published agent: the list says so at once, and what the core derives changes too
      void refreshChat().catch(() => undefined);
      void refreshAgents();
      refreshViews();
      break;
    case "draft":
      refreshViews();
      break;
    case "prepare":
      draft.set({ preparation: d, preparing: undefined });
      if (d.state !== "running") refreshViews();
      break;
    case "message.part":
      // A part of an answer being written: a tool call, its result in place of the call, reasoning.
      updateRoom(d.conversation, (r) => ({
        messages: r.messages.map((m) => {
          if (m.message_id !== d.message_id) return m;
          const parts = [...(m.parts ?? [])];
          const i = parts.findIndex((p) => p.type === d.part.type && "id" in p && p.id === d.part.id);
          if (i >= 0) parts[i] = { ...parts[i], ...d.part };
          else parts.push(d.part);
          return { ...m, parts };
        }),
      }));
      break;
    case "run": {
      // a publication that gave way to another choice of the place says nothing: the next one is on its way
      const gaveWay = d.status === "cancelled" && String(d.error ?? "").startsWith("superseded");
      // An action over the object: running until it is done, then what it changed is read again.
      if (d.scenario) {
        draft.set((s) => ({ actions: s.actions.map((a) => (a.scenario === d.scenario ? { ...a, running: d.state !== "done" } : a)) }));
        if (d.state === "done") {
          // a step of a preparation: its card says how it ended
          const step = state.transitions.some((x) => x.prepare?.steps.some((s) => s.scenario === d.scenario)) && !!state.preparation;
          if (d.status && d.status !== "ok" && !step && !gaveWay) draft.set({ notice: t().store.actionFailed(d.error ?? d.status) });
          refreshViews();
        }
        break;
      }
      // A transition's run that ended before its wait opened: say why and free the button.
      if (!d.conversation && d.state === "done" && !gaveWay)
        draft.set((s) => (s.moving ? { moving: undefined, notice: d.status !== "ok" ? t().store.moveFailed(d.error ?? d.status ?? "") : s.notice } : {}));
      if (d.conversation)
        updateRoom(d.conversation, () => ({
          running: d.state !== "done",
          run: { id: d.run_id, phase: d.state, status: d.status, error: d.error },
        }));
      if (d.state === "done" && d.status && d.status !== "ok" && d.status !== "cancelled" && d.status !== "partial" && d.conversation) {
        // over the limit the person can do something about: ask for less
        const text = d.status === "budget_exceeded" ? t().chat.overLimit : t().chat.noAnswer;
        addMessage({
          seq: 0,
          conversation: d.conversation,
          role: "agent",
          author: "",
          text,
          // what went wrong is written for whoever makes the agent, not for the one who asked: it is behind a button
          parts: [
            { type: "text", text },
            { type: "data", name: "failure", data: { status: d.status, error: d.error } },
          ],
          fields: [],
          at: new Date().toISOString(),
          message_id: `failed-${d.run_id}`,
        });
      }
      break;
    }
    case "state": {
      const changed: string[] = d.changed ?? [];
      draft.set((s) => {
        const sources = { ...s.sources };
        for (const p of changed) {
          if (d.source === "person") for (const k of Object.keys(sources)) if (k.startsWith(fieldOf(p) + "/")) delete sources[k];
          sources[p] = { rev: d.rev, source: d.source, conversation_id: d.conversation, run_id: d.run_id, by: d.by, at: new Date().toISOString() };
        }
        const brief = { ...s.brief };
        for (const [k, v] of Object.entries(d.values ?? {})) {
          if (v === null || v === undefined) delete brief[k];
          else brief[k] = v;
        }
        return { brief, sources, missing: d.missing ?? s.missing, rev: d.rev, lastFilled: changed[0] ? fieldOf(changed[0]) : s.lastFilled };
      });
      refreshViews();
      break;
    }
  }
}
