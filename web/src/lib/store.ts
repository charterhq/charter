import { useSyncExternalStore } from "react";
import { loadEntitlements } from "./entitlements";
import { forget, remember as rememberRecent } from "./palette/recent";
import { onLang, t } from "@/i18n";
import { param, setParams } from "./url";
import { orgId, setOrgs } from "./org";
import {
  ApiError,
  BUILDER,
  api,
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
  type SentPart,
  type ObjectEvent,
  type ObjectSummary,
  type ObjectView,
  type Stage,
  type Artifact,
  type ObjectAction,
  type ObjectLabels,
  type ObjectViewText,
  type Transition,
  type Wait,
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
  // A run answering this room is under way: the chat shows "typing".
  running: boolean;
  // The last run about this room as the object's stream reports it: the chat shows its phase.
  run?: RoomRun;
};

// Phases of a run from the object's events; "sending" is the UI's own until the core takes the message.
export type RoomRun = { id?: string; phase: "sending" | "accepted" | "running" | "waiting" | "done"; status?: string; error?: string };

export type Draft = {
  // empty: the person has no drafts yet, the first one starts from a button.
  status: "loading" | "ready" | "login" | "error" | "empty";
  error?: string;
  // Another draft is being read: the open one stays on screen, dimmed, until the next one is whole.
  switching?: boolean;
  // A short notice: an edit that lost to a newer one, a stream that dropped.
  notice?: string;
  me?: string;
  // the full name and the email the provider gives, if any
  meName?: string;
  meEmail?: string;
  // the platform team sees the journal of every run
  platform?: boolean;
  // spec 022: the person administers the organization of the tab; is a member of no organization, or
  // not of the one the address names
  admin?: boolean;
  noOrg?: boolean;
  id: string;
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
  rooms: Room[];
  room: string;
  live: boolean;
  // The field the builder filled last: the canvas highlights it for a moment.
  lastFilled?: BriefField;
  // A request to show a field on the canvas; `n` grows so the same field can be asked twice.
  focus?: { field: BriefField; n: number };
  // Below lg the chat and the agent are tabs: which one is open.
  pane: "chat" | "agent";
  // The person's other drafts, newest first: the menu of the draft name switches between them.
  drafts: ObjectSummary[];
};

export const CANVAS = "canvas";

const empty: Draft = {
  status: "loading",
  id: "",
  name: "",
  attrs: {},
  members: [],
  fields: [],
  brief: {},
  sources: {},
  missing: [],
  rev: 0,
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
  pane: "chat",
  drafts: [],
};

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

// Chat → canvas: open the brief and point at the field.
export function focusField(field: BriefField) {
  draft.set((d) => ({ focus: { field, n: (d.focus?.n ?? 0) + 1 }, pane: "agent" }));
}

// Canvas → chat: open the room a value came from.
export function showRoom(id: string) {
  if (draft.get().rooms.some((r) => r.id === id)) void selectRoom(id).then(() => draft.set({ pane: "chat" }));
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
    name: o.title || t().store.newAgent,
    attrs: o.attrs,
    members: o.members,
    fields: o.fields,
    schema: (o as ObjectView & { schema?: Record<string, any> }).schema,
    brief: o.state,
    sources: o.sources,
    missing: o.missing,
    rev: o.rev,
    stages,
    stage: Math.max(0, stages.findIndex((s) => s.id === o.stage)),
    transitions: o.transitions ?? [],
    labels: o.labels ?? {},
    views: o.views ?? [],
    actions: o.actions ?? [],
    artifacts: o.artifacts ?? [],
    waits: o.waits ?? [],
    rooms: o.conversations.map((c) => known.get(c.id) ?? newRoom(c)),
  };
}

function newRoom(c: Conversation): Room {
  return { id: c.id, title: c.title, messages: [], loaded: false, running: false };
}

let unsubscribe: (() => void) | undefined;

// messagesOf reads the messages of a conversation.
const messagesOf = (object: string, room: string) =>
  api<{ messages: Message[] }>("GET", `/objects/${object}/conversations/${room}/messages?limit=200`).then((r) => r.messages);

// load reads the snapshot of an object and the messages of its open conversation, puts them on screen
// in one step and follows its events from there. Until then the screen keeps what it shows (another
// draft, dimmed); of two loads under way the later one wins.
let loads = 0;
// lookOnly is the object to open without starting a conversation in it (openOnly); taken by its load
let lookOnly: string | undefined;
export function openOnly(id: string) {
  lookOnly = id;
}
async function load(id: string) {
  const n = ++loads;
  const look = lookOnly === id;
  if (look) lookOnly = undefined;
  const o = await api<ObjectView>("GET", `/objects/${id}`);
  if (n !== loads) return;
  const same = o.id === state.id;
  const snap = fromSnapshot(o);
  const rooms = snap.rooms ?? [];
  const room = same && rooms.some((r) => r.id === state.room) ? state.room : (rooms[0]?.id ?? "");
  const open = rooms.find((r) => r.id === room);
  let ready = rooms;
  let notice: string | undefined;
  // a draft without a conversation gets its first one before it is shown, so it appears with it – unless
  // it is opened to look (openOnly): then it shows without one, a new one a button away
  if (!rooms.length && !look) {
    let failed: unknown;
    const first = await api<{ conversation: Conversation; message: Message }>("POST", `/objects/${o.id}/conversations`, {}).catch((e) => void (failed = e));
    if (n !== loads) return;
    if (first) ready = [{ ...newRoom(first.conversation), loaded: true, messages: [first.message] }];
    // the draft is shown without a conversation and says why; a new one is a button away
    else notice = failed instanceof Error ? failed.message : String(failed);
  }
  const shownRoom = room || (ready[0]?.id ?? "");
  if (open && !open.loaded) {
    const messages = await messagesOf(o.id, room).catch(() => undefined);
    if (n !== loads) return;
    if (messages) ready = rooms.map((r) => (r.id === room ? { ...r, loaded: true, messages: merge(messages, r.messages) } : r));
  }
  unsubscribe?.();
  // another draft starts clean: nothing of the last one stays but the person and the layout
  const base: Partial<Draft> = same ? {} : { ...empty, me: state.me, meName: state.meName, meEmail: state.meEmail, platform: state.platform, admin: state.admin, noOrg: state.noOrg, pane: state.pane, drafts: state.drafts, focus: undefined };
  draft.set({ ...base, ...snap, rooms: ready, room: shownRoom, status: "ready", error: undefined, switching: false, ...(notice ? { notice } : {}) });
  remember(o.id);
  rememberRecent(state.me, { kind: o.agent === BUILDER.agent ? "draft" : "object", id: o.id, title: o.title, subtitle: o.agent === BUILDER.agent ? undefined : o.agent });
  unsubscribe = subscribe(o.id, o.last_seq, {
    event: apply,
    reset: () => void load(o.id).catch(fail),
    status: (live) => draft.set({ live }),
  });
  if (open && !ready.find((r) => r.id === room)?.loaded) await selectRoom(room);
}

onEntitlementDenied(() => void loadEntitlements());
// loginRefused is the text of a login the organization refused (spec 021): the core sends the browser
// back with login_error in the address, and it is what the login screen says before anything else.
function loginRefused(): string | undefined {
  return param("login_error") === "entitlement_denied" ? t().entitlements.loginRefused : undefined;
}

onSessionEnd(() => {
  unsubscribe?.();
  unsubscribe = undefined;
  draft.set({ status: "login", error: loginRefused() ?? t().store.sessionEnded });
});

function fail(e: unknown) {
  if (e instanceof ApiError && e.status === 401) {
    draft.set({ status: "login", error: loginRefused() ?? (draft.get().me ? t().store.sessionEnded : undefined) });
    return;
  }
  draft.set({ status: "error", error: e instanceof Error ? e.message : String(e) });
}

// boot opens the draft named in the address, else the newest one of the person, else shows the empty
// screen: a draft is made by the person, not by opening the page. Calls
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
    draft.set({ me: me.person, meName: me.account?.name, meEmail: me.account?.email, platform: !!me.platform,
      admin: current ? current.role === "admin" : me.role === "admin", noOrg });
    if (noOrg) {
      draft.set({ status: "empty" });
      return;
    }
    await loadEntitlements();
    const drafts = await refreshDrafts();
    const asked = param(DRAFT_PARAM);
    if (asked) {
      try {
        await load(asked);
        return;
      } catch (e) {
        // a draft archived or not shared with this person: the newest one opens instead
        if (!(e instanceof ApiError) || e.status !== 404) throw e;
        forget(state.me, "object", asked);
        forget(state.me, "draft", asked);
      }
    }
    if (drafts[0]) await load(drafts[0].id);
    else showEmpty();
  } catch (e) {
    fail(e);
  }
}

function showEmpty() {
  unsubscribe?.();
  unsubscribe = undefined;
  draft.set({ ...empty, me: state.me, meName: state.meName, meEmail: state.meEmail, platform: state.platform, admin: state.admin, noOrg: state.noOrg, pane: state.pane, drafts: [], status: "empty" });
  setParams({ [DRAFT_PARAM]: null });
}

// The open draft is kept in the address, so a reload or a shared link comes back to it.
const DRAFT_PARAM = "draft";
function remember(id: string) {
  setParams({ [DRAFT_PARAM]: id });
}

// refreshDrafts reads the list of the person's drafts again; the menu calls it when it opens.
export async function refreshDrafts(): Promise<ObjectSummary[]> {
  const { objects } = await api<{ objects: ObjectSummary[] }>(
    "GET",
    `/agents/${BUILDER.agent}/objects?connection=${BUILDER.connection}&mine=1&limit=20`,
  );
  draft.set({ drafts: objects });
  return objects;
}

async function createObject(): Promise<ObjectView> {
  return api<ObjectView>("POST", `/agents/${BUILDER.agent}/objects`, { connection: BUILDER.connection, title: t().store.newAgent });
}

// openDraft switches to another draft: its rooms, its brief, its stream. A draft that cannot be made
// leaves the open one as it was and says why.
export async function openDraft(id: string | (() => Promise<string>)) {
  // a draft on screen stays there, dimmed, while the next one is made and read
  const shown = state.status === "ready";
  if (shown) draft.set({ switching: true });
  let target: string;
  try {
    target = typeof id === "string" ? id : await id();
  } catch (e) {
    draft.set({ switching: false, notice: e instanceof Error ? e.message : String(e) });
    return;
  }
  try {
    if (!shown) draft.set({ ...empty, me: state.me, meName: state.meName, meEmail: state.meEmail, platform: state.platform, admin: state.admin, noOrg: state.noOrg, pane: state.pane, drafts: state.drafts });
    await load(target);
    void refreshDrafts().catch(() => undefined);
  } catch (e) {
    // a draft that cannot be read leaves the open one as it was and says why
    if (shown && !(e instanceof ApiError && e.status === 401)) {
      draft.set({ switching: false, notice: e instanceof Error ? e.message : String(e) });
      remember(state.id);
    } else fail(e);
  }
}

// The draft named in the address opens when the address changes (a wait or an object opened from
// another section), the same way the draft menu opens one.
let followed = false;
export function followAddress(asked: string | null) {
  if (!followed || !asked || state.status !== "ready" || asked === state.id) return;
  void openDraft(asked);
}

// newFromThis starts another draft as a copy of the open one; what is copied the package's schema says.
export function newFromThis() {
  const from = state.id;
  return openDraft(async () => {
    const o = await api<ObjectView>("POST", `/agents/${BUILDER.agent}/objects`, { connection: BUILDER.connection, title: state.name, from });
    return o.id;
  });
}

// newAgent starts another draft.
export function newAgent() {
  return openDraft(async () => (await createObject()).id);
}

// newAgentSaying starts another draft and sends text to it as the person's first message. The text goes
// only to the new draft: when it could not be made or has no conversation, nothing is sent (the draft
// says why). True when the text went.
export async function newAgentSaying(text: string): Promise<boolean> {
  const prev = state.id;
  await newAgent();
  if (state.id === prev || state.status !== "ready" || !state.room) return false;
  await say(state.room, text);
  return true;
}

// archiveDraft sends the open draft to the archive and opens the next newest, or the empty screen.
export async function archiveDraft() {
  const id = state.id;
  try {
    await api("DELETE", `/objects/${id}`);
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
    return;
  }
  const next = state.drafts.find((o) => o.id !== id)?.id;
  draft.set((d) => ({ drafts: d.drafts.filter((o) => o.id !== id) }));
  if (next) await openDraft(next);
  else showEmpty();
}

// A new room opens with what the brief still lacks: the core writes the first message. A second
// call while one is being opened gets the same room instead of another.
let opening: Promise<void> | undefined;
export function openRoom() {
  opening ??= createRoom().finally(() => (opening = undefined));
  return opening;
}

async function createRoom() {
  const { conversation, message } = await api<{ conversation: Conversation; message: Message }>(
    "POST",
    `/objects/${state.id}/conversations`,
    {},
  );
  upsertRoom(conversation, { loaded: true });
  addMessage(message);
  draft.set({ room: conversation.id });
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
    return;
  }
  const messages = await messagesOf(object, id);
  if (state.id !== object) return;
  draft.set((d) => ({
    ...(n === selecting ? { room: id } : {}),
    rooms: d.rooms.map((r) => (r.id === id ? { ...r, loaded: true, messages: merge(messages, r.messages) } : r)),
  }));
}

// prefetchRooms reads the messages of the rooms not read yet, so a switch to one shows it at once; the
// room menu calls it when it is pointed at.
const fetching = new Set<string>();
export function prefetchRooms() {
  const object = state.id;
  for (const r of state.rooms) {
    if (r.loaded || fetching.has(r.id)) continue;
    fetching.add(r.id);
    void messagesOf(object, r.id)
      .then((messages) => {
        if (state.id === object) updateRoom(r.id, (x) => (x.loaded ? {} : { loaded: true, messages: merge(messages, x.messages) }));
      })
      .catch(() => undefined)
      .finally(() => fetching.delete(r.id));
  }
}

// say sends a message; it shows at once and is replaced by the core's copy from the stream.
// say sends a message with the files and links attached to it; shown are the parts the person saw.
export async function say(roomId: string, text: string, sent: SentPart[] = [], shown: MessagePart[] = []) {
  const id = crypto.randomUUID();
  const mine: Message = { seq: 0, message_id: id, conversation: roomId, role: "user", author: state.me ?? "", text, fields: [], at: new Date().toISOString(), parts: shown };
  const room = state.rooms.find((r) => r.id === roomId);
  updateRoom(roomId, (r) => ({ messages: [...r.messages, mine], running: true, run: { phase: "sending" } }));
  try {
    await api("POST", `/objects/${state.id}/conversations/${roomId}/messages`, sent.length ? { message_id: id, text, parts: sent } : { message_id: id, text });
    const first = text || shown.map((p) => (p.type === "file" ? p.name : p.type === "link" ? p.url : "")).find(Boolean) || "";
    if (room && !room.title && first) {
      const title = first.length > 38 ? first.slice(0, 38) + "…" : first;
      updateRoom(roomId, () => ({ title }));
      void api("PATCH", `/objects/${state.id}/conversations/${roomId}`, { title }).catch(() => undefined);
    }
  } catch (e) {
    updateRoom(roomId, (r) => ({ messages: r.messages.filter((m) => m.message_id !== id), running: false, run: undefined }));
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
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
      .then((o) => draft.set({ views: o.views ?? [], transitions: o.transitions ?? [], actions: o.actions ?? [] }))
      .catch(() => undefined); // they keep their last value
  }, 300);
}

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
export async function startTransition(to: string) {
  draft.set({ moving: to });
  try {
    await api("POST", `/objects/${state.id}/transitions`, { to, rev: state.rev });
  } catch (e) {
    draft.set({ moving: undefined, notice: e instanceof Error ? e.message : String(e) });
  }
}

// answerWait confirms or refuses the parameters of a wait; the stream reports how it ended.
export async function answerWait(w: Wait, approve: boolean) {
  try {
    await api("POST", `/waits/${w.id}/resolve`, { decision: approve ? "approve" : "reject", fingerprint: w.fingerprint });
  } catch (e) {
    draft.set({ notice: e instanceof Error ? e.message : String(e) });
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
    await api("PUT", `/objects/${id}/conversations/${roomId}/messages/${seq}/rating`, { value: value ?? null });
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
      draft.set((s) => ({ name: d.title ?? s.name, attrs: d.attrs ?? s.attrs }));
      break;
    case "members":
      draft.set({ members: d.members });
      break;
    case "conversation":
      if (d.archived_at) draft.set((s) => ({ rooms: s.rooms.filter((r) => r.id !== d.id) }));
      else upsertRoom(d);
      break;
    case "message":
      addMessage(d);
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
    case "run":
      // An action over the object: running until it is done, then what it changed is read again.
      if (d.scenario) {
        draft.set((s) => ({ actions: s.actions.map((a) => (a.scenario === d.scenario ? { ...a, running: d.state !== "done" } : a)) }));
        if (d.state === "done") {
          if (d.status && d.status !== "ok") draft.set({ notice: t().store.actionFailed(d.error ?? d.status) });
          refreshViews();
        }
        break;
      }
      // A transition's run that ended before its wait opened: say why and free the button.
      if (!d.conversation && d.state === "done")
        draft.set((s) => (s.moving ? { moving: undefined, notice: d.status !== "ok" ? t().store.moveFailed(d.error ?? d.status ?? "") : s.notice } : {}));
      if (d.conversation)
        updateRoom(d.conversation, () => ({
          running: d.state !== "done",
          run: { id: d.run_id, phase: d.state, status: d.status, error: d.error },
        }));
      if (d.state === "done" && d.status && d.status !== "ok" && d.conversation) {
        addMessage({
          seq: 0,
          conversation: d.conversation,
          role: "agent",
          author: "",
          text: t().store.answerFailed(d.status, d.error ?? ""),
          fields: [],
          at: new Date().toISOString(),
          message_id: `failed-${d.run_id}`,
        });
      }
      break;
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
