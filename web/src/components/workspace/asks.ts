import { callsOf } from "@/lib/step";
import type { Message } from "@/lib/api";

// CONNECT_TOOL is the call a model asks a person to connect something by (026): the core answers it with
// whose connection it is, and the card stands for the call.
export const CONNECT_TOOL = "charter.request_connection";

// functions, scenario and when are of a system the draft need not name yet (030)
export type Asked = { kind: "webhook" | "access" | "system"; name: string; agent: string; object?: string; functions?: string[]; scenario?: string; when?: Record<string, string> };

// Ask is a connection with the words of the agent about it; ok – the core said it was connected at the call.
export type Ask = { asked: Asked; note?: string; ok: boolean };

// askedIn is the connection a call asks for; nothing for a call that looked at the states or failed.
export function askedIn(args: unknown, result: unknown): Ask | undefined {
  const a = args as { kind?: string; note?: string; functions?: { name: string; when?: string }[] } | undefined;
  const r = (typeof result === "string" ? parse(result) : result) as (Partial<Asked> & { state?: string }) | undefined;
  if (!a?.kind || !r || (r.kind !== "webhook" && r.kind !== "access" && r.kind !== "system") || !r.name || !r.agent) return undefined;
  const bare = (n: string) => (n.startsWith(`${r.name}.`) ? n.slice(r.name!.length + 1) : n);
  const wish = r.kind === "system" && Array.isArray(a.functions) ? a.functions.filter((f) => f?.name) : [];
  const more = wish.length ? { functions: wish.map((f) => bare(f.name)), scenario: r.scenario, when: Object.fromEntries(wish.map((f) => [bare(f.name), f.when ?? ""])) } : {};
  return { asked: { kind: r.kind, name: r.name, agent: r.agent, object: r.object, ...more }, note: a.note, ok: r.state === "ok" };
}

function parse(s: string): unknown {
  try {
    return JSON.parse(s);
  } catch {
    return undefined;
  }
}

export const connectKey = (a: Asked) => `${a.kind} ${a.name}`;

// onceEach puts the systems and the accesses of one answer together: one asked for again, with more functions,
// is one row. A webhook has a card of its own: its event comes when it comes.
export function onceEach(asks: Ask[]): Ask[] {
  const out = new Map<string, Ask>();
  for (const a of asks) {
    if (a.asked.kind === "webhook") continue;
    const key = connectKey(a.asked);
    const was = out.get(key);
    const functions = [...new Set([...(was?.asked.functions ?? []), ...(a.asked.functions ?? [])])];
    out.set(key, was ? { asked: { ...was.asked, ...a.asked, ...(functions.length ? { functions } : {}), when: { ...was.asked.when, ...a.asked.when } }, note: a.note || was.note, ok: a.ok } : a);
  }
  return [...out.values()];
}

export const asksIn = (m: Message | undefined): Ask[] => onceEach(callsOf(m, CONNECT_TOOL).flatMap((p) => askedIn(p.input, p.output) ?? []));
