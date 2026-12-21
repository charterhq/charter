import { ArrowRightLeft, CircleAlert, Pause, Play, ShieldCheck, Square, X } from "lucide-react";
import { useEffect, useState } from "react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { useCopyFeedback } from "../arc/lib/use-copy-feedback";
import { Tooltip } from "../arc/tooltip/tooltip";
import { Cube, CUBE_COLORS, cubeColor } from "./Cube";
import { LoadFailed } from "./later";
import { NodeRail } from "./NodeRail";
import { ObjectFlow } from "./ObjectFlow";
import type { Connection, FlowPeriod, FlowStats, Nodes, ObjectRow, ScenarioAccess, Topology, TopoScenario } from "./topo-data";
import type { AgentRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The parts of the agent's page around the topology: the panel with the rails of a node, the connections
// with their mode, the tabs Objects and Access, and the dialogs of the switch, the transfer, the grant and
// the alias. Views: data through props, the page wires them to the API.

// ---- the side panel with the rails of the chosen node; on a phone a sheet over the page ----

export function NodePanel({ node, access, fallback, onClose, onAccess }: { node: TopoScenario; access?: ScenarioAccess; fallback?: string; onClose: () => void; onAccess: (fn: string) => void }) {
  const t = useT();
  useEffect(() => {
    const esc = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", esc);
    return () => window.removeEventListener("keydown", esc);
  }, [onClose]);
  return (
    <>
      <div className="fixed inset-0 z-40 bg-black/20 lg:bg-transparent xl:hidden" onClick={onClose} aria-hidden />
      <aside
        aria-label={node.label || node.name}
        className="crew-panel fixed inset-x-0 bottom-0 z-50 max-h-[88dvh] overflow-y-auto rounded-t-2xl border bg-popover p-5 shadow-floating lg:inset-x-auto lg:top-4 lg:right-4 lg:bottom-4 lg:max-h-none lg:w-[24rem] lg:rounded-xl"
      >
        <div className="mx-auto mb-3 h-1 w-10 rounded-full bg-border lg:hidden" />
        <button type="button" onClick={onClose} aria-label={t.agentUi.close} className="absolute top-3 right-3 rounded-md p-1 text-faint hover:bg-accent hover:text-foreground">
          <X size={16} />
        </button>
        <NodeRail node={node} access={access} fallback={fallback} onAccess={onAccess} onJournal={() => {}} />
      </aside>
    </>
  );
}

// ---- connections and their mode; the platform grants and revokes the live mode ----

export function Connections({ items, platform, onGrant, onRevoke }: { items: Connection[]; platform: boolean; onGrant: (c: Connection) => void; onRevoke: (c: Connection) => void }) {
  const t = useT();
  const u = t.agentUi;
  if (!items.length) return null;
  return (
    <section>
      <h3 className="mb-2 text-[13px] font-medium">{u.connections}</h3>
      <ul className="divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
        {items.map((c) => {
          const mode = c.pending ? "awaiting_grant" : c.effective === "active" ? "live" : "shadow";
          return (
            <li key={c.name} className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-center sm:gap-4">
              <div className="min-w-0 sm:w-48">
                <div className="truncate font-mono text-[13px]">{c.name}</div>
                <div className="text-[12px] text-faint">{u.version(c.version)}</div>
              </div>
              <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2 text-[12px] text-muted-foreground">
                <Badge size="sm" tone={mode === "live" ? "success" : mode === "awaiting_grant" ? "warning" : "neutral"}>
                  {t.agentsView.modes[mode]}
                </Badge>
                {c.off && (
                  <Badge size="sm" tone="neutral" dot>
                    {t.agentsView.states[c.off.state.startsWith("paused_") ? "paused" : "stopped"]}
                  </Badge>
                )}
                {c.off?.reason && <span>{c.off.reason}</span>}
                {c.effective === "ungranted" && !c.pending && <span>{u.noGrant}</span>}
                {c.pending && <span>{u.pending(c.pending.version, c.pending.fields.map((f) => u.surface[f as keyof typeof u.surface] ?? f).join(", "))}</span>}
              </div>
              {platform && (
                <div className="flex shrink-0 gap-2">
                  {mode !== "live" && (
                    <Button size="sm" onClick={() => onGrant(c)}>
                      <ShieldCheck size={14} /> {u.grant}
                    </Button>
                  )}
                  {mode === "live" && (
                    <Button size="sm" variant="secondary" onClick={() => onRevoke(c)}>
                      {u.revoke}
                    </Button>
                  )}
                </div>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

// ---- tab Objects: the objects of the agent by stage ----

// The life of the object over the list (ObjectFlow): its stages as a state machine and the funnel of the
// period; a stage chosen there filters the list.
export function ObjectsTab({
  objects,
  topo,
  nodes,
  stats,
  onPeriod,
  stage,
  onStage,
  onObject,
  failed,
  onRetry,
}: {
  onPeriod?: (p: FlowPeriod) => void;
  onObject?: (id: string) => void;
  // the flow or the list did not come: said so in their place
  failed?: boolean;
  onRetry?: () => void;
  // undefined: not answered yet
  objects?: ObjectRow[];
  topo?: Topology;
  nodes?: Nodes;
  stats?: FlowStats;
  stage?: string;
  onStage: (s?: string) => void;
}) {
  const t = useT();
  const u = t.agentUi;
  const o = u.flow;
  if (topo && !topo.object) return <p className="py-10 text-center text-[14px] text-faint">{u.noObject}</p>;
  // the graph, the funnel and the list come in one frame: until all three answered, their place waits
  if (failed && topo?.object) return <LoadFailed onRetry={onRetry} className="min-h-[24rem]" />;
  if (!topo?.object || !objects || !stats) return <div className="min-h-[24rem]" aria-busy="true" />;
  const title = (id: string) => topo.object?.stages.find((s) => s.id === id)?.title;
  const shown = stage ? objects.filter((x) => x.stage === stage) : objects;
  return (
    <div className="grid gap-4">
      <ObjectFlow topo={topo} nodes={nodes} stats={stats} onPeriod={onPeriod} stage={stage} onStage={onStage} />
      {stage && (
        <div className="flex items-center gap-2 text-[13px] text-muted-foreground">
          {o.only(title(stage) ?? stage)}
          <button type="button" onClick={() => onStage(undefined)} className="rounded-md px-1.5 py-0.5 text-[12px] hover:bg-accent hover:text-foreground">
            {o.all(objects.length)}
          </button>
        </div>
      )}
      <ul className="divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
        {shown.map((o) => (
          <li key={o.id}>
            <button type="button" onClick={() => onObject?.(o.id)} className="flex w-full flex-col gap-1 px-4 py-3 text-left hover:bg-accent/50 sm:flex-row sm:items-center sm:gap-4">
              <span className="min-w-0 flex-1 truncate text-[14px]">{o.title}</span>
              <span className="flex shrink-0 items-center gap-2 text-[12px] text-muted-foreground">
                {(o.waiting ?? 0) > 0 && (
                  <Badge size="sm" tone="warning" dot>
                    {o.waiting} {t.agentsView.waits}
                  </Badge>
                )}
                <Badge size="sm" outline={!title(o.stage)}>
                  {title(o.stage) ?? o.stage}
                </Badge>
                {o.members && <span className="truncate">{o.members.join(", ")}</span>}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </div>
  );
}

// ---- tab Access: what the agent declared, sees, misses and why ----

export function AccessTab({ access, topo, focus }: { access: ScenarioAccess[]; topo?: Topology; focus?: string }) {
  const t = useT();
  const u = t.agentUi;
  const label = (s: string) => topo?.scenarios.find((x) => x.name === s)?.label ?? s;
  const { state, activeKey, copy } = useCopyFeedback();
  const copied = state === "copied" ? activeKey : null;
  const missing = access.reduce((n, a) => n + a.missing.length, 0);
  // an agent that declares no function reaches no system: say so instead of an empty frame
  if (!access.some((a) => a.declared.length)) return <p className="text-[13px] text-muted-foreground">{u.noFunctions}</p>;
  return (
    <div className="space-y-3">
      {missing > 0 && (
        <div className="flex items-start gap-2 rounded-xl border border-destructive/30 bg-destructive/5 px-4 py-3 text-[13px]">
          <CircleAlert size={16} className="mt-0.5 shrink-0 text-destructive" />
          <span>{u.missingTotal(missing)}</span>
        </div>
      )}
      <ul className="divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
        {access
          .filter((a) => a.declared.length)
          .map((a) => (
            <li key={a.scenario} className="px-4 py-3">
              <div className="text-[14px] font-medium">{label(a.scenario)}</div>
              <ul className="mt-2 space-y-1.5">
                {a.declared.map((fn) => {
                  const miss = a.missing.find((m) => m.function === fn);
                  const pattern = fn.endsWith("*");
                  const seen = pattern ? a.visible.filter((v) => v.startsWith(fn.slice(0, -1))) : [];
                  return (
                    <li key={fn} className={cn("flex flex-col gap-0.5 rounded-lg px-2 py-1.5 sm:flex-row sm:items-center sm:gap-3", focus === fn && "bg-destructive/10 ring-1 ring-destructive/30")}>
                      <span className="font-mono text-[12px]">{fn}</span>
                      <span className="text-[12px] text-muted-foreground sm:ml-auto">
                        {miss ? (
                          // the hint is often a line to paste into the registry: behind a tooltip, a click copies it
                          miss.hint ? (
                            <Tooltip content={copied === fn ? u.copied : miss.hint}>
                              <button
                                type="button"
                                aria-label={`${miss.reason}: ${miss.hint}. ${u.copyHint}`}
                                onClick={() => copy(miss.hint!, fn)}
                                className="cursor-copy text-destructive underline decoration-dotted underline-offset-2"
                              >
                                {miss.reason}
                              </button>
                            </Tooltip>
                          ) : (
                            <span className="text-destructive">{miss.reason}</span>
                          )
                        ) : pattern ? (
                          u.matches(seen.join(", ") || "–")
                        ) : a.read.includes(fn) ? (
                          u.readOnly
                        ) : (
                          u.changes
                        )}
                      </span>
                    </li>
                  );
                })}
              </ul>
            </li>
          ))}
      </ul>
    </div>
  );
}


// ---- dialogs ----

export type DialogKind = "pause" | "stop" | "start" | "stoprun" | "transfer" | "grant" | "revoke" | "settings";

// What the dialogs do: each returns when the core answered; a rejection is shown in the dialog by its code.
export type AgentActions = {
  pause?: (reason: string) => Promise<void>;
  stop?: (reason: string) => Promise<void>;
  start?: (reason: string) => Promise<void>;
  transfer?: (account: string) => Promise<void>;
  grant?: (c: Connection) => Promise<void>;
  revoke?: (c: Connection) => Promise<void>;
  // stop one run (015): the run a card of the tree shows, with a reason
  stopRun?: (run: string, reason: string) => Promise<void>;
  // the alias and the colour of this installation; "" clears
  settings?: (alias: string, color: string) => Promise<void>;
};

export function AgentDialogs({
  kind,
  agent,
  connection,
  run: runID,
  accounts,
  actions = {},
  onClose,
}: {
  kind: DialogKind | null;
  agent: AgentRow;
  connection?: Connection;
  run?: string;
  accounts: { id: string; username: string; name: string }[];
  actions?: AgentActions;
  onClose: () => void;
}) {
  const t = useT();
  const u = t.agentUi;
  const [reason, setReason] = useState("");
  const [to, setTo] = useState("");
  const [alias, setAlias] = useState(agent.alias);
  const [color, setColor] = useState(agent.color || cubeColor(agent.name));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const name = agent.alias || agent.name;
  const open = (k: DialogKind) => kind === k;
  const set = (o: boolean) => {
    if (o || busy) return;
    setReason("");
    setTo("");
    setError(undefined);
    onClose();
  };
  // run does the action and closes the dialog, or keeps it open with what went wrong
  const run = (f?: () => Promise<void>) => async () => {
    if (!f || busy) return;
    setBusy(true);
    setError(undefined);
    try {
      await f();
      setBusy(false);
      setReason("");
      setTo("");
      onClose();
    } catch (e) {
      setBusy(false);
      const code = (e as { code?: string }).code ?? "";
      const status = (e as { status?: number }).status;
      setError(status === 404 ? u.failed.not_found : code in u.failed && code !== "other" ? (u.failed[code as keyof typeof u.failed] as string) : u.failed.other((e as Error).message));
    }
  };
  const failure = error && <p role="alert" className="mt-3 rounded-[10px] bg-destructive/10 px-3 py-2 text-[12px] text-destructive">{error}</p>;
  const reasonField = (
    <>
      <label className="mt-3 block text-[13px] font-medium">{u.reason}</label>
      <textarea
        value={reason}
        onChange={(e) => setReason(e.target.value)}
        rows={3}
        placeholder={u.reasonPlaceholder}
        className="mt-1.5 w-full resize-none rounded-[10px] border bg-card px-3 py-2 text-[14px] outline-none focus:ring-2 focus:ring-ring/40"
      />
    </>
  );

  return (
    <>
      <Dialog open={open("stop")} onOpenChange={set}>
        <DialogContent title={u.stopTitle(name)} description={u.stopText}>
          {reasonField}
          <p className="mt-2 text-[12px] text-muted-foreground">{u.stopWaits(agent.open?.waiting ?? 0)}</p>
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!reason.trim() || busy} onClick={run(actions.stop && (() => actions.stop!(reason.trim())))}>
              <Square size={14} /> {t.agentPage.stop}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("pause")} onOpenChange={set}>
        <DialogContent title={u.pauseTitle(name)} description={u.pauseText}>
          {reasonField}
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!reason.trim() || busy} onClick={run(actions.pause && (() => actions.pause!(reason.trim())))}>
              <Pause size={14} /> {t.agentPage.pause}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("stoprun")} onOpenChange={set}>
        <DialogContent title={u.stopRunTitle} description={u.stopRunText}>
          {reasonField}
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!reason.trim() || busy} onClick={run(actions.stopRun && runID ? () => actions.stopRun!(runID, reason.trim()) : undefined)}>
              <Pause size={14} /> {u.stopRun}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("start")} onOpenChange={set}>
        <DialogContent title={u.startTitle(name)} description={u.startText}>
          {reasonField}
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!reason.trim() || busy} onClick={run(actions.start && (() => actions.start!(reason.trim())))}>
              <Play size={14} /> {t.agentPage.start}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("transfer")} onOpenChange={set}>
        <DialogContent title={u.transferTitle(name)} description={u.transferText(agent.owner.name)}>
          <ul className="mt-3 max-h-56 divide-y overflow-y-auto rounded-[10px] border">
            {accounts
              .filter((a) => a.username !== agent.owner.name)
              .map((a) => (
                <li key={a.id}>
                  <button type="button" onClick={() => setTo(a.id)} className={cn("flex w-full items-center gap-2 px-3 py-2 text-left text-[13px] hover:bg-accent/60", to === a.id && "bg-accent")}>
                    <span className={cn("size-3.5 rounded-full border", to === a.id && "border-4 border-foreground")} />
                    <span className="font-medium">{a.name}</span>
                    <span className="font-mono text-[12px] text-faint">{a.username}</span>
                  </button>
                </li>
              ))}
          </ul>
          <div className="mt-3 rounded-[10px] bg-muted/60 px-3 py-2 text-[12px] text-muted-foreground">{u.transferGoes}</div>
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!to || busy} onClick={run(actions.transfer && (() => actions.transfer!(to)))}>
              <ArrowRightLeft size={14} /> {u.transfer}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("grant")} onOpenChange={set}>
        <DialogContent title={u.grantTitle(connection?.name ?? "")} description={u.grantText(name, connection?.pending?.version ?? connection?.version ?? "")}>
          {connection?.pending && (
            <div className="mt-3 rounded-[10px] border px-3 py-2">
              <div className="text-[12px] font-medium">{u.changed}</div>
              <ul className="mt-1 list-inside list-disc text-[12px] text-muted-foreground">
                {connection.pending.fields.map((f) => (
                  <li key={f}>{u.surface[f as keyof typeof u.surface] ?? f}</li>
                ))}
              </ul>
            </div>
          )}
          <p className="mt-3 text-[12px] text-muted-foreground">{u.grantWarn}</p>
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={busy} onClick={run(actions.grant && connection && (() => actions.grant!(connection)))}>
              <ShieldCheck size={14} /> {u.grant}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("revoke")} onOpenChange={set}>
        <DialogContent title={u.revokeTitle(connection?.name ?? "")} description={u.revokeText}>
          {failure}
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button variant="secondary" disabled={busy} onClick={run(actions.revoke && connection && (() => actions.revoke!(connection)))}>
              {u.revoke}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={open("settings")} onOpenChange={set}>
        <DialogContent title={u.settingsTitle} description={u.settingsText}>
          <div className="mt-3 flex items-center gap-4">
            <Cube name={agent.name} color={color} state="idle" size={64} still />
            <div className="min-w-0 flex-1">
              <label className="block text-[13px] font-medium">{u.alias}</label>
              <input
                value={alias}
                maxLength={40}
                onChange={(e) => setAlias(e.target.value)}
                placeholder={agent.name}
                className="mt-1.5 h-9 w-full rounded-[10px] border bg-card px-3 text-[14px] outline-none focus:ring-2 focus:ring-ring/40"
              />
              <div className="mt-1 text-[12px] text-faint">
                {u.aliasHint(agent.name)} · {alias.length}/40
              </div>
              {failure}
            </div>
          </div>
          <div className="mt-4 text-[13px] font-medium">{u.color}</div>
          <div className="mt-2 flex flex-wrap gap-2">
            {CUBE_COLORS.map((c) => (
              <button key={c} type="button" aria-label={c} aria-pressed={color === c} onClick={() => setColor(c)} className={cn("rounded-[10px] border p-1", color === c ? "border-foreground/50 ring-2 ring-ring/30" : "border-transparent hover:border-border")}>
                <Cube name={c} color={c} state="idle" size={32} still />
              </button>
            ))}
          </div>
          <div className="flex justify-end gap-2 pt-5">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={busy} onClick={run(actions.settings && (() => actions.settings!(alias.trim(), color === cubeColor(agent.name) && !agent.color ? "" : color)))}>
              {u.save}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}
