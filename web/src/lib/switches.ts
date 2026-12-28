import { api } from "./api";

// The switches of the functions of a system (038): off is off for every agent of the person, or of the organization
// when an administrator closed it; on gives nobody anything.
export type FunctionItem = {
  name: string;
  title: string;
  words?: string;
  effect: "read" | "change";
  listed?: boolean;
  on: boolean;
  off?: "owner" | "new" | "organization" | "installation";
  why?: string;
  // the server does not show it now
  gone?: boolean;
  // people read links by it
  links?: boolean;
  agents: { agent?: string; object?: string; title?: string; owner?: string }[];
  waits: number;
  // a change of a system added here: whether agents may make it without a question, and what may name its target
  by_itself?: { target?: string; args: string[]; stale?: boolean };
};
export type Scope = "own" | "org";

const at = (scope: Scope, system: string) => `${scope === "org" ? "/organization" : "/me"}/systems/${encodeURIComponent(system)}/functions`;
export const functionsOf = (scope: Scope, system: string) => api<{ items: FunctionItem[] }>("GET", at(scope, system)).then((r) => r.items);
// switchFunctions sends what the person saw with each word: "on" is for that alone.
export const switchFunctions = (scope: Scope, system: string, items: Pick<FunctionItem, "name" | "effect">[], on: boolean) =>
  api<{ items: FunctionItem[] }>("PATCH", at(scope, system), {
    functions: Object.fromEntries(items.map((f) => [f.name, scope === "org" ? { closed: !on } : { on, effect: f.effect }])),
  }).then((r) => r.items);
