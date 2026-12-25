import { replaceParams } from "./url";

// Where things open, for every place that leads to them: the section of agents, the palette, the menu
// of a card. Light on purpose: it pulls in no section, so the palette reaches an agent or a run without
// loading the code of the agents or the journal.

// go replaces the state of the screen with next and keeps the draft open in the builder; a new entry of
// the history, so Back returns.
function go(next: Record<string, string | undefined>) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(next)) if (v) p.set(k, v);
  replaceParams((k) => k !== "kit" && k !== "draft" && k !== "thread", p, true);
}

export type { AgentTab } from "./palette/parse";
import type { AgentTab } from "./palette/parse";
import type { Part } from "./settings";

// openAgent opens the page of an agent, on a tab if one is named.
export function openAgent(name: string, tab?: AgentTab) {
  go({ view: "agents", agent: name, tab: tab === "overview" ? undefined : tab });
}

// openAgents opens the box, filtered by a state or a search if they are given.
export function openAgents(filter: { state?: string; q?: string } = {}) {
  go({ view: "agents", state: filter.state, q: filter.q });
}

// openJournal leads to the journal of the agent, of one scenario, of one run.
export function openJournal(agent: string, scenario?: string, run?: string) {
  go({ view: "journal", agent, scenario, run });
}

// openRun opens one run in the journal.
export function openRun(id: string) {
  go({ view: "journal", run: id });
}

// openObject opens an object in the chat; looking at it leaves no conversation behind.
export function openObject(id: string) {
  replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true);
}

// openThread opens a talk of the person with an agent.
export function openThread(id: string) {
  replaceParams((k) => k !== "kit", new URLSearchParams({ thread: id }), true);
}

// openTalk opens the place of a new talk with an agent.
export function openTalk(agent: string) {
  replaceParams((k) => k !== "kit", new URLSearchParams({ agent }), true);
}

// openWait leads to where a wait is answered: its object, the talk of the person, or the run in the journal.
export function openWait(w: { object?: { id: string } | null; conversation?: string; run_id?: string; system?: string }) {
  if (w.system && w.run_id && !w.conversation) openRun(w.run_id);
  else if (w.object) openObject(w.object.id);
  else if (w.conversation) openThread(w.conversation);
  else if (w.run_id) openRun(w.run_id);
}

// openDraft opens a draft of the person in the chat, as its list does.
export function openDraft(id: string) {
  replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true);
}

// openJournalWith opens the journal filtered: errors only, one agent, a period.
export function openJournalWith(f: { error?: boolean; agent?: string; period?: string }) {
  go({ view: "journal", error: f.error ? "true" : undefined, agent: f.agent, period: f.period });
}

// openSettings opens a part of the settings, on one system of the integrations if it is named.
export function openSettings(part: Part, system?: string) {
  go({ view: "settings", part, system });
}
