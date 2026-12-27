import { ArrowUpRight, Boxes, FileText, Hand, ScrollText, Wand2 } from "lucide-react";
import { Cube } from "../agents/Cube";
import type { AgentRow, WaitRow } from "../agents/types";
import { agentRow } from "./agents";
import type { PaletteRow } from "./Row";
import type { Messages as Dict } from "@/i18n";
import { openAgent, openAgents, openDraft, openObject, openRun, openWait } from "@/lib/nav";
import { match } from "@/lib/palette/match";
import type { Recent } from "@/lib/palette/recent";

// What the palette shows before anything is typed (spec 018, story 2) and the waits met by a query:
// the waits a person can answer (the first five on ⌘1…⌘5), the broken agents, the recent things.

const WAITS = 5;
const BROKEN = 5;

const tile = (icon: React.ReactNode) => (
  <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3">{icon}</span>
);

function waitRow(w: WaitRow, group: string, t: Dict, key?: number): PaletteRow {
  const who = w.agent.alias || w.agent.name;
  return {
    id: `wait:${w.id}`,
    group,
    title: w.label,
    subtitle: w.object ? `${w.object.title} · ${who}` : who,
    icon: (
      <span className="grid size-5 shrink-0 place-items-center">
        <Cube name={w.agent.name} color={w.agent.color} state="waiting" size={20} still />
      </span>
    ),
    keys: key ? ["⌘", String(key)] : undefined,
    primary: t.palette.decide,
    run: () => openWait(w),
    actions: [
      { id: "decide", title: t.palette.decide, icon: <Hand />, run: () => openWait(w) },
      { id: "agent", title: t.palette.agent, icon: <ArrowUpRight />, run: () => openAgent(w.agent.name) },
    ],
  };
}

// waitingRows are the first waits of the core's order (the oldest first), each on its ⌘ number
export const waitingRows = (waits: WaitRow[] | undefined, t: Dict) =>
  (waits ?? []).slice(0, WAITS).map((w, i) => waitRow(w, t.palette.groups.waiting, t, i + 1));

// waitRowsFor are the waits met by a query: by the agent, the label of the scenario, the object
export const waitRowsFor = (waits: WaitRow[] | undefined, query: string, t: Dict) =>
  query.trim()
    ? match(query, waits ?? [], (w) => [w.agent.alias ?? "", w.agent.name, w.label, w.object?.title ?? ""])
        .slice(0, WAITS)
        .map((w) => waitRow(w, t.palette.groups.waits, t))
    : [];

export function brokenRows(agents: AgentRow[] | undefined, platform: boolean, t: Dict): PaletteRow[] {
  const broken = (agents ?? []).filter((a) => a.state === "broken");
  const group = t.palette.groups.broken;
  const rows = broken.slice(0, BROKEN).map((a) => agentRow(a, platform, t, group));
  if (broken.length > BROKEN)
    rows.push({ id: "broken:all", group, title: t.palette.allBroken(broken.length), icon: <span className="size-5 shrink-0" />, run: () => openAgents({ state: "broken" }) });
  return rows;
}

// recentRows are the recent things; an agent no longer among the person's agents is not shown, a run or an
// object that is gone is forgotten when it is opened
export function recentRows(recent: Recent[], agents: AgentRow[] | undefined, platform: boolean, t: Dict): PaletteRow[] {
  const group = t.palette.groups.recent;
  return recent.flatMap((r): PaletteRow[] => {
    const id = `recent:${r.kind}:${r.id}`;
    if (r.kind === "agent") {
      const a = agents?.find((x) => x.name === r.id);
      if (agents && !a) return [];
      return a ? [{ ...agentRow(a, platform, t, group), id }] : [{ id, group, title: r.title, subtitle: r.subtitle, icon: tile(<Boxes />), run: () => openAgent(r.id) }];
    }
    if (r.kind === "run") return [{ id, group, title: r.title, subtitle: t.journal.status[r.subtitle as keyof typeof t.journal.status] ?? r.subtitle, icon: tile(<ScrollText />), run: () => openRun(r.id) }];
    if (r.kind === "draft") return [{ id, group, title: r.title, subtitle: t.palette.builderHint, icon: tile(<Wand2 />), run: () => openDraft(r.id) }];
    return [{ id, group, title: r.title, subtitle: r.subtitle, icon: tile(<FileText />), run: () => openObject(r.id) }];
  });
}
