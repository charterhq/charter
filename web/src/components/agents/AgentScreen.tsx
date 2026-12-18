import { useEffect, useMemo, useState } from "react";
import { AgentPage } from "./AgentPage";
import type { AgentActions } from "./AgentParts";
import type { Live } from "./Crew";
import { usePoll } from "./poll";
import type { Connection, ScenarioAccess, Topology } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { agentAccess, agentPage, topology, waits as listWaits } from "@/lib/api";
import { cancelRun } from "@/lib/journal";
import { replaceParams } from "@/lib/url";

// The page of one agent on the API (spec 012, story 3): the agent with the counters of its nodes asked
// every beat, its topology asked again when the digest changes, its waits, and the access of its
// scenarios for the systems of the tree. The live line of each scenario comes from the journal; the
// tree lights an event out of the difference of two answers.

// openJournal leads to the journal of the agent, of one scenario, of one run.
export function openJournal(agent: string, scenario?: string, run?: string) {
  const next = new URLSearchParams({ view: "journal", agent });
  if (scenario) next.set("scenario", scenario);
  if (run) next.set("run", run);
  replaceParams((k) => k !== "kit", next, true);
}

export function AgentScreen({
  row,
  platform,
  connections,
  accounts,
  actions,
  onDecide,
  onBack,
}: {
  row: AgentRow;
  platform: boolean;
  connections: Connection[];
  accounts: { id: string; username: string; name: string }[];
  actions?: AgentActions;
  onDecide: (w: WaitRow) => void;
  onBack: () => void;
}) {
  const name = row.name;
  const page = usePoll(() => agentPage(name), [name]);
  const waitPoll = usePoll(() => listWaits(name), [name]);
  const digest = page.data?.digest ?? row.digest;
  const [topo, setTopo] = useState<Topology>();
  const [access, setAccess] = useState<ScenarioAccess[]>([]);
  useEffect(() => {
    let live = true;
    void topology(name).then((t) => live && setTopo(t), () => {});
    void agentAccess(name).then((a) => live && setAccess(a), () => live && setAccess([]));
    return () => {
      live = false;
    };
  }, [name, digest]);
  const nodes = page.data?.nodes;
  const live = useMemo<Live | undefined>(() => {
    if (!nodes) return undefined;
    const scenarios: Live["scenarios"] = {};
    for (const s of nodes.scenarios)
      if (s.live) scenarios[s.scenario] = { run_id: s.live.run_id, doing: s.live.doing, step: s.live.step, elapsed: s.live.elapsed_s, cost: s.live.cost, call: s.live.call };
    return { scenarios };
  }, [nodes]);
  const agent = page.data ?? row;

  return (
    <AgentPage
      key={name}
      agent={agent}
      topo={topo}
      nodes={nodes}
      access={access}
      live={live}
      waits={waitPoll.data?.waits ?? []}
      platform={platform}
      connections={connections}
      accounts={accounts}
      actions={{ ...actions, stopRun: (run, reason) => cancelRun(run, reason).then(() => page.refresh()) }}
      onJournal={(scenario, run) => openJournal(name, scenario, run)}
      onDecide={onDecide}
      onBack={onBack}
    />
  );
}
