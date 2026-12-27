import { useSyncExternalStore } from "react";
import { api } from "./api";

// The releases newer than this core (GET /v1/operator/update), for the platform only. No releases mean "the latest
// one" only when the check is on and has had an answer.
export type Release = { version: string; url: string; published_at: string; security: boolean; breaking: boolean };
export type Update = {
  version: string;
  check: "on" | "off" | "dev";
  checked_at: string | null;
  check_failed: boolean;
  releases: Release[];
  level: "security" | "breaking" | "regular" | null;
  more: boolean;
  how: "installer" | "manual";
  folder: string | null;
};

const EVERY = 10 * 60_000;

let last: Update | undefined;
let asked = 0;
const heard = new Set<() => void>();
const set = (u: Update | undefined) => {
  last = u;
  heard.forEach((f) => f());
};

async function take(ask: () => Promise<Update>) {
  const n = ++asked;
  const u = await ask();
  // an answer to an older question does not take the place of a newer one, nor of another person
  if (n === asked) set(u);
}
// A core that does not answer leaves what is known: the next question is not far.
export const loadUpdate = () => take(() => api<Update>("GET", "/operator/update")).catch(() => {});
export const checkUpdate = () => take(() => api<Update>("POST", "/operator/update/check"));

// watchUpdate keeps the answer fresh while the page is looked at; it returns what ends that.
export function watchUpdate(): () => void {
  let at = 0;
  const ask = () => {
    if (document.visibilityState !== "visible" || Date.now() - at < EVERY - 1000) return;
    at = Date.now();
    void loadUpdate();
  };
  ask();
  const timer = window.setInterval(ask, EVERY);
  document.addEventListener("visibilitychange", ask);
  return () => {
    window.clearInterval(timer);
    document.removeEventListener("visibilitychange", ask);
    asked++;
    set(undefined);
  };
}

const subscribe = (f: () => void) => {
  heard.add(f);
  return () => void heard.delete(f);
};
export const useUpdate = () => useSyncExternalStore(subscribe, () => last);
