import { useSyncExternalStore } from "react";
import { api, ApiError, type KeyGiven } from "./api";

// The keys of the person for the systems of the installation (037): entered once, each serves any of their agents.
// A key has a name and no value here: the core shows it to nobody.
export type KeyAgent = {
  // the name of the agent, or the draft: then object is its id and title its name
  agent?: string;
  object?: string;
  title?: string;
  state: "ok" | "refused" | "revoked";
  // the key is of another account now: the owner agrees anew
  held_reason?: string;
  reads: number;
  asks: number;
  auto: number;
  // open questions about its changes: another key closes them
  waits: number;
};
export type Key = {
  id: string;
  system: string;
  title: string;
  name: string;
  address?: string;
  // the installation closed the address: nothing is sent there
  address_gone?: boolean;
  acts_as?: string;
  state: "ok" | "refused" | "revoked";
  set_at: string;
  checked_at?: string;
  revoked_at?: string;
  // its server did not show that it looks at keys: nobody knows whether this one is good
  unproved?: boolean;
  // the person signed in on the page of the service. ends_at is when they have to again; token_ends_at – when it stops, for
  // a service that does not let it go on by itself
  sign_in?: boolean;
  ends_at?: string;
  token_ends_at?: string;
  // links the person sends are read with it
  links?: boolean;
  agents: KeyAgent[];
};
// a key for a system the package of one agent describes: it stays with that agent
export type OwnKey = { system: string; agent?: string; object?: string; title?: string; acts_as?: string; state: "ok" | "refused" };
export type Keys = { items: Key[]; own: OwnKey[] };
// a key as an administrator sees it: whose it is, never what the person calls it
export type OrgKey = {
  id: string;
  system: string;
  title: string;
  owner: string;
  acts_as?: string;
  state: "ok" | "refused" | "revoked";
  set_at: string;
  checked_at?: string;
  revoked_at?: string;
  agents: { agent?: string; state: string }[];
};

const at = (id: string, tail = "") => `/me/keys/${encodeURIComponent(id)}${tail}`;
export const keysOf = (system: string) => api<Keys>("GET", `/me/keys?system=${encodeURIComponent(system)}`).then((r) => r.items);
export const addKey = (system: string, body: KeyGiven) => api<Key>("POST", "/me/keys", { system, ...body });
export const renameKey = (id: string, name: string) => api<Key>("PATCH", at(id), { name });
// object is the draft in whose talk the key was asked for: its agent goes on by itself then
export const replaceKey = (id: string, body: KeyGiven, object?: string) => api<Key>("PUT", at(id) + (object ? `?object=${encodeURIComponent(object)}` : ""), body);
export const checkKey = (id: string) => api<Key>("POST", at(id, "/check"));
// what became of a sign-in at its service: ended there too, kept as another key is by the same page, or nobody knows
export type ServiceSaid = { service: "ended" | "kept" | "unknown"; host?: string; disconnect?: string };
export const deleteKey = (id: string, moveTo?: string, account?: "same" | "other") => {
  const q = new URLSearchParams();
  if (moveTo) q.set("move_to", moveTo);
  if (moveTo && account) q.set("account", account);
  return api<ServiceSaid | undefined>("DELETE", at(id) + (q.size ? `?${q}` : ""));
};
export const orgKeys = () => api<{ items: OrgKey[] }>("GET", "/organization/keys").then((r) => r.items);
export const revokeOrgKey = (id: string) => api<void>("DELETE", `/organization/keys/${encodeURIComponent(id)}`);

// AccountAsked is what the core says before the key of an agent becomes one of another account, or of nobody knows whose.
export type AccountAsked = { was: string; now: string; address_changed: boolean; agents: KeyAgent[]; waits: number };
export function accountAsked(e: unknown): AccountAsked | undefined {
  if (!(e instanceof ApiError) || e.code !== "account_changed") return undefined;
  const b = e.body as Partial<AccountAsked>;
  return { was: b.was ?? "", now: b.now ?? "", address_changed: !!b.address_changed, agents: b.agents ?? [], waits: b.waits ?? 0 };
}

export const works = (k: Key) => k.state === "ok" && !k.address_gone;
// what the person has to look at: a key that does not work, or an agent that waits for their word on it
export const needsLook = (k: Key) => !works(k) || k.agents.some((a) => a.held_reason);

// The last list, for the screen and for the mark in the menu alike.
let last: Keys | undefined;
let asked = 0;
const heard = new Set<() => void>();
export async function loadKeys(): Promise<Keys> {
  const n = ++asked;
  const r = await api<Keys>("GET", "/me/keys").catch((e) => {
    // a session of a token is of no person, and an installation may keep no keys: there are none
    if (e instanceof ApiError && (e.code === "person_only" || e.code === "off")) return { items: [], own: [] };
    throw e;
  });
  // an answer to an older question does not take the place of a newer one
  if (n === asked) {
    last = r;
    heard.forEach((f) => f());
  }
  return r;
}
export const useKeys = () =>
  useSyncExternalStore(
    (f) => {
      heard.add(f);
      return () => heard.delete(f);
    },
    () => last,
  );
