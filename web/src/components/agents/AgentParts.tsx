import { ArrowRightLeft, CircleAlert, Pause, ShieldCheck, X } from "lucide-react";
import { useEffect, useState } from "react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Cube, CUBE_COLORS, cubeColor } from "./Cube";
import { NodeRail } from "./NodeRail";
import type { Connection, ObjectRow, ScenarioAccess, Topology, TopoScenario } from "./topo-data";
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

export function ObjectsTab({ objects, topo, stage, onStage }: { objects: ObjectRow[]; topo?: Topology; stage?: string; onStage: (s?: string) => void }) {
  const t = useT();
  const u = t.agentUi;
  const title = (id: string) => topo?.object?.stages.find((s) => s.id === id)?.title;
  const stages = [...new Set(objects.map((o) => o.stage))];
  const shown = stage ? objects.filter((o) => o.stage === stage) : objects;
  if (!topo?.object) return <p className="py-10 text-center text-[14px] text-faint">{u.noObject}</p>;
  return (
    <div>
      <div className="-mx-4 mb-3 flex gap-1.5 overflow-x-auto px-4 sm:mx-0 sm:px-0 [scrollbar-width:none]">
        <Chip active={!stage} onClick={() => onStage(undefined)}>
          {t.agentsView.allStates} <span className="text-faint">{objects.length}</span>
        </Chip>
        {stages.map((s) => (
          <Chip key={s} active={stage === s} onClick={() => onStage(s)}>
            {title(s) ?? <span className="font-mono">{s}</span>} <span className="text-faint">{objects.filter((o) => o.stage === s).length}</span>
          </Chip>
        ))}
      </div>
      <ul className="divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
        {shown.map((o) => (
          <li key={o.id}>
            <button type="button" className="flex w-full flex-col gap-1 px-4 py-3 text-left hover:bg-accent/50 sm:flex-row sm:items-center sm:gap-4">
              <span className="min-w-0 flex-1 truncate text-[14px]">{o.title}</span>
              <span className="flex shrink-0 items-center gap-2 text-[12px] text-muted-foreground">
                {o.waiting > 0 && (
                  <Badge size="sm" tone="warning" dot>
                    {o.waiting} {t.agentsView.waits}
                  </Badge>
                )}
                <Badge size="sm" outline={!title(o.stage)}>
                  {title(o.stage) ?? o.stage}
                </Badge>
                <span className="truncate">{o.members.join(", ")}</span>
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
  const missing = access.reduce((n, a) => n + a.missing.length, 0);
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
                          <span className="text-destructive">
                            {miss.reason}
                            {miss.hint && <span className="text-muted-foreground"> – {miss.hint}</span>}
                          </span>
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

function Chip({ active, onClick, children }: { active: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={cn("flex h-9 shrink-0 items-center gap-1.5 rounded-[10px] border bg-card px-3 text-[13px]", active ? "border-foreground/25 bg-accent" : "text-muted-foreground hover:bg-accent/60")}
    >
      {children}
    </button>
  );
}

// ---- dialogs ----

export type DialogKind = "stop" | "transfer" | "grant" | "settings";

export function AgentDialogs({
  kind,
  agent,
  connection,
  accounts,
  onClose,
}: {
  kind: DialogKind | null;
  agent: AgentRow;
  connection?: Connection;
  accounts: { id: string; username: string; name: string }[];
  onClose: () => void;
}) {
  const t = useT();
  const u = t.agentUi;
  const [reason, setReason] = useState("");
  const [to, setTo] = useState("");
  const [alias, setAlias] = useState(agent.alias);
  const [color, setColor] = useState(agent.color || cubeColor(agent.name));
  const name = agent.alias || agent.name;
  const open = (k: DialogKind) => kind === k;
  const set = (o: boolean) => !o && onClose();

  return (
    <>
      <Dialog open={open("stop")} onOpenChange={set}>
        <DialogContent title={u.stopTitle(name)} description={u.stopText}>
          <label className="mt-3 block text-[13px] font-medium">{u.reason}</label>
          <textarea
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            rows={3}
            placeholder={u.reasonPlaceholder}
            className="mt-1.5 w-full resize-none rounded-[10px] border bg-card px-3 py-2 text-[14px] outline-none focus:ring-2 focus:ring-ring/40"
          />
          <p className="mt-2 text-[12px] text-muted-foreground">{u.stopWaits(agent.open?.waiting ?? 0)}</p>
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!reason.trim()}>
              <Pause size={14} /> {t.agentPage.stop}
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
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button disabled={!to}>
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
          <div className="flex justify-end gap-2 pt-4">
            <DialogClose asChild>
              <Button variant="ghost">{u.cancel}</Button>
            </DialogClose>
            <Button>
              <ShieldCheck size={14} /> {u.grant}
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
            <Button>{u.save}</Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}
