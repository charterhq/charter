import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AgentPage } from "./AgentPage";
import { loadHighlight } from "./code";
import type { AgentActions } from "./AgentParts";
import type { Live } from "./Crew";
import { usePoll } from "./poll";
import type { Connection, FlowStats, ObjectRow, PackageFile, ScenarioAccess, Topology, VersionRow } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { agentAccess, agentFlow, agentObjects, agentPage, agentVersions, topology, versionFile, versionFiles, waits as listWaits } from "@/lib/api";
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
  // the highlighter of the Package tab, started with the page so the tab opens in color
  useEffect(() => void loadHighlight(), []);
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
  // the package of the current version and the versions, asked again with a new version; a file is
  // read when it is opened
  const version = page.data?.version ?? row.version;
  const [versions, setVersions] = useState<VersionRow[]>();
  const [files, setFiles] = useState<PackageFile[]>();
  // a file is read once per version: on opening it, on pointing at it in the tree, and the first file
  // together with the list, so the tab opens whole and a switch to a file shows it at once
  const asked = useRef(new Set<string>());
  const readFile = useCallback(
    (path: string) => {
      const key = `${version}\u0000${path}`;
      if (asked.current.has(key)) return;
      asked.current.add(key);
      void versionFile(name, version, path).then(
        (f) => setFiles((fs) => fs?.map((x) => (x.path === path ? { ...x, content: f.content ?? null, truncated: f.truncated } : x))),
        () => setFiles((fs) => fs?.map((x) => (x.path === path ? { ...x, content: null } : x))),
      );
    },
    [name, version],
  );
  useEffect(() => {
    let live = true;
    asked.current.clear();
    void agentVersions(name).then((v) => live && setVersions(v.versions), () => live && setVersions([]));
    void versionFiles(name, version).then(
      (f) => {
        if (!live) return;
        setFiles(f);
        const first = f.find((x) => x.path === "agent.yml") ?? f[0];
        if (first) readFile(first.path);
      },
      () => live && setFiles([]),
    );
    return () => {
      live = false;
    };
  }, [name, version, digest, readFile]);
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
      files={files}
      versions={versions}
      onReadFile={readFile}
      objects={objects}
      stage={stage}
      onStage={setStage}
      onObject={(id) => replaceParams((k) => k !== "kit", new URLSearchParams({ draft: id }), true)}
      onDecide={onDecide}
      onBack={onBack}
    />
  );
}
