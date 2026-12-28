import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "./api";

// A person signs in to a system on the page of its service instead of pasting a key (045). The page opens in a tab of its
// own; what is typed here stays, and this window learns from the core how it ended.
export type SignInWay = { host: string; only?: boolean; disconnect?: string };
export type Begun = { id: string; url: string; host: string; paste?: boolean };
export type SignInState = { id: string; system: string; state: "started" | "exchanging" | "ready" | "used" | "failed" | "expired"; error?: string };

const at = (id: string, tail = "") => `/me/sign-ins/${encodeURIComponent(id)}${tail}`;
export const beginSignIn = (system: string) => api<Begun>("POST", "/me/sign-ins", { system, return_to: returnTo() });
export const signInState = (id: string) => api<SignInState>("GET", at(id));

// the tab that comes back shows a word and not the whole of Charter, see SignedBack
export const BACK = "signed_in";
export const returnTo = () => `${new URL(".", document.baseURI).pathname}?${BACK}=1`;

const LOOK = 1500;

export type SignIn = Pick<ReturnType<typeof useSignIn>, "paste" | "came" | "waiting" | "needsAddress" | "link" | "error" | "ended">;

// useSignIn takes a person to the page of a service and waits for them. begin asks the core for the page; came is the sign-in that is ready to become a key.
export function useSignIn<T = void>(begin: (what: T) => Promise<Begun>) {
  const [begun, setBegun] = useState<Begun>();
  const [opening, setOpening] = useState(false);
  // the browser let no tab open: the person opens it by a link
  const [blocked, setBlocked] = useState(false);
  const [came, setCame] = useState<string>();
  const [error, setError] = useState<unknown>();
  const [ended, setEnded] = useState<"refused" | "server" | "expired" | "app" | "not_admin">();
  // each beginning has its number: an answer to one that was left does nothing in the next
  const turn = useRef(0);

  const clear = useCallback(() => {
    turn.current++;
    setBegun(undefined);
    setOpening(false);
    setBlocked(false);
    setCame(undefined);
    setError(undefined);
    setEnded(undefined);
  }, []);

  const hear = useCallback((s: SignInState) => {
    if (s.state === "ready") setCame(s.id);
    else if (s.state === "failed" || s.state === "expired") {
      setBegun(undefined);
      setEnded(s.state === "expired" ? "expired" : s.error === "refused" || s.error === "app" || s.error === "not_admin" ? s.error : "server");
    }
  }, []);

  // go is called from the press itself: a browser opens a tab only then, so it is there before the core answers
  const go = async (what: T) => {
    if (opening) return;
    clear();
    const mine = turn.current;
    const tab = window.open("", "_blank");
    if (tab) tab.opener = null;
    setOpening(true);
    try {
      const b = await begin(what);
      if (mine !== turn.current) return tab?.close();
      setBegun(b);
      if (tab) tab.location.replace(b.url);
      else setBlocked(true);
    } catch (e) {
      tab?.close();
      if (mine === turn.current) setError(e);
    } finally {
      if (mine === turn.current) setOpening(false);
    }
  };

  const id = came ? undefined : begun?.id;
  useEffect(() => {
    if (!id) return;
    const mine = turn.current;
    let timer = 0;
    let live = true;
    const look = async () => {
      clearTimeout(timer);
      const s = await signInState(id).catch(() => undefined);
      if (!live || mine !== turn.current) return;
      if (s) hear(s);
      timer = window.setTimeout(look, LOOK);
    };
    // a browser slows the timers of a tab nobody looks at: ask at once when the person is back
    const seen = () => document.visibilityState === "visible" && void look();
    timer = window.setTimeout(look, LOOK);
    document.addEventListener("visibilitychange", seen);
    return () => {
      live = false;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", seen);
    };
  }, [id, hear]);

  // paste gives the address the browser stopped at; a wrong one leaves the sign-in as it is
  const paste = async (address: string) => {
    if (!begun) return;
    const mine = turn.current;
    setError(undefined);
    try {
      const s = await api<SignInState>("POST", at(begun.id, "/return"), { address });
      if (mine === turn.current) hear(s);
    } catch (e) {
      if (mine === turn.current) setError(e);
    }
  };

  return { go, paste, clear, came, waiting: !!begun && !came, opening, needsAddress: !!begun?.paste, link: blocked ? begun?.url : undefined, error, ended };
}
