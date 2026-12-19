import { Filter, ScrollText, SearchX } from "lucide-react";
import type { AgentRow } from "../agents/types";
import { agentRow } from "./agents";
import type { PaletteRow } from "./Row";
import { type Messages as Dict } from "@/i18n";
import { openAgents, openJournalWith } from "@/lib/nav";
import type { Hint } from "@/lib/palette/parse";

// The lines a query asks for besides a search (spec 018, stories 3 and 4): a state of agents with the
// agents in it, the journal with a filter; a pasted id is found by the search of the core (search.tsx),
// and "not found" is notFoundRow.

const LIMIT = 8;
const tile = (icon: React.ReactNode) => (
  <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3">{icon}</span>
);

// hintRows: the line of a hint first (no heading), then for a state the agents in it
export function hintRows(hints: Hint[], agents: AgentRow[] | undefined, platform: boolean, t: Dict): PaletteRow[] {
  const pt = t.palette;
  const rows: PaletteRow[] = [];
  for (const h of hints) {
    if (h.kind === "state") {
      const label = t.agentsView.states[h.state];
      const inState = (agents ?? []).filter((a) => a.state === h.state);
      rows.push({
        id: `hint:state:${h.state}`,
        group: "",
        title: `${pt.hintAgents}: ${label}`,
        meta: String(inState.length),
        icon: tile(<Filter />),
        run: () => openAgents({ state: h.state }),
      });
      rows.push(...inState.slice(0, LIMIT).map((a) => ({ ...agentRow(a, platform, t, pt.groups.agents), id: `state-agent:${a.name}` })));
      if (inState.length > LIMIT) rows.push({ id: "state:all", group: pt.groups.agents, title: pt.allIn(inState.length), icon: <span className="size-5 shrink-0" />, run: () => openAgents({ state: h.state }) });
    }
    if (h.kind === "journal") {
      const agent = h.agent && agents?.find((a) => a.name === h.agent);
      const parts = [h.error ? pt.errors : pt.allRuns, agent ? agent.alias || agent.name : h.agent, h.period && pt.periods[h.period]].filter(Boolean);
      rows.push({
        id: `hint:journal:${h.error}:${h.agent ?? ""}:${h.period ?? ""}`,
        group: "",
        title: `${pt.hintJournal}: ${parts.join(" · ")}`,
        icon: tile(<ScrollText />),
        run: () => openJournalWith({ error: h.error, agent: h.agent, period: h.period }),
      });
    }
  }
  return rows;
}

// notFoundRow: a pasted id neither a run nor an object the person sees – the same for what is not there
export const notFoundRow = (id: string, t: Dict): PaletteRow => ({
  id: `missing:${id}`,
  group: "",
  title: t.palette.notFound,
  subtitle: id,
  icon: tile(<SearchX />),
  stay: true,
  run: () => {},
});
