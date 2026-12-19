import { ArrowDown, ArrowRight, Bot, CalendarClock, Globe, Hand, MessageSquare, Webhook, type LucideIcon } from "lucide-react";
import { Badge } from "../arc/badge/badge";
import type { Nodes, Topology as Topo, TopoScenario } from "./topo-data";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The topology of an agent (spec 012, story 3): what starts it on the left, the stages of its object as a
// lane with the transitions between them, the actions a person starts over the object below. Every word
// comes from the package; the live counters light the nodes where runs go on. A view: data through props.

const TRIGGER_ICON: Record<string, LucideIcon> = { webhook: Webhook, schedule: CalendarClock, conversation: MessageSquare, request: Globe, object: Hand, call: Bot };

export function Topology({
  topo,
  nodes,
  selected,
  onScenario,
  onTransition,
  onStage,
  narrow,
}: {
  narrow?: boolean;
  topo: Topo;
  nodes?: Nodes;
  selected?: string;
  onScenario?: (name: string) => void;
  onTransition?: (scenario: string) => void;
  onStage?: (id: string) => void;
}) {
  const t = useT();
  const v = t.agentPage;
  const live = (name: string) => nodes?.scenarios.find((s) => s.scenario === name);
  const objects = (id: string) => nodes?.stages.find((s) => s.id === id)?.objects ?? 0;
  const own = topo.scenarios.filter((s) => s.kind === "scenario");
  const actions = topo.scenarios.filter((s) => s.kind === "object_action");
  const gone = topo.object ? (nodes?.stages ?? []).filter((s) => s.objects > 0 && !topo.object!.stages.some((x) => x.id === s.id)) : [];
  const asleep = !nodes?.scenarios.some((s) => s.running > 0 || s.waiting > 0);

  return (
    <div className={cn("grid gap-6", topo.object && !narrow ? "lg:grid-cols-[minmax(0,15rem)_minmax(0,1fr)]" : "")}>
      <section>
        <h3 className="mb-2 text-[12px] font-medium tracking-wide text-faint uppercase">{topo.object ? v.starts : v.scenarios}</h3>
        <ul className={cn("grid gap-2", (!topo.object || narrow) && "sm:grid-cols-2", !topo.object && !narrow && "xl:grid-cols-3")}>
          {own.map((s) => (
            <li key={s.name}>
              <ScenarioNode s={s} live={live(s.name)} selected={selected === s.name} onClick={() => onScenario?.(s.name)} />
            </li>
          ))}
        </ul>
      </section>

      {topo.object && (
        <section className="min-w-0">
          <h3 className="mb-2 text-[12px] font-medium tracking-wide text-faint uppercase">{v.stages}</h3>
          <ol className="flex flex-col md:flex-row md:items-center">
            {topo.object.stages.map((st, i) => {
              const next = topo.object!.stages[i + 1];
              const tr = next && topo.object!.transitions.find((x) => x.from === st.id && x.to === next.id);
              const l = tr && live(tr.scenario);
              return (
                <li key={st.id} className={cn("flex min-w-0 flex-col md:flex-row md:items-center", next ? "md:flex-[1_1_0]" : "md:flex-[0.62_1_0]")}>
                  <Stage title={st.title} objects={objects(st.id)} asleep={asleep} onClick={() => onStage?.(st.id)} />
                  {next && <Edge label={tr?.label} running={!!l && l.running > 0} waiting={l?.waiting ?? 0} onClick={tr ? () => (onTransition ?? onScenario)?.(tr.scenario) : undefined} selected={!!tr && selected === tr.scenario} />}
                </li>
              );
            })}
          </ol>
          {(() => {
            // transitions that skip a stage or go back are not on the lane: a row of chips under it
            const st = topo.object!.stages.map((x) => x.id);
            const other = topo.object!.transitions.filter((x) => st.indexOf(x.to) !== st.indexOf(x.from) + 1);
            const title = (id: string) => topo.object!.stages.find((x) => x.id === id)?.title ?? id;
            return other.length > 0 ? (
              <div className="mt-3 flex flex-wrap items-center gap-2 text-[12px]">
                <span className="text-faint">{v.otherTransitions}</span>
                {other.map((x) => (
                  <button key={x.scenario} type="button" onClick={() => onScenario?.(x.scenario)} className={cn("rounded-[10px] border bg-card px-2.5 py-1 hover:border-foreground/25", selected === x.scenario && "border-foreground/40")}>
                    {title(x.from)} → {title(x.to)}
                    {x.label && <span className="text-muted-foreground"> · {x.label}</span>}
                  </button>
                ))}
              </div>
            ) : null;
          })()}
          {gone.length > 0 && (
            <div className="mt-3 flex flex-wrap gap-2">
              {gone.map((g) => (
                <button key={g.id} type="button" onClick={() => onStage?.(g.id)} className="rounded-[10px] border border-dashed px-3 py-1.5 text-[12px] text-faint hover:text-foreground">
                  <span className="font-mono">{g.id}</span> · {v.notInVersion} · {g.objects}
                </button>
              ))}
            </div>
          )}
          {actions.length > 0 && (
            <>
              <h3 className="mt-6 mb-2 text-[12px] font-medium tracking-wide text-faint uppercase">{v.overObject}</h3>
              <ul className="grid gap-2 sm:grid-cols-2">
                {actions.map((s) => (
                  <li key={s.name}>
                    <ScenarioNode s={s} live={live(s.name)} selected={selected === s.name} onClick={() => onScenario?.(s.name)} />
                  </li>
                ))}
              </ul>
            </>
          )}
        </section>
      )}
    </div>
  );
}

function ScenarioNode({ s, live, selected, onClick }: { s: TopoScenario; live?: Nodes["scenarios"][number]; selected: boolean; onClick: () => void }) {
  const t = useT();
  const v = t.agentPage;
  const running = (live?.running ?? 0) > 0;
  const triggers = s.triggers.length ? s.triggers : [{ type: s.kind === "object_action" ? "object" : "call" }];
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={selected}
      className={cn(
        "relative flex w-full flex-col gap-1.5 rounded-xl border bg-card px-3 py-2.5 text-left shadow-panel transition-colors hover:border-foreground/25",
        running && "topo-running",
        selected && "border-foreground/40 ring-2 ring-ring/25",
      )}
    >
      <span className="flex items-center gap-1.5 text-[12px] text-faint">
        {triggers.map((tr, i) => {
          const Icon = TRIGGER_ICON[tr.type] ?? Bot;
          return (
            <span key={i} className="flex items-center gap-1">
              <Icon size={13} />
              {tr.schedule ?? tr.source ?? v.trigger[tr.type as keyof typeof v.trigger] ?? tr.type}
              {i < triggers.length - 1 && <span className="text-border">·</span>}
            </span>
          );
        })}
      </span>
      <span className="truncate text-[14px] font-medium">{s.label || s.name}</span>
      <span className="flex items-center gap-2 text-[12px] text-muted-foreground">
        {running ? (
          <span className="flex items-center gap-1 text-info">
            <span className="size-1.5 rounded-full bg-info" /> {v.running(live!.running)}
          </span>
        ) : (
          <span className="tabular-nums">
            {live?.day_runs ?? 0} {t.agentsView.runs(live?.day_runs ?? 0)} · {t.agentsView.day}
          </span>
        )}
        {(live?.day_failed ?? 0) > 0 && <span className="text-destructive tabular-nums">{live!.day_failed} {t.agentsView.failed}</span>}
        {(live?.waiting ?? 0) > 0 && (
          <Badge size="sm" tone="warning" dot>
            {live!.waiting} {t.agentsView.waits}
          </Badge>
        )}
      </span>
    </button>
  );
}

function Stage({ title, objects, asleep, onClick }: { title: string; objects: number; asleep: boolean; onClick: () => void }) {
  const t = useT();
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        "flex w-full min-w-0 flex-col gap-1 rounded-xl border bg-card px-3 py-3 text-left shadow-panel transition-colors hover:border-foreground/25 md:min-w-24",
        asleep && "bg-muted/40",
      )}
    >
      <span className="line-clamp-2 text-[14px] leading-snug font-medium break-words hyphens-auto">{title}</span>
      <span className="text-[12px] text-muted-foreground tabular-nums">{t.agentPage.objects(objects)}</span>
    </button>
  );
}

function Edge({ label, running, waiting, selected, onClick }: { label?: string; running: boolean; waiting: number; selected: boolean; onClick?: () => void }) {
  const t = useT();
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={!onClick}
      aria-pressed={selected}
      className={cn("group flex shrink-0 items-center gap-2 py-1.5 pl-6 text-left md:w-24 md:flex-col md:gap-1 md:px-2 md:py-0", selected && "text-foreground")}
    >
      <span className={cn("topo-edge relative flex items-center text-faint", running && "topo-edge-live text-info")}>
        <ArrowDown size={18} className="md:hidden" />
        <span className="hidden h-px w-14 bg-current md:block" />
        <ArrowRight size={16} className="-ml-2 hidden md:block" />
      </span>
      <span className={cn("line-clamp-2 max-w-full text-[12px] leading-snug text-muted-foreground group-hover:text-foreground md:text-center", selected && "font-medium text-foreground")}>{label}</span>
      {waiting > 0 && (
        <Badge size="sm" tone="warning" dot>
          {waiting} {t.agentsView.waits}
        </Badge>
      )}
    </button>
  );
}
