// The recent things a person opened, for the empty palette (spec 018, FR-014): agents, runs, objects and
// drafts, the newest first, 8 at most, one line each. Written where a thing is opened with its title
// known (the page of an agent, the panel of a run, a loaded draft or object), kept in the browser per
// person: another person in the same tab never sees them.

export type RecentKind = "agent" | "run" | "object" | "draft";
export type Recent = { kind: RecentKind; id: string; title: string; subtitle?: string; at: string };

export const RECENT_MAX = 8;

// push puts an entry first, drops an older one of the same thing and keeps the newest RECENT_MAX. Pure.
export function push(list: readonly Recent[], entry: Recent, max = RECENT_MAX): Recent[] {
  return [entry, ...list.filter((r) => !(r.kind === entry.kind && r.id === entry.id))].slice(0, max);
}

// drop takes a thing out: it was not found when opened, or is gone.
export function drop(list: readonly Recent[], kind: RecentKind, id: string): Recent[] {
  return list.filter((r) => !(r.kind === kind && r.id === id));
}

const key = (me: string) => `charter.recent.${me}`;

export function readRecent(me: string | undefined): Recent[] {
  if (!me || typeof localStorage === "undefined") return [];
  try {
    const v = JSON.parse(localStorage.getItem(key(me)) ?? "[]") as Recent[];
    return Array.isArray(v) ? v : [];
  } catch {
    return [];
  }
}

function write(me: string, list: Recent[]) {
  try {
    localStorage.setItem(key(me), JSON.stringify(list));
  } catch {
    // a full storage remembers nothing new
  }
}

export function remember(me: string | undefined, entry: Omit<Recent, "at">) {
  if (!me || typeof localStorage === "undefined") return;
  write(me, push(readRecent(me), { ...entry, at: new Date().toISOString() }));
}

export function forget(me: string | undefined, kind: RecentKind, id: string) {
  if (!me || typeof localStorage === "undefined") return;
  write(me, drop(readRecent(me), kind, id));
}
