import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AgentPage, type Failed, type Tab } from "./AgentPage";

const TABS: Tab[] = ["overview", "objects", "settings", "package", "versions"];
import { loadHighlight } from "./code";
import type { AgentActions } from "./AgentParts";
import type { Live } from "./Crew";
import { usePoll } from "./poll";
import type { Connection, FlowPeriod, FlowStats, ObjectRow, PackageFile, ScenarioAccess, Topology, VersionRow } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import {
  agentAccess,
  agentFlow,
  agentIntegrations,
  agentWebhooks,
  openAgentDraft,
  agentObjects,
  agentPage,
  agentVersions,
  ApiError,
  checkAccess,
  consentAccess,
  deleteAccess,
  patchAgent,
  putAccess,
  topology,
  versionFile,
  versionFiles,
  waits as listWaits,
  agentSettings,
  confirmPlace,
  lookPlace,
  previewSettings,
  saveSettings,
  sendPlaceCode,
  type AgentSettings,
  type IntegrationItem,
  type SystemItem,
} from "@/lib/api";
import type { IntegrationActions } from "./Integrations";
import { systemActionsOf, systemsOf } from "./Systems";
import type { SettingsActions } from "./Modes";
import { webhookActionsOf } from "./Webhooks";
import { refresh as refreshAgents } from "@/lib/agents-store";
import { cancelRun } from "@/lib/journal";
import { openDraft, openJournal, openObject } from "@/lib/nav";
import { remember } from "@/lib/palette/recent";
import { useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";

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
  integrations?: IntegrationItem[];
  systems?: SystemItem[];
  settings?: AgentSettings;
  webhooks?: Awaited<ReturnType<typeof agentWebhooks>>;
  noHooks?: boolean;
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


export function AgentScreen({
  row,
  platform,
  transfer,
  connections,
  accounts,
  actions,
  onDecide,
  onBack,
}: {
  row: AgentRow;
  platform: boolean;
  transfer: boolean;
  connections: Connection[];
  accounts: { id: string; username: string; name: string }[];
  actions?: AgentActions;
  onDecide: (w: WaitRow) => void;
  onBack: () => void;
}) {
  const name = row.name;
  const snap = snapOf(name);
  // the agent goes to the recent things of the palette, under the name people see
  const me = useDraft().me;
  useEffect(() => remember(me, { kind: "agent", id: name, title: row.alias || name, subtitle: row.alias ? name : undefined }), [me, name, row.alias]);
  // the open tab is in the address (?tab=), so the palette leads to one and Back returns to the last
  const tabParam = useSearch().get("tab");
  // links made before the tab was named so keep working
  const tab = (tabParam === "access" ? "settings" : TABS.includes(tabParam as Tab) ? tabParam : "overview") as Tab;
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
  // what the core did not answer, per tab; "try again" clears it and asks every one of them again
  const [failed, setFailed] = useState<Failed>({});
  const [retry, setRetry] = useState(0);
  const fail = (k: keyof Failed, on: boolean) => setFailed((f) => (!!f[k] === on ? f : { ...f, [k]: on }));

  // the tree and the access of the version: kept while the next digest is asked
  const [topoAt, setTopoAt] = useState(snap.topo);
  const [accessAt, setAccessAt] = useState(snap.access);
  useEffect(() => {
    let live = true;
    if (topoAt?.digest !== digest)
      void topology(name).then(
        (doc) => {
          if (!live) return;
          setTopoAt((snap.topo = { digest, doc }));
          fail("topo", false);
        },
        () => live && fail("topo", true),
      );
    // an access that did not come is not an empty one: the tree would show every system as reachable
    if (accessAt?.digest !== digest)
      void agentAccess(name).then(
        (list) => {
          if (!live) return;
          setAccessAt((snap.access = { digest, list }));
          fail("access", false);
        },
        () => live && fail("access", true),
      );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name, digest, retry]);
  const topo = topoAt?.doc;
  const access = accessAt?.list;

  // the systems of the version with the accesses of the owner: asked with the access, and again after the
  // owner connects, agrees or disconnects (the state changes without a new version)
  const [integrations, setIntegrations] = useState<IntegrationItem[] | undefined>(snap.integrations);
  const [integrationsAt, setIntegrationsAt] = useState(0);
  useEffect(() => {
    let live = true;
    void agentIntegrations(name).then(
      (list) => live && setIntegrations((snap.integrations = list)),
      () => live && setIntegrations((snap.integrations = [])), // an older core or accesses off: no section
    );
    return () => {
      live = false;
    };
  }, [name, digest, retry, integrationsAt]);
  // the systems of the installation it works in with the key of its owner: the same way
  const [systems, setSystems] = useState<SystemItem[] | undefined>(snap.systems);
  const [systemsAt, setSystemsAt] = useState(0);
  useEffect(() => {
    let live = true;
    void systemsOf({ agent: name }).then(
      (list) => {
        if (!live) return;
        setSystems((snap.systems = list));
        fail("systems", false);
      },
      (e) => {
        if (!live) return;
        setSystems((snap.systems = []));
        fail("systems", !(e instanceof ApiError && e.status < 500)); // a refusal is an older core or no systems here
      },
    );
    return () => {
      live = false;
    };
  }, [name, digest, retry, systemsAt]);
  // a system connected or taken back changes what the scenarios see without a new version
  useEffect(() => {
    if (!systemsAt) return;
    let live = true;
    void agentAccess(name).then(
      (list) => live && setAccessAt((snap.access = { digest, list })),
      () => {}, // what is shown stays; the next look asks again
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [systemsAt]);
  const systemActions = useMemo(() => systemActionsOf({ agent: name }, () => setSystemsAt((n) => n + 1)), [name]);
  const integrationActions: IntegrationActions = useMemo(() => {
    const again = <T,>(p: Promise<T>) => p.finally(() => setIntegrationsAt((n) => n + 1));
    return {
      connect: (i, url, fields, d) => again(putAccess(name, i, { url, fields, ops_digest: d })),
      agree: (i, d) => again(consentAccess(name, i, d)),
      disconnect: (i) => again(deleteAccess(name, i)),
      recheck: (i) => again(checkAccess(name, i)),
    };
  }, [name]);

  // how the connections run: read once with the page, so the tab opens whole, then looked at while it is open
  // and asked again after a change here
  const set = usePoll(() => agentSettings(name), [name, digest, retry], { enabled: tab === "settings" || !snap.settings });
  const settings = set.data ?? snap.settings;
  useEffect(() => {
    if (set.data) snap.settings = set.data;
    fail("settings", !!set.error && !snap.settings);
  }, [snap, set.data, set.error]);
  const refreshSettings = set.refresh;
  const refreshPage = page.refresh;
  const settingsActions: SettingsActions = useMemo(
    () => ({
      preview: (base, changes) => previewSettings(name, base, changes),
      save: (base, changes, d) =>
        saveSettings(name, base, changes, d).finally(() => {
          refreshSettings();
          refreshPage();
          refreshAgents();
        }),
      find: (ch) => lookPlace(name, ch),
      sendCode: (ch) => sendPlaceCode(name, ch),
      confirm: (ch, code) => confirmPlace(name, ch, code),
      see: async (to) => {
        await patchAgent(name, { visible_to: to });
        refreshSettings();
      },
    }),
    [name, refreshSettings, refreshPage],
  );

  // the webhooks are looked at while their tab is open: an event shows without a reload
  const hooks = usePoll(() => agentWebhooks({ agent: name }), [name, digest, retry], { enabled: tab === "settings" || (!snap.webhooks && !snap.noHooks) });
  const webhooks = hooks.data ?? snap.webhooks;
  useEffect(() => {
    if (hooks.data) snap.webhooks = hooks.data;
    // an older core: the page does not ask on and on for what is not there
    snap.noHooks = !!hooks.error && !snap.webhooks;
  }, [snap, hooks.data, hooks.error]);
  const refreshHooks = hooks.refresh;
  const webhookActions = useMemo(() => webhookActionsOf({ agent: name }, refreshHooks), [name, refreshHooks]);

  // the life of the object, asked when the tab of objects is pointed at or opened (wanted), once per
  // version: the week first, another period when the funnel asks it; the list of objects asked again
  // when a stage is chosen (?stage=), each stage's list kept, and a stage not asked yet filtered out of
  // the whole list until its answer
  const [flowAt, setFlowAt] = useState(snap.flow);
  const [stage, setStage] = useState<string>();
  const [lists, setLists] = useState(snap.objects);
  const [wanted, setWanted] = useState(!!snap.flow);
  const want = useCallback(() => setWanted(true), []);
  const hasObject = !!topo?.object && (wanted || tab === "objects");
  useEffect(() => {
    if (!hasObject || flowAt?.digest === digest) return;
    let live = true;
    void agentFlow(name, "7d").then(
      (week) => {
        if (!live) return;
        setFlowAt((snap.flow = { digest, stats: { ...week, period: "7d", periods: { "7d": week } } }));
        fail("flow", false);
      },
      () => live && fail("flow", true),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name, digest, hasObject, retry]);
  const periodsAsked = useRef(new Set<string>());
  const askPeriod = useCallback(
    (p: FlowPeriod) => {
      const key = `${digest}\u0000${p}`;
      if (periodsAsked.current.has(key)) return;
      periodsAsked.current.add(key);
      void agentFlow(name, p).then(
        (data) =>
          setFlowAt((at) => (at?.digest === digest ? (snap.flow = { digest, stats: { ...at.stats, periods: { ...at.stats.periods, [p]: data } } }) : at)),
        // not come: the funnel stays on the period it shows, pointing again asks again
        () => periodsAsked.current.delete(key),
      );
    },
    [snap, name, digest],
  );
  useEffect(() => {
    if (!hasObject) return;
    let live = true;
    const key = stage ?? "";
    void agentObjects(name, stage).then(
      (o) => {
        if (!live) return;
        setLists((ls) => (snap.objects = { ...ls, [key]: o }));
        fail("objects", false);
      },
      () => live && fail("objects", true),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [snap, name, stage, hasObject, retry]);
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
      (v) => {
        if (!live) return;
        setVersions((snap.versions = v.versions));
        fail("versions", false);
      },
      // no versions is not what the core said: the tab says it did not load
      () => live && fail("versions", true),
    );
    void versionFiles(name, version).then(
      (f) => {
        if (!live) return;
        setFiles(f);
        fail("files", false);
        const first = f.find((x) => x.path === "agent.yml") ?? f[0];
        if (first) readFile(first.path);
      },
      // an empty list would read "published before the core kept files"
      () => live && fail("files", true),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [snap, name, version, digest, readFile, retry]);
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
      integrations={integrations}
      integrationActions={integrationActions}
      systems={systems}
      systemActions={systemActions}
      settings={settings}
      settingsActions={settingsActions}
      own={agent.owner.name === me}
      webhooks={webhooks}
      webhooksFailed={!!hooks.error}
      webhookActions={webhookActions}
      live={live}
      waits={waitRows ?? []}
      platform={platform}
      transfer={transfer}
      connections={connections}
      accounts={accounts}
      actions={{ ...actions, stopRun: (run, reason) => cancelRun(run, reason).then(() => page.refresh()) }}
      onJournal={(scenario, run) => openJournal(name, scenario, run)}
      flow={flowAt?.stats}
      onPeriod={askPeriod}
      onObjectsWanted={want}
      files={files}
      versions={versions}
      onReadFile={readFile}
      failed={failed}
      onRetry={() => {
        setFailed({});
        setRetry((r) => r + 1);
      }}
      objects={objects}
      stage={stage}
      onStage={setStage}
      onObject={openObject}
      onDraft={settings && !settings.editable ? () => void openAgentDraft(name).then((d) => openDraft(d.object_id)) : undefined}
      tab={tab}
      onTab={(t) => setParams({ tab: t === "overview" ? null : t })}
      onDecide={onDecide}
      onBack={onBack}
    />
  );
}
