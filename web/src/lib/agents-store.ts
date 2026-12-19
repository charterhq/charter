import { useSyncExternalStore } from "react";
import type { AgentRow, WaitRow } from "@/components/agents/types";
import { agents as listAgents, waitPages } from "./api";

// The agents and the waits over them, as the box last showed them, for every place that needs them: the
// section of agents, the palette, the dialogs of an agent opened from anywhere. One poll asks the core –
// the section's, while it is open (setPolling); without it, a place that needs the agents asks once
// (ensure) when what is kept is older than 10 s.
//
// What was last shown stays in the module and in the tab (sessionStorage) for its person: coming back to
// the section or reloading draws it at once while the core is asked again. Another person's agents are
// never drawn.

export type Waits = { waits: WaitRow[]; total: number; next?: string; pages: number };
export type AgentsState = { agents?: AgentRow[]; at?: string; waits?: Waits };

let state: AgentsState = {};
let me: string | undefined;
const listeners = new Set<() => void>();

function set(patch: Partial<AgentsState>) {
  state = { ...state, ...patch };
  keep();
  listeners.forEach((f) => f());
}

const subscribe = (f: () => void) => {
  listeners.add(f);
  return () => listeners.delete(f);
};

export const agentsState = () => state;

export function useAgents(): AgentsState {
  return useSyncExternalStore(subscribe, agentsState);
}

// setAgents and setWaits put what the poll of the section brought.
export function setAgents(agents: AgentRow[]) {
  set({ agents, at: new Date().toISOString() });
}
export function setWaits(waits: Waits) {
  set({ waits });
}

const KEPT = "charter.agents.kept";
type Kept = { me: string; at: string; agents: AgentRow[]; waits?: Waits };

// restore draws the last agents of this person kept in the tab, once, before anything is asked.
export function restore(person: string | undefined) {
  if (!person) return;
  if (me !== person) {
    me = person;
    if (state.agents) state = {};
  }
  if (state.agents) return;
  try {
    const k = JSON.parse(sessionStorage.getItem(KEPT) ?? "null") as Kept | null;
    if (k?.me !== person) return;
    state = { agents: k.agents, at: k.at, waits: k.waits };
  } catch {
    sessionStorage.removeItem(KEPT);
  }
}

function keep() {
  if (!me || !state.agents || !state.at) return;
  try {
    sessionStorage.setItem(KEPT, JSON.stringify({ me, at: state.at, agents: state.agents, waits: state.waits } satisfies Kept));
  } catch {
    // a full storage keeps nothing: the next reload waits for the core
  }
}

// The poll of the section, while it runs: refresh asks through it, ensure leaves the asking to it.
let poll: (() => void) | undefined;
export function setPolling(refresh: (() => void) | undefined) {
  poll = refresh;
}

let asking: Promise<void> | undefined;
async function ask() {
  const [a, w] = await Promise.allSettled([listAgents(), waitPages(1)]);
  if (a.status === "fulfilled") setAgents(a.value.agents);
  if (w.status === "fulfilled") setWaits(w.value);
}

// ensure asks for the agents and the first page of waits when nothing asks for them and what is kept is
// older than 10 s; calls while one is under way share it.
export function ensure(): Promise<void> {
  if (poll) return Promise.resolve();
  if (state.at && Date.now() - Date.parse(state.at) < 10_000) return Promise.resolve();
  asking ??= ask().finally(() => (asking = undefined));
  return asking;
}

// refresh asks now, after one's own action: the cube and the menu show the new state within a beat.
export function refresh() {
  if (poll) poll();
  else void ask();
}
