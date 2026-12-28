import { api } from "./api";
import { returnTo, type Begun, type SignInWay } from "./sign-in";
import type { Lang } from "@/i18n";

// The systems an administrator adds to the organization by the address of an MCP server (039). A key goes with the check
// and with the adding only, and comes back from neither.

export type NewSystem = {
  name: string;
  title: string;
  url: string;
  // none – the server asks for no key: then there is no value
  // fixed – headers besides the key, the same for everybody
  auth: { type: "header"; header: string; prefix: string; fixed?: Record<string, string> } | { type: "none" };
  about?: string;
  category?: string;
  // the server of the catalogue it is added by
  entry?: string;
  values?: { key: string };
  // the sign-in the person has just ended, instead of a value
  sign_in?: string;
  // a function that tells a good key from a wrong one, when the list of the server does not
  check_function?: string;
  // the person was shown a private address and lets Charter go there
  allow_private?: boolean;
};
export type CheckedTool = { name: string; title: string; words?: string; effect: "read" | "change"; checks?: boolean };
export type Checked = { tools: CheckedTool[]; reads: number; changes: number; proof: "list" | "function" | "none"; digest: string; name?: string; keyless?: boolean };
// whose keys the system takes: of one person, or each their own
export type Whose = "one" | "each";
export type AddedSystem = {
  name: string;
  title: string;
  about?: string;
  category?: string;
  server: string;
  added_by?: string;
  // it takes no key: then nothing is said of keys
  keyless?: boolean;
  proof?: Checked["proof"];
  keys?: Whose;
  keys_asked: boolean;
  // whom its removal touches
  agents: string[];
  drafts: number;
  waits: number;
  key_count: number;
  // the application people sign in by, when the service wants one
  app?: SignInAppNow;
};
// An application an administrator makes at a service that registers nobody by itself. What was entered never comes back.
export type SignInAppNow = { state: "ok" | "refused" | "address"; entered_by?: string; entered_at: string; people: number };
export type SignInAppForm = {
  host: string;
  // where the secret goes
  token_host: string;
  // the address of Charter the application has to know
  callback: string;
  secret: "required" | "optional";
  steps: { text: Words; open?: string; callback?: boolean }[];
  app: SignInAppNow | null;
};
// same – the application there is, at another address of Charter
export type SignInApp = { client_id: string; client_secret: string } | { same: true };
// who administers the organization, and whether the person is alone in it: then nobody else is spoken of
export type OrgPeople = { administrators: string[]; alone: boolean };

// A server of the catalogue: what the form asks nobody for. Words come in the languages of the interface.
type Words = Record<Lang, string>;
export type Entry = {
  name: string;
  title: string;
  category: string;
  about: Words;
  // none of a server inside a product: the person enters the address of theirs, and path goes after it
  url?: string;
  path?: string;
  example?: string;
  // one organization may well add it more than once
  several?: boolean;
  // a server with several addresses: the first one is url
  regions?: { title: string; url: string }[];
  // page – people sign in, and there is no key to paste
  key: "required" | "optional" | "none" | "page";
  auth?: { header: string; prefix: string };
  hint?: Words;
  // people sign in on the page of the service; as – self: Charter introduces itself, app: somebody makes an application there
  // what has to be done at the service first
  note?: Words;
  sign_in?: Pick<SignInWay, "only"> & { as: "self" | "app" };
  asks?: { header: string; label: Words; hint: Words; options?: { value: string; title: Words }[] }[];
  // a function that tells a good key from a wrong one, when the list does not
  check?: string;
  docs: string;
};
// serverAt is the address of the server inside a product, from what a person takes for the address of the product.
export function serverAt(address: string, path: string) {
  let a = address.trim().replace(/[?#].*$/, "").replace(/\/+$/, "");
  if (a && !/^[a-z][a-z0-9+.-]*:\/\//i.test(a)) a = `https://${a}`;
  return !a || a.endsWith(path) ? a : a + path;
}
export const catalogEntries = () => api<{ items: Entry[] }>("GET", "/organization/catalog").then((r) => r.items);

const at = (name: string) => `/organization/systems/${encodeURIComponent(name)}`;
export const checkNewSystem = (s: NewSystem) => api<Checked>("POST", "/organization/systems/check", s);
// the page where the administrator signs in to a server that is not added yet
export const beginNewSignIn = (s: NewSystem & { app?: SignInApp }) => api<Begun>("POST", `/organization/systems/sign-in?return_to=${encodeURIComponent(returnTo())}`, s);
export const newSignInApp = (s: NewSystem) => api<SignInAppForm>("POST", "/organization/systems/sign-in-app", s);
export const signInApp = (name: string) => api<SignInAppForm>("GET", `${at(name)}/sign-in-app`);
export const beginSignInByApp = (name: string, app: SignInApp) => api<Begun>("POST", `${at(name)}/sign-in`, { app, return_to: returnTo() });
export const addSystem = (s: NewSystem & { digest: string; keys?: Whose; key_name?: string }) => api<AddedSystem>("POST", "/organization/systems", s);
export const addedSystem = (name: string) => api<AddedSystem>("GET", at(name));
export const editSystem = (name: string, to: Partial<Pick<AddedSystem, "title" | "about" | "category" | "keys">> & { by_itself?: Record<string, string> }) => api<AddedSystem>("PATCH", at(name), to);
export const removeSystem = (name: string) => api<void>("DELETE", at(name));
export const orgPeople = () => api<Partial<OrgPeople>>("GET", "/organization").then((r): OrgPeople => ({ administrators: r.administrators ?? [], alone: !!r.alone }));

const LATIN = "a,b,v,g,d,e,e,zh,z,i,y,k,l,m,n,o,p,r,s,t,u,f,h,c,ch,sh,sch,,y,,e,yu,ya".split(",");
const CYRILLIC = Object.fromEntries([..."абвгдеёжзийклмнопрстуфхцчшщъыьэюя"].map((c, i) => [c, LATIN[i]]));
export const isShortName = (s: string) => /^[a-z][a-z0-9-]{1,31}$/.test(s);
// shortName is what the files of agents call the system: from its title, in the letters the core takes.
export function shortName(title: string) {
  const s = [...title.toLowerCase()].map((c) => CYRILLIC[c] ?? c).join("").replace(/[^a-z0-9]+/g, "-").replace(/^[^a-z]+/, "").slice(0, 32).replace(/-+$/, "");
  // script and charter are the core's own
  return s.length < 2 ? "my-mcp" : s === "script" || s === "charter" ? `${s}-mcp` : s;
}
