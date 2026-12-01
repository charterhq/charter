import { useSyncExternalStore } from "react";

// The state of the screen in the address: the section, the window and filters of the journal, the
// open run and step. A change of section or run is a new entry of the history (Back returns to it),
// the rest replaces the current one. Parameters of others (draft, kit) and history.state are kept.

type Listener = () => void;
const listeners = new Set<Listener>();
let search = typeof location === "undefined" ? "" : location.search;

function notify() {
  if (search === location.search) return;
  search = location.search;
  listeners.forEach((f) => f());
}

if (typeof window !== "undefined") window.addEventListener("popstate", notify);

function subscribe(f: Listener) {
  listeners.add(f);
  return () => listeners.delete(f);
}

// useSearch is the query of the address; components redraw when it changes.
export function useSearch(): URLSearchParams {
  const s = useSyncExternalStore(subscribe, () => search);
  return new URLSearchParams(s);
}

export function param(name: string): string | null {
  return new URLSearchParams(location.search).get(name);
}

// setParams changes the named parameters (null removes one) and leaves the others; push makes a new
// entry of the history.
export function setParams(patch: Record<string, string | null>, push = false) {
  const url = new URL(location.href);
  for (const [k, v] of Object.entries(patch)) {
    if (v === null || v === "") url.searchParams.delete(k);
    else url.searchParams.set(k, v);
  }
  if (url.search === location.search) return;
  if (push) history.pushState(history.state, "", url);
  else history.replaceState(history.state, "", url);
  notify();
}

// replaceParams replaces every parameter for which own says yes with next and keeps the rest.
export function replaceParams(own: (name: string) => boolean, next: URLSearchParams, push = false) {
  const url = new URL(location.href);
  for (const k of [...url.searchParams.keys()]) if (own(k)) url.searchParams.delete(k);
  for (const [k, v] of next) url.searchParams.append(k, v);
  if (url.search === location.search) return;
  if (push) history.pushState(history.state, "", url);
  else history.replaceState(history.state, "", url);
  notify();
}
