import { useSyncExternalStore } from "react";

// The organization the UI works in (spec 022): one tab is one organization, named by its address
// …/o/<slug>/; every request of the tab names it to the core (X-Charter-Org). Without a slug the
// organization the person joined first, as the core takes it.

export type Org = { id: string; name: string; slug: string; role: "admin" | "member" };

const SLUG = /^(.*\/)o\/([a-z0-9][a-z0-9-]{1,38}[a-z0-9])\/?$/;
const match = typeof location === "undefined" ? null : location.pathname.match(SLUG);

// askedSlug is the organization the address names.
export const askedSlug = match?.[2];

// root is the address of the UI without the organization.
export const root = match ? match[1] : typeof location === "undefined" ? "/" : location.pathname.replace(/[^/]*$/, "");

// orgHref is the address of the UI of an organization, with the screen the tab shows now.
export const orgHref = (slug: string) => `${root}o/${slug}/${location.search}`;

type State = { orgs: Org[]; current?: Org; known: boolean };
let state: State = { orgs: [], known: false };
const listeners = new Set<() => void>();

// setOrgs takes the organizations of the person and picks the one of the tab: the address names it,
// else the one the core took (first); an address of an organization the person is no member of picks
// none.
export function setOrgs(orgs: Org[], first: string | undefined) {
  const current = askedSlug ? orgs.find((o) => o.slug === askedSlug) : orgs.find((o) => o.id === first);
  state = { orgs, current, known: true };
  listeners.forEach((f) => f());
}

// orgId is the organization the requests of the tab name; undefined before the core said who signed in.
export const orgId = () => state.current?.id;

export function useOrgs(): State {
  return useSyncExternalStore(
    (f) => {
      listeners.add(f);
      return () => listeners.delete(f);
    },
    () => state,
  );
}
