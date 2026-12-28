import { ArrowLeft, MoreHorizontal, Pause, Play, Square } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { DropdownMenu } from "../arc/dropdown-menu/dropdown-menu";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "../arc/tabs/tabs";
import { AccessTab, AgentDialogs, NodePanel, ObjectsTab, type AgentActions, type DialogKind } from "./AgentParts";
import { STATE_TONE } from "./AgentsView";
import { Cube } from "./Cube";
import { Crew, type Live } from "./Crew";
import { useCubeState } from "./done";
import { Later, LoadFailed } from "./later";
import { PackageTab, VersionsTab } from "./PackageTab";
import { Integrations, type IntegrationActions } from "./Integrations";
import { Access } from "./Access";
import { Modes, type SettingsActions } from "./Modes";
import { AddSystem } from "./AddSystem";
import { stateOf, Systems, type SystemActions } from "./Systems";
import { Webhooks, type WebhookActions } from "./Webhooks";
import type { AgentSettings, IntegrationItem, SystemItem, WebhookItem, WebhookMode } from "@/lib/api";
import type { Connection, FlowPeriod, FlowStats, Nodes, ObjectRow, PackageFile, ScenarioAccess, Topology as Topo, VersionRow } from "./topo-data";
import { agentSwitch, failedBefore, holdOf, type AgentRow, type WaitRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";
import "./topo.css";

// The page of an agent (spec 012, stories 3–7): the head with the cube, the switch and the menu, then the
// tabs every package gets – Overview (the topology, the rails of a node in a side panel, the connections),
// Objects, Settings – and the dialogs. A view: data through props.

export type Tab = "overview" | "objects" | "settings" | "package" | "versions";
// what the core did not answer: the tab that needs it says so instead of waiting for ever
export type Failed = Partial<Record<"topo" | "access" | "systems" | "settings" | "flow" | "objects" | "versions" | "files", boolean>>;

export function AgentPage({
  agent,
  topo,
  nodes,
  access,
  integrations,
  systems,
  systemActions,
  integrationActions,
  settings,
  settingsActions,
  own = true,
  webhooks,
  webhooksFailed,
  webhookActions,
  connections = [],
  objects,
  accounts = [],
  platform,
  transfer = platform,
  onBack,
  initial,
  live,
  nodesSettled = true,
  waits,
  files,
  versions,
  flow,
  onPeriod,
  onObjectsWanted,
  actions,
  onJournal,
  onDecide,
  stage: stageProp,
  onStage: onStageProp,
  onObject,
  onDraft,
  onReadFile,
  failed = {},
  onRetry,
  tab: tabProp,
  onTab,
}: {
  // the open tab, kept by the container (in the address); the page's own on mocks
  tab?: Tab;
  onTab?: (t: Tab) => void;
  failed?: Failed;
  onRetry?: () => void;
  onReadFile?: (path: string) => void;
  stage?: string;
  onStage?: (s?: string) => void;
  onObject?: (id: string) => void;
  actions?: AgentActions;
  onJournal?: (scenario?: string, run?: string) => void;
  onDecide?: (w: WaitRow) => void;
  flow?: FlowStats;
  // the funnel asks a period it does not have; the tab of objects is pointed at or opened
  onPeriod?: (p: FlowPeriod) => void;
  onObjectsWanted?: () => void;
  live?: Live;
  // the counters of the nodes have answered (or failed): the tree is drawn with them, not before
  nodesSettled?: boolean;
  waits?: WaitRow[];
  files?: PackageFile[];
  versions?: VersionRow[];
  agent: AgentRow;
  topo?: Topo;
  nodes?: Nodes;
  access?: ScenarioAccess[];
  // the systems the package reads with the access of the owner (019); none – no section
  integrations?: IntegrationItem[];
  systems?: SystemItem[];
  systemActions?: SystemActions;
  // opens the draft of the agent; none – the caller does not change it, or it has no draft here
  onDraft?: () => void;
  integrationActions?: IntegrationActions;
  // how the connections run and what of it the owner changes (026)
  settings?: AgentSettings;
  settingsActions?: SettingsActions;
  // the reader owns the agent; an administrator looks at the agents of others too
  own?: boolean;
  // the addresses systems send events to (026); none – no section
  webhooks?: { items: WebhookItem[]; modes: WebhookMode[] };
  // the core did not answer for them: the tab does not wait
  webhooksFailed?: boolean;
  webhookActions?: WebhookActions;
  connections?: Connection[];
  objects?: ObjectRow[];
  accounts?: { id: string; username: string; name: string }[];
  platform: boolean;
  // transfer: the menu hands the agent to another member (the administrators of the organization)
  transfer?: boolean;
  onBack?: () => void;
  initial?: { node?: string; tab?: Tab; dialog?: DialogKind };
}) {
  const t = useT();
  const v = t.agentPage;
  const troubled = (integrations ?? []).filter((i) => i.state === "broken" || i.state === "refused").map((i) => i.title)
    .concat((systems ?? []).filter((s) => ["refused", "changed"].includes(stateOf(s))).map((s) => s.title));
  const av = t.agentsView;
  const [selected, setSelected] = useState<string | undefined>(initial?.node);
  const [ownTab, setOwnTab] = useState<Tab>(initial?.tab ?? "overview");
  const tab = onTab ? (tabProp ?? "overview") : ownTab;
  const setTab = onTab ?? setOwnTab;
  // a page opened on the tab of objects (from the address) asks for them as a click on it does
  useEffect(() => {
    if (tab === "objects") onObjectsWanted?.();
  }, [tab, onObjectsWanted]);
  const [ownStage, setOwnStage] = useState<string>();
  // the stage chosen in the graph or the funnel: the page's own on mocks, the container's on the API
  const stage = stageProp !== undefined || onStageProp ? stageProp : ownStage;
  const setStage = onStageProp ?? setOwnStage;
  const [focus, setFocus] = useState<string>();
  const [pkgFile, setPkgFile] = useState<string>();
  const [dialog, setDialog] = useState<DialogKind | null>(initial?.dialog ?? null);
  const [runToStop, setRunToStop] = useState<string>();
  const sw = agentSwitch(agent);
  const hold = holdOf(sw);
  const stopped = hold !== "on";
  const cube = useCubeState(agent);
  const node = topo?.scenarios.find((s) => s.name === selected);

  return (
    <main className="flex-1 overflow-y-auto">
      <div className={cn("mx-auto w-full max-w-6xl px-4 py-5 transition-[margin] duration-300 md:px-6 md:py-8", node && "xl:mr-[max(25rem,calc((100%-72rem)/2))] xl:w-[calc(100%-25rem)]")}>
        <button type="button" onClick={onBack} className="mb-4 flex items-center gap-1.5 text-ui text-muted-foreground hover:text-foreground">
          <ArrowLeft size={15} /> {av.title}
        </button>

        <header data-cube-host className="flex flex-col gap-4 sm:flex-row sm:items-start">
          <Cube name={agent.name} color={agent.color} state={cube} size={72} className="-my-2 -ml-1" />
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <h1 className="truncate text-title font-semibold tracking-tight">{agent.alias || agent.name}</h1>
              <Badge size="sm" tone={STATE_TONE[agent.state]} dot>
                {av.states[agent.state]}
              </Badge>
              {agent.mode && (
                <span title={av.modeHint[agent.mode]}>
                  <Badge size="sm" tone={agent.mode === "live" ? "success" : agent.mode === "awaiting_grant" ? "warning" : "neutral"}>{av.modes[agent.mode]}</Badge>
                </span>
              )}
              {failedBefore(agent) && <span className="text-small text-muted-foreground">{av.failedBefore}</span>}
            </div>
            <div className="mt-0.5 font-mono text-small text-faint">
              {agent.alias ? `${agent.name} · ` : ""}
              {agent.version}
              {platform && (
                <span className="font-sans">
                  {" "}
                  · {av.owner}: {agent.owner.name}
                </span>
              )}
            </div>
            {agent.description && <p className="mt-2 max-w-3xl text-item text-muted-foreground">{agent.description}</p>}
            {stopped && sw && (
              <p className="mt-2 text-ui text-muted-foreground">
                {(hold === "paused" ? av.pausedBy : av.stoppedBy)(sw.changed_by ?? "–", "")}
                {sw.reason ? ` – ${sw.reason}` : ""}
              </p>
            )}
          </div>
          <div className="flex shrink-0 items-center gap-2">
            {stopped ? (
              <Button size="sm" onClick={() => setDialog("start")}>
                <Play size={14} /> {v.start}
              </Button>
            ) : (
              <Button size="sm" variant="secondary" onClick={() => setDialog("pause")}>
                <Pause size={14} /> {v.pause}
              </Button>
            )}
            {hold !== "off" && (
              <Button size="sm" variant="secondary" onClick={() => setDialog("stop")}>
                <Square size={14} /> {v.stop}
              </Button>
            )}
            <DropdownMenu
              label={v.more}
              icon={<MoreHorizontal size={16} />}
              align="end"
              items={[
                { key: "settings", label: v.aliasColor, onSelect: () => setDialog("settings") },
                ...(transfer ? [{ key: "transfer", label: v.transfer, onSelect: () => setDialog("transfer") }] : []),
                { key: "journal", label: v.openJournal, separatorBefore: true, onSelect: () => onJournal?.() },
              ]}
            />
          </div>
        </header>

        <Tabs
          value={tab}
          onValueChange={(x) => {
            if (x === "objects") onObjectsWanted?.();
            setTab(x as Tab);
          }}
          className="mt-6"
        >
          <TabsList>
            <TabsTrigger value="overview">{v.tabs.overview}</TabsTrigger>
            <TabsTrigger value="objects" onPointerEnter={onObjectsWanted} onFocus={onObjectsWanted}>
              {v.tabs.objects}
            </TabsTrigger>
            <TabsTrigger value="settings" className="relative">
              {v.tabs.settings}
              {/* a system the agent cannot read: the owner learns it here, without moving anything */}
              {troubled.length > 0 && (
                <span
                  role="status"
                  aria-label={t.integrations.banner(troubled.join(", "))}
                  title={t.integrations.banner(troubled.join(", "))}
                  className="absolute -top-0.5 right-0.5 size-2 rounded-full bg-destructive"
                />
              )}
            </TabsTrigger>
            <TabsTrigger value="package">{v.tabs.package}</TabsTrigger>
            <TabsTrigger value="versions">{v.tabs.versions}</TabsTrigger>
          </TabsList>
          <TabsContent value="overview" className="pt-6">
            {topo && nodesSettled ? (
              <Crew
                agent={agent}
                topo={topo}
                nodes={nodes}
                access={access}
                live={live}
                waits={waits}
                selected={selected}
                onNode={setSelected}
                onJournal={onJournal}
                onDecide={onDecide}
                onStopRun={
                  actions?.stopRun
                    ? (r) => {
                        setRunToStop(r);
                        setDialog("stoprun");
                      }
                    : undefined
                }
              />
            ) : failed.topo && !topo ? (
              <LoadFailed onRetry={onRetry} className="min-h-[22rem]" />
            ) : (
              <div className="grid min-h-[22rem] place-items-center">
                <Later>
                  <Cube name="loading" color="graphite" state="working" size={48} />
                </Later>
              </div>
            )}
            {node && (
              <NodePanel
                node={node}
                access={access?.find((a) => a.scenario === node.name)}
                fallback={topo?.fallback}
                onClose={() => setSelected(undefined)}
                onAccess={(fn) => {
                  setFocus(fn);
                  setSelected(undefined);
                  setTab("settings");
                }}
              />
            )}
          </TabsContent>
          <TabsContent value="objects" className="pt-5">
            {failed.topo && !topo ? (
              <LoadFailed onRetry={onRetry} />
            ) : (
              <ObjectsTab
                objects={objects}
                topo={topo}
                nodes={nodes}
                stats={flow}
                onPeriod={onPeriod}
                stage={stage}
                onStage={setStage}
                onObject={onObject}
                failed={(failed.flow && !flow) || (failed.objects && !objects)}
                onRetry={onRetry}
              />
            )}
          </TabsContent>
          <TabsContent value="package" className="pt-5">
            {files ? (
              <PackageTab key={pkgFile} files={files} version={agent.version} start={pkgFile} onRead={onReadFile} />
            ) : (
              <Waiting failed={failed.files} onRetry={onRetry} />
            )}
          </TabsContent>
          <TabsContent value="versions" className="pt-5">
            {versions ? (
              <VersionsTab
                versions={versions}
                onFile={(path) => {
                  setPkgFile(path);
                  setTab("package");
                }}
              />
            ) : (
              <Waiting failed={failed.versions} onRetry={onRetry} />
            )}
          </TabsContent>
          <TabsContent value="settings" className="pt-5">
            <Whole ready={(!!settings || !!failed.settings) && (!!webhooks || !!webhooksFailed) && !!integrations && !!systems && (!!access || !!failed.access)}>
              {settings && settingsActions && systems && !!settings.access?.sources.length && (
                <div className="mb-8">
                  <Access settings={settings} systems={systems} reads={failed.systems ? undefined : access?.flatMap((x) => x.read)} onRetry={onRetry} own={own} platform={platform} onSee={settingsActions.see} />
                </div>
              )}
              {settings && settingsActions ? <Modes settings={settings} off={connections} actions={settingsActions} /> : <Waiting failed={failed.settings} onRetry={onRetry} />}
              {settings && webhooks && webhooks.items.length > 0 && webhookActions && (
                <div className="mt-8">
                  <Webhooks
                    items={webhooks.items}
                    modes={webhooks.modes}
                    live={(connections ?? []).filter((c) => c.effective === "active").map((c) => c.name)}
                    actions={webhookActions}
                    onRun={onJournal && ((run) => onJournal(undefined, run))}
                  />
                </div>
              )}
              {settings && systems && (systems.length > 0 || onDraft) && (
                <div className="mt-8 space-y-3">
                  <Systems items={systems} actions={systemActions} />
                  {/* a new owner enters their keys into an agent others may already use */}
                  {systems.length > 0 && !!settings.access?.sources.length && settings.access.visible_to !== "owner" && <p className="text-ui text-warning">{t.settings.access.keys}</p>}
                  {onDraft && systemActions && <AddSystem agent={agent.name} onDraft={onDraft} />}
                </div>
              )}
              {settings && integrations && integrations.length > 0 && (
                <div className="mt-8">
                  <Integrations items={integrations} actions={integrationActions} />
                </div>
              )}
              <div className="mt-8">
                {access ? <AccessTab access={access} topo={topo} focus={focus} /> : <Waiting failed={failed.access} onRetry={onRetry} />}
              </div>
            </Whole>
          </TabsContent>
        </Tabs>
      </div>
      <AgentDialogs kind={dialog} agent={agent} run={runToStop} accounts={accounts} actions={actions} onClose={() => setDialog(null)} />
    </main>
  );
}

// Whole shows a tab once every answer of its first view is in, so its blocks do not push each other down one
// by one. An answer late for more than a moment does not hold the others.
function Whole({ ready, children }: { ready: boolean; children: ReactNode }) {
  const [shown, setShown] = useState(ready);
  if (ready && !shown) setShown(true);
  useEffect(() => {
    if (shown) return;
    const id = window.setTimeout(() => setShown(true), 1200);
    return () => window.clearTimeout(id);
  }, [shown]);
  return shown ? children : <Waiting />;
}

// Waiting is a tab whose answers are not in yet: its place, and the cube only when the wait has lasted;
// an answer the core refused – the failure in the same place
function Waiting({ failed, onRetry }: { failed?: boolean; onRetry?: () => void }) {
  if (failed) return <LoadFailed onRetry={onRetry} />;
  return (
    <div className="grid min-h-[16rem] place-items-center">
      <Later>
        <Cube name="loading" color="graphite" state="working" size={40} />
      </Later>
    </div>
  );
}
