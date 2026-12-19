import { openOnly } from "./store";
import { replaceParams } from "./url";

// Where things open, for every place that leads to them: the section of agents, the palette, the menu
// of a card. Light on purpose: it pulls in no section, so the palette reaches an agent or a run without
// loading the code of the agents or the journal.

// go replaces the state of the screen with next and keeps the draft open in the builder; a new entry of
// the history, so Back returns.
function go(next: Record<string, string | undefined>) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(next)) if (v) p.set(k, v);
  replaceParams((k) => k !== "kit" && k !== "draft", p, true);
}

export type { AgentTab } from "./palette/parse";
import type { AgentTab } from "./palette/parse";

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

// openObject opens an object in the builder's view without starting a conversation in it: whoever
// opens someone else's object to look does not leave a conversation behind.
export function openObject(id: string) {
  openOnly(id);
  replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true);
}

// openWait leads to where a wait is answered: its object, or the run in the journal when it has none.
export function openWait(w: { object?: { id: string } | null; run_id?: string }) {
  if (w.object) openObject(w.object.id);
  else if (w.run_id) openRun(w.run_id);
}

// openDraft opens a draft of the person in the builder, as its menu does.
export function openDraft(id: string) {
  replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true);
}

// openJournalWith opens the journal filtered: errors only, one agent, a period.
export function openJournalWith(f: { error?: boolean; agent?: string; period?: string }) {
  go({ view: "journal", error: f.error ? "true" : undefined, agent: f.agent, period: f.period });
}

// openAccounts opens the section of accounts (the platform's).
export function openAccounts() {
  go({ view: "accounts" });
}
