import { useEffect, useRef } from "react";
import { usePoll } from "../agents/poll";
import type { Nodes, ScenarioAccess, Topology } from "../agents/topo-data";
import type { AgentRow } from "../agents/types";
import { agentAccess, agentPage, topology } from "@/lib/api";

// The tree of a published agent for the panel: its topology, its access and the counters of its nodes, drawn whole.
// The topology is of the version. The access and the counters change under it, by a key or a run: what was read last
// stands at once and is asked for again.
export type Scheme = { topo: Topology; access: ScenarioAccess[]; nodes?: Nodes };

const read = new Map<string, Scheme>();

// beat changes when something was connected or the talk moved on: the tree does not wait for the next look then.
export function useScheme(row?: AgentRow, beat = ""): Scheme | "failed" | undefined {
  const key = row ? `${row.name}\u0000${row.digest ?? row.version}` : "";
  const { data, error, refresh } = usePoll(
    async () => {
      const [topo, access, page] = await Promise.all([read.get(key)?.topo ?? topology(row!.name), agentAccess(row!.name), agentPage(row!.name)]);
      const scheme: Scheme = { topo, access, nodes: page.nodes };
      read.set(key, scheme);
      return { key, scheme };
    },
    [key],
    { interval: 20_000, enabled: !!row },
  );
  const last = useRef(beat);
  useEffect(() => {
    if (last.current === beat) return;
    last.current = beat;
    refresh();
  }, [beat, refresh]);
  return (data?.key === key ? data.scheme : undefined) ?? read.get(key) ?? (error ? "failed" : undefined);
}
