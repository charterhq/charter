import { useEffect, useState } from "react";
import type { Nodes, ScenarioAccess, Topology } from "../agents/topo-data";
import type { AgentRow } from "../agents/types";
import { agentAccess, agentPage, topology } from "@/lib/api";

// The tree of a published agent for the panel: its topology, its access and the counters of its nodes, read
// once for a version and drawn whole.
export type Scheme = { topo: Topology; access: ScenarioAccess[]; nodes?: Nodes };

const read = new Map<string, Scheme>();

export function useScheme(row?: AgentRow): Scheme | "failed" | undefined {
  const key = row ? `${row.name}\u0000${row.digest ?? row.version}` : "";
  const [got, setGot] = useState<{ key: string; scheme: Scheme | "failed" }>();
  useEffect(() => {
    if (!row || read.has(key)) return;
    let live = true;
    Promise.all([topology(row.name), agentAccess(row.name), agentPage(row.name)]).then(
      ([topo, access, page]) => {
        const scheme = { topo, access, nodes: page.nodes };
        read.set(key, scheme);
        if (live) setGot({ key, scheme });
      },
      () => live && setGot({ key, scheme: "failed" }),
    );
    return () => {
      live = false;
    };
  }, [key]); // eslint-disable-line react-hooks/exhaustive-deps
  return read.get(key) ?? (got?.key === key ? got.scheme : undefined);
}
