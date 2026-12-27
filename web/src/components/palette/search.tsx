import { Boxes, Copy, FileText, History, ScrollText } from "lucide-react";
import { useEffect, useState } from "react";
import type { AgentRow } from "../agents/types";
import type { PaletteRow } from "./Row";
import { formatTime, type Messages as Dict } from "@/i18n";
import { search, type Found, type FoundObject, type FoundRun } from "@/lib/api";
import { openAgent, openObject, openRun } from "@/lib/nav";
import { draft } from "@/lib/store";

// The search of the core in the palette (spec 018, US6 and US7): objects and runs, each kind its own
// question, 150 ms after the last key, the older question dropped. Until the answer the lines of the
// previous query stay, so the list changes in one frame. A failed search (503 and the like) gives no
// lines: the group is not shown.

const PAUSE = 150;

export type Answer<K extends keyof Found> = { q: string; items: Found[K]; failed?: boolean };

export function useCoreSearch<K extends keyof Found>(kind: K, query: string, enabled: boolean): Answer<K> | undefined {
  const q = query.trim();
  const [answer, setAnswer] = useState<Answer<K>>();
  // a palette opened again does not show the answers of its last query
  useEffect(() => {
    if (!enabled) setAnswer(undefined);
  }, [enabled]);
  useEffect(() => {
    if (!enabled || q.length < 2) return;
    const stop = new AbortController();
    const timer = setTimeout(() => {
      search(kind, q, stop.signal).then(
        (items) => !stop.signal.aborted && setAnswer({ q, items }),
        () => !stop.signal.aborted && setAnswer({ q, items: [] as unknown as Found[K], failed: true }),
      );
    }, PAUSE);
    return () => {
      clearTimeout(timer);
      stop.abort();
    };
  }, [kind, q, enabled]);
  if (!enabled || q.length < 2) return undefined;
  return answer;
}

const tile = (icon: React.ReactNode) => (
  <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3">{icon}</span>
);

const copy = (id: string) => void navigator.clipboard?.writeText(id).catch(() => undefined);

const namer = (agents: AgentRow[] | undefined) => (n: string) => {
  const a = agents?.find((x) => x.name === n);
  return a ? a.alias || a.name : n;
};

// objectRows: the objects found, drafts of the builder left out (they are in "Go to"); onRuns opens the
// page of the runs of an object
export function objectRows(objects: FoundObject[], agents: AgentRow[] | undefined, t: Dict, onRuns: (row: PaletteRow, key: string) => void, group?: string): PaletteRow[] {
  const pt = t.palette;
  const nameOf = namer(agents);
  return objects.map((o) => {
    const row: PaletteRow = {
      id: `found-object:${o.id}`,
      group: group ?? pt.groups.objects,
      title: group === "" ? `${pt.object} · ${o.title || o.key}` : o.title || o.key,
      subtitle: [nameOf(o.agent), o.stage, o.archived ? pt.archived : ""].filter(Boolean).join(" · "),
      meta: formatTime(o.updated_at),
      icon: tile(<FileText />),
      primary: t.agentsView.open,
      run: () => openObject(o.id),
    };
    row.actions = [
      { id: "open", title: t.agentsView.open, icon: <FileText />, run: () => openObject(o.id) },
      { id: "agent", title: pt.agent, icon: <Boxes />, run: () => openAgent(o.agent) },
      { id: "runs", title: pt.runsOf, icon: <History />, stay: true, run: () => onRuns(row, o.key) },
      { id: "copy", title: pt.copyId, icon: <Copy />, run: () => copy(o.id) },
    ];
    return row;
  });
}

export const notBuilder = (objects: FoundObject[]) => objects.filter((o) => o.agent !== draft.get().builder?.agent);

// runRows: the runs found, what matched beside the status
export function runRows(runs: FoundRun[], agents: AgentRow[] | undefined, t: Dict, group?: string): PaletteRow[] {
  const pt = t.palette;
  const nameOf = namer(agents);
  return runs.map((r) => {
    const why = r.match === "error" ? r.error : r.match === "object_key" ? r.object_key : r.match === "id" ? "" : pt.matched[r.match];
    return {
      id: `found-run:${r.id}`,
      group: group ?? pt.groups.runs,
      title: `${group === "" ? `${pt.run} · ` : ""}${nameOf(r.agent)} · ${r.scenario}`,
      subtitle: [t.journal.status[(r.status || "running") as keyof typeof t.journal.status] ?? r.status, why].filter(Boolean).join(" · "),
      meta: formatTime(r.received_at),
      icon: tile(<ScrollText />),
      primary: pt.openRun,
      run: () => openRun(r.id),
      actions: [
        { id: "open", title: pt.openRun, icon: <ScrollText />, run: () => openRun(r.id) },
        { id: "agent", title: pt.agent, icon: <Boxes />, run: () => openAgent(r.agent) },
        { id: "copy", title: pt.copyId, icon: <Copy />, run: () => copy(r.id) },
      ],
    };
  });
}
