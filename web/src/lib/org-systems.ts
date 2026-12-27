import { api } from "./api";

// The systems an administrator adds to the organization by the address of an MCP server (039). A key goes with the check
// and with the adding only, and comes back from neither.

export type NewSystem = {
  name: string;
  title: string;
  url: string;
  // none – the server asks for no key: then there is no value
  auth: { type: "header"; header: string; prefix: string } | { type: "none" };
  values?: { key: string };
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
};
// who administers the organization, and whether the person is alone in it: then nobody else is spoken of
export type OrgPeople = { administrators: string[]; alone: boolean };

const at = (name: string) => `/organization/systems/${encodeURIComponent(name)}`;
export const checkNewSystem = (s: NewSystem) => api<Checked>("POST", "/organization/systems/check", s);
export const addSystem = (s: NewSystem & { digest: string; keys?: Whose; key_name?: string }) => api<AddedSystem>("POST", "/organization/systems", s);
export const addedSystem = (name: string) => api<AddedSystem>("GET", at(name));
export const editSystem = (name: string, to: Partial<Pick<AddedSystem, "title" | "about" | "category" | "keys">>) => api<AddedSystem>("PATCH", at(name), to);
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
