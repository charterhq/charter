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
//
// What a page was last shown with stays in the module per agent (UI rule: a screen appears whole): coming
// back to an agent draws it at once and asks again quietly; pointing at an agent in the box asks for its
// first screen ahead (prefetchAgent). A first visit shows one loading state per tab until the answers that
// tab needs are all in, never an empty state before the core said so.

type Snap = {
  page?: Awaited<ReturnType<typeof agentPage>>;
  waits?: WaitRow[];
  topo?: { digest: string; doc: Topology };
  access?: { digest: string; list: ScenarioAccess[] };
  flow?: { digest: string; stats: FlowStats };
  objects: Record<string, ObjectRow[]>;
  versions?: VersionRow[];
};
const snaps = new Map<string, Snap>();
const snapOf = (name: string) => {
  let s = snaps.get(name);
  if (!s) snaps.set(name, (s = { objects: {} }));
  return s;
};

// prefetchAgent asks for the first screen of an agent (its tree and its access) when the box is pointed at
const asking = new Set<string>();
export function prefetchAgent(name: string, digest: string) {
  const s = snapOf(name);
  const key = `${name}\u0000${digest}`;
  if (asking.has(key) || (s.topo?.digest === digest && s.access?.digest === digest)) return;
  asking.add(key);
  void loadHighlight();
  void Promise.all([
    s.topo?.digest === digest ? undefined : topology(name).then((doc) => (s.topo = { digest, doc })),
    s.access?.digest === digest ? undefined : agentAccess(name).then((list) => (s.access = { digest, list })),
    s.page ? undefined : agentPage(name).then((p) => (s.page = p)),
  ]).finally(() => asking.delete(key));
}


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
  const snap = snapOf(name);
  // the highlighter of the Package tab, started with the page so the tab opens in color
  useEffect(() => void loadHighlight(), []);
  const page = usePoll(() => agentPage(name), [name]);
  const waitPoll = usePoll(() => listWaits(name), [name]);
  const pageData = page.data ?? snap.page;
  const waitRows = waitPoll.data?.waits ?? snap.waits;
  useEffect(() => {
    if (page.data) snap.page = page.data;
    if (waitPoll.data) snap.waits = waitPoll.data.waits;
  }, [snap, page.data, waitPoll.data]);
  const digest = pageData?.digest ?? row.digest ?? "";

  // the tree and the access of the version: kept while the next digest is asked
  const [topoAt, setTopoAt] = useState(snap.topo);
  const [accessAt, setAccessAt] = useState(snap.access);
  useEffect(() => {
    let live = true;
    if (topoAt?.digest !== digest)
      void topology(name).then((doc) => live && setTopoAt((snap.topo = { digest, doc })), () => {});
    if (accessAt?.digest !== digest)
      void agentAccess(name).then(
        (list) => live && setAccessAt((snap.access = { digest, list })),
        () => live && setAccessAt((snap.access = { digest, list: [] })),
      );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name, digest]);
  const topo = topoAt?.doc;
  const access = accessAt?.list;

  // the life of the object over the three periods, asked once per version: the funnel switches between
  // them at once; the list of objects asked again when a stage is chosen (?stage=), each stage's list kept,
  // and a stage not asked yet filtered out of the whole list until its answer
  const [flowAt, setFlowAt] = useState(snap.flow);
  const [stage, setStage] = useState<string>();
  const [lists, setLists] = useState(snap.objects);
  const hasObject = !!topo?.object;
  useEffect(() => {
    if (!hasObject || flowAt?.digest === digest) return;
    let live = true;
    void Promise.all((["24h", "7d", "30d"] as const).map((p) => agentFlow(name, p))).then(
      ([day, week, month]) => live && setFlowAt((snap.flow = { digest, stats: { ...week, period: "7d", periods: { "24h": day, "7d": week, "30d": month } } })),
      () => {},
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name, digest, hasObject]);
  useEffect(() => {
    if (!hasObject) return;
    let live = true;
    const key = stage ?? "";
    void agentObjects(name, stage).then(
      (o) => live && setLists((ls) => (snap.objects = { ...ls, [key]: o })),
      () => {},
    );
    return () => {
      live = false;
    };
  }, [snap, name, stage, hasObject]);
  const objects = lists[stage ?? ""] ?? lists[""];

  // the package of the current version and the versions, asked again with a new version; a file is
  // read once per version: on opening it, on pointing at it in the tree, and the first file together
  // with the list, so the tab opens whole and a switch to a file shows it at once
  const version = pageData?.version ?? row.version;
  const [versions, setVersions] = useState(snap.versions);
  const [files, setFiles] = useState<PackageFile[]>();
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
    void agentVersions(name).then(
      (v) => live && setVersions((snap.versions = v.versions)),
      () => live && setVersions([]),
    );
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
  }, [snap, name, version, digest, readFile]);
  const nodes = pageData?.nodes;
  const live = useMemo<Live | undefined>(() => {
    if (!nodes) return undefined;
    const scenarios: Live["scenarios"] = {};
    for (const s of nodes.scenarios)
      if (s.live) scenarios[s.scenario] = { run_id: s.live.run_id, doing: s.live.doing, step: s.live.step, elapsed: s.live.elapsed_s, cost: s.live.cost, call: s.live.call };
    return { scenarios };
  }, [nodes]);
  const agent = pageData ?? row;

  return (
    <AgentPage
      key={name}
      agent={agent}
      topo={topo}
      nodes={nodes}
      // the counters fail on their own: the tree is not held back by a page that does not answer
      nodesSettled={!!nodes || !!page.error}
      access={access}
      live={live}
      waits={waitRows ?? []}
      platform={platform}
      connections={connections}
      accounts={accounts}
      actions={{ ...actions, stopRun: (run, reason) => cancelRun(run, reason).then(() => page.refresh()) }}
      onJournal={(scenario, run) => openJournal(name, scenario, run)}
      flow={flowAt?.stats}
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
