import { useEffect, useMemo, useState } from "react";
import { AgentPage } from "./AgentPage";
import type { AgentActions } from "./AgentParts";
import type { Live } from "./Crew";
import { usePoll } from "./poll";
import type { Connection, FlowStats, ObjectRow, ScenarioAccess, Topology } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { agentAccess, agentFlow, agentObjects, agentPage, topology, waits as listWaits } from "@/lib/api";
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
  // the life of the object over the three periods, asked once per version: the funnel switches between
  // them at once; the list of objects asked again when a stage is chosen (?stage=)
  const [flow, setFlow] = useState<FlowStats>();
  const [stage, setStage] = useState<string>();
  const [objects, setObjects] = useState<ObjectRow[]>([]);
  const hasObject = !!topo?.object;
  useEffect(() => {
    if (!hasObject) return;
    let live = true;
    void Promise.all((["24h", "7d", "30d"] as const).map((p) => agentFlow(name, p))).then(
      ([day, week, month]) => live && setFlow({ ...week, period: "7d", periods: { "24h": day, "7d": week, "30d": month } }),
      () => {},
    );
    return () => {
      live = false;
    };
  }, [name, digest, hasObject]);
  useEffect(() => {
    if (!hasObject) return;
    let live = true;
    void agentObjects(name, stage).then((o) => live && setObjects(o), () => {});
    return () => {
      live = false;
    };
  }, [name, stage, hasObject]);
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
      flow={flow}
      objects={objects}
      stage={stage}
      onStage={setStage}
      onObject={(id) => replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true)}
      onDecide={onDecide}
      onBack={onBack}
    />
  );
}
