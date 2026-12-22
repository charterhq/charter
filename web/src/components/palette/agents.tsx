import { ArrowUpRight, Boxes, FileCode2, History, LayoutGrid, Palette as PaletteIcon, Pause, Play, ScrollText, Settings2, Square, UserRoundCog } from "lucide-react";
import { Cube } from "../agents/Cube";
import { STATE_DOT, holdOf, agentSwitch, type AgentRow } from "../agents/types";
import type { PaletteAction, PaletteRow } from "./Row";
import type { Messages as Dict } from "@/i18n";
import { openAgentDialog } from "@/lib/agent-dialog";
import { openAgent, openAgents, openJournal } from "@/lib/nav";
import { agentFields } from "@/lib/palette/agents";
import { match } from "@/lib/palette/match";
import { splitTab, type AgentTab } from "@/lib/palette/parse";

// The group "Agents" of the palette (spec 018, story 1): the agents met by the query, the best 8, and a
// line to the box with all of them past 8. A query ending in a tab ("ticket-triage версии") puts the page
// of the best agent on that tab first. Every agent has the actions of its page behind → / ⌘K.

const LIMIT = 8;
const TAB_ICON: Record<AgentTab, typeof LayoutGrid> = { overview: LayoutGrid, objects: Boxes, package: FileCode2, versions: History, settings: Settings2 };

function cube(a: AgentRow) {
  return (
    <span className="grid size-5 shrink-0 place-items-center">
      <Cube name={a.name} color={a.color} state={a.state} size={20} still />
    </span>
  );
}

// agentActions are the actions of an agent's page, as its card's menu has them: what a switch allows, the
// transfer for the platform only.
export function agentActions(a: AgentRow, platform: boolean, t: Dict): PaletteAction[] {
  const p = t.agentPage;
  const hold = holdOf(agentSwitch(a));
  const tab = (id: AgentTab) => {
    const Icon = TAB_ICON[id];
    return { id: `tab:${id}`, title: p.tabs[id], keywords: [id], icon: <Icon />, run: () => openAgent(a.name, id) } satisfies PaletteAction;
  };
  const list: PaletteAction[] = [
    { id: "open", title: t.agentsView.open, icon: <ArrowUpRight />, run: () => openAgent(a.name) },
    tab("overview"),
    tab("objects"),
    tab("package"),
    tab("versions"),
    tab("settings"),
    { id: "journal", title: p.openJournal, icon: <ScrollText />, run: () => openJournal(a.name) },
    hold === "on"
      ? { id: "pause", title: p.pause, icon: <Pause />, run: () => openAgentDialog(a.name, "pause") }
      : { id: "start", title: p.start, icon: <Play />, run: () => openAgentDialog(a.name, "start") },
    ...(hold !== "off" ? [{ id: "stop", title: p.stop, icon: <Square />, run: () => openAgentDialog(a.name, "stop") }] : []),
    { id: "settings", title: p.aliasColor, icon: <PaletteIcon />, run: () => openAgentDialog(a.name, "settings") },
    ...(platform ? [{ id: "transfer", title: p.transfer, icon: <UserRoundCog />, run: () => openAgentDialog(a.name, "transfer") }] : []),
  ];
  // the English word of an action finds it in any language of the interface ("stop", "pause")
  return list.map((x) => ({ ...x, keywords: [...(x.keywords ?? []), x.id] }));
}

export function agentRow(a: AgentRow, platform: boolean, t: Dict, group: string): PaletteRow {
  return {
    id: `agent:${a.name}`,
    group,
    title: a.alias || a.name,
    subtitle: a.alias ? a.name : a.description,
    icon: cube(a),
    meta: (
      <span className="flex items-center gap-1.5">
        <span className={`size-1.5 rounded-full ${STATE_DOT[a.state]}`} />
        {t.agentsView.states[a.state]}
      </span>
    ),
    primary: t.agentsView.open,
    run: () => openAgent(a.name),
    actions: agentActions(a, platform, t),
  };
}

export function agentRows(agents: AgentRow[] | undefined, query: string, platform: boolean, t: Dict): PaletteRow[] {
  if (!agents?.length || !query.trim()) return [];
  const group = t.palette.groups.agents;
  const { rest, tab } = splitTab(query);
  const met = match(tab ? rest : query, agents, agentFields);
  const rows: PaletteRow[] = [];
  if (tab && met[0]) {
    const a = met[0];
    const Icon = TAB_ICON[tab];
    rows.push({
      id: `agent-tab:${a.name}:${tab}`,
      group,
      title: `${a.alias || a.name} · ${t.agentPage.tabs[tab]}`,
      icon: (
        <span className="grid size-5 shrink-0 place-items-center text-muted-foreground [&_svg]:size-3.5">
          <Icon />
        </span>
      ),
      primary: t.agentsView.open,
      run: () => openAgent(a.name, tab),
    });
  }
  rows.push(...met.slice(0, LIMIT).map((a) => agentRow(a, platform, t, group)));
  if (met.length > LIMIT)
    rows.push({ id: "agents:all", group, title: t.palette.allIn(met.length), icon: <span className="size-5 shrink-0" />, run: () => openAgents({ q: tab ? rest : query }) });
  return rows;
}
