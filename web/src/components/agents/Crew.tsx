import { Check, CircleAlert, CornerDownRight, Hand } from "lucide-react";
import { useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Cube } from "./Cube";
import type { Nodes, ScenarioAccess, Topology, TopoScenario } from "./topo-data";
import type { AgentRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";
import "./crew.css";

// The overview of an agent as one live tree (spec 012, story 3; the look after affectUI agent-crew, our own
// code): the agent on top, its scenarios under it, the systems each scenario reaches under that. Every
// card says what it does right now; a pulse runs down the line to whoever works; a card that waits for a
// person turns amber. Lines are measured from the cards, so the tree reflows with the width.

export type Live = {
  // what a running scenario does now and how far its run has gone (steps of max_steps)
  scenarios: Record<string, { doing?: string; step?: number; handoff?: { to: string; what: string } }>;
  // a system a scenario is calling right now
  calling?: { scenario: string; system: string };
};

const HUES = ["violet", "sky", "green", "amber", "rose", "teal", "orchid"] as const;
type Hue = (typeof HUES)[number];

type System = { name: string; functions: string[]; state: "read" | "change" | "missing" | "builtin" };

// the systems a scenario reaches: functions grouped by the part before the dot
function systemsOf(s: TopoScenario, access?: ScenarioAccess): System[] {
  const by = new Map<string, System>();
  const add = (fn: string, state: System["state"]) => {
    const sys = fn.startsWith("@") ? "core" : fn.split(".")[0];
    const cur = by.get(sys) ?? { name: sys, functions: [], state };
    const rank = { missing: 3, change: 2, read: 1, builtin: 0 };
    if (rank[state] > rank[cur.state]) cur.state = state;
    const short = fn.startsWith("@") ? fn : fn.slice(sys.length + 1);
    if (!cur.functions.includes(short)) cur.functions.push(short);
    by.set(sys, cur);
  };
  for (const step of s.rail) {
    if (step.step === "model")
      for (const t of step.tools) {
        if (t.kind === "builtin") continue;
        const missing = access?.missing.some((m) => m.function === t.name);
        if (t.kind === "pattern") (access?.visible ?? []).filter((f) => f.startsWith(t.name.slice(0, -1))).forEach((f) => add(f, access?.read.includes(f) ? "read" : "change"));
        else add(t.name, missing ? "missing" : access?.read.includes(t.name) ? "read" : "change");
      }
    if (step.step === "executing" && !step.builtin) add(step.function, "change");
  }
  return [...by.values()];
}

export function Crew({
  agent,
  topo,
  nodes,
  access = [],
  live,
  selected,
  onNode,
  onStage,
}: {
  agent: AgentRow;
  topo: Topology;
  nodes?: Nodes;
  access?: ScenarioAccess[];
  live?: Live;
  selected?: string;
  onNode?: (name: string) => void;
  onStage?: (id: string) => void;
}) {
  const t = useT();
  const c = t.crew;
  const box = useRef<HTMLDivElement>(null);
  const [paths, setPaths] = useState<{ id: string; d: string; hue: Hue; on: boolean }[]>([]);

  const scenarios = [...topo.scenarios].sort((a, b) => order(a) - order(b));
  const counter = (n: string) => nodes?.scenarios.find((s) => s.scenario === n);
  const working = scenarios.filter((s) => (counter(s.name)?.running ?? 0) > 0).length;

  // lines: from the bottom of the root to the top of each scenario card, an elbow with rounded corners
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const draw = () => {
      const base = el.getBoundingClientRect();
      const root = el.querySelector<HTMLElement>("[data-crew-root]");
      if (!root) return;
      const r = root.getBoundingClientRect();
      const x0 = r.left + r.width / 2 - base.left;
      const y0 = r.bottom - base.top;
      const out: typeof paths = [];
      el.querySelectorAll<HTMLElement>("[data-crew-child]").forEach((ch) => {
        const b = ch.getBoundingClientRect();
        const x1 = b.left + b.width / 2 - base.left;
        const y1 = b.top - base.top;
        // a child in a lower row: the line runs down the side of the row above
        const mid = y0 + Math.min(28, (y1 - y0) / 2);
        const rad = Math.min(10, Math.abs(x1 - x0) / 2, (y1 - mid) / 2);
        const dir = Math.sign(x1 - x0);
        const d =
          Math.abs(x1 - x0) < 1
            ? `M${x0} ${y0} V${y1}`
            : `M${x0} ${y0} V${mid - rad} Q${x0} ${mid} ${x0 + dir * rad} ${mid} H${x1 - dir * rad} Q${x1} ${mid} ${x1} ${mid + rad} V${y1}`;
        out.push({ id: ch.dataset.crewChild!, d, hue: ch.dataset.hue as Hue, on: ch.dataset.on === "1" });
      });
      setPaths(out);
    };
    draw();
    const ro = new ResizeObserver(draw);
    ro.observe(el);
    return () => ro.disconnect();
  }, [topo, nodes]);

  const stages = topo.object?.stages ?? [];
  return (
    <div className="crew">
      <div className="mb-5 flex flex-wrap items-center gap-x-3 gap-y-2">
        {stages.length > 0 && (
          <ol className="flex min-w-0 flex-wrap items-center gap-1 text-[13px]">
            {stages.map((s, i) => (
              <li key={s.id} className="flex items-center gap-1">
                {i > 0 && <span className="text-border">—</span>}
                <button type="button" onClick={() => onStage?.(s.id)} className="rounded-md px-1.5 py-0.5 hover:bg-accent">
                  <span className="text-muted-foreground">{s.title}</span> <span className="tabular-nums font-medium">{nodes?.stages.find((x) => x.id === s.id)?.objects ?? 0}</span>
                </button>
              </li>
            ))}
          </ol>
        )}
        <span className="ml-auto flex items-center gap-3 text-[13px]">
          {working > 0 && <span className="text-info">{c.working(working)}</span>}
          <span className="text-faint">{c.scenarios(scenarios.length)}</span>
        </span>
      </div>

      <div ref={box} className="relative">
        <svg className="pointer-events-none absolute inset-0 hidden h-full w-full overflow-visible md:block" aria-hidden>
          {paths.map((p) => (
            <g key={p.id} style={{ "--hue": `var(--crew-${p.hue})` } as CSSProperties}>
              <path d={p.d} className={cn("crew-line", p.on && "crew-line-on")} />
              {p.on && <circle r="3" className="crew-pulse" style={{ offsetPath: `path("${p.d}")` } as CSSProperties} />}
            </g>
          ))}
        </svg>

        <div className="flex justify-center">
          <div data-crew-root className="w-full md:w-72">
            <Card
              hue="graphite"
              icon={<Cube name={agent.name} color={agent.color} state={agent.state} size={26} />}
              title={agent.alias || agent.name}
              sub={`${topo.version} · ${t.agentsView.modes[agent.mode || "shadow"] ?? ""}`}
              status={agent.state === "working" ? "working" : agent.state === "waiting" ? "waiting" : agent.state === "broken" ? "failed" : "idle"}
              doing={agent.now?.label ?? (agent.state === "waiting" ? c.waitsYou(agent.open?.waiting ?? 0) : c.resting)}
              bar={{ value: agent.open?.running ?? 0, max: 10, label: c.concurrent(agent.open?.running ?? 0, 10) }}
              foot={
                live?.calling ? (
                  <Handoff to={label(topo, live.calling.scenario)} what={live.calling.system} />
                ) : undefined
              }
            />
          </div>
        </div>

        <ul className="mt-6 grid gap-x-4 gap-y-6 md:mt-14 md:grid-cols-[repeat(auto-fit,minmax(15rem,1fr))]">
          {scenarios.map((s, i) => {
            const n = counter(s.name);
            const l = live?.scenarios[s.name];
            const hue = HUES[i % HUES.length];
            const running = (n?.running ?? 0) > 0;
            const waiting = (n?.waiting ?? 0) > 0;
            const systems = systemsOf(s, access.find((a) => a.scenario === s.name));
            const max = s.rail.find((x) => x.step === "model");
            const maxSteps = max && "max_steps" in max ? (max.max_steps ?? 0) : 0;
            return (
              <li key={s.name} className="crew-branch relative min-w-0 pl-5 md:pl-0" style={{ "--hue": `var(--crew-${hue})` } as CSSProperties}>
                <div data-crew-child={s.name} data-hue={hue} data-on={running ? "1" : "0"}>
                  <Card
                    hue={hue}
                    selected={selected === s.name}
                    onClick={() => onNode?.(s.name)}
                    icon={s.kind === "transition" ? <Hand size={14} /> : <Pixels seed={s.name} />}
                    title={s.label || s.name}
                    sub={sub(s, t)}
                    status={running ? "working" : waiting ? "waiting" : (n?.day_failed ?? 0) > 0 && !n?.day_runs ? "failed" : "idle"}
                    doing={running ? (l?.doing ?? c.running) : waiting ? c.waitsYou(n!.waiting) : n?.last_run_at ? t.agentsView.lastRun(ago(n.last_run_at, t)) : c.never}
                    bar={running && maxSteps ? { value: l?.step ?? 1, max: maxSteps, label: c.step(l?.step ?? 1, maxSteps) } : { value: 0, max: 1, label: c.day(n?.day_runs ?? 0, n?.day_failed ?? 0) }}
                    foot={l?.handoff ? <Handoff to={l.handoff.to} what={l.handoff.what} /> : undefined}
                  />
                </div>
                {systems.length > 0 && (
                  <ul className="crew-sub mt-2 ml-4 space-y-2 border-l pl-4">
                    {systems.map((sys) => {
                      const on = live?.calling?.scenario === s.name && live.calling.system === sys.name;
                      return (
                        <li key={sys.name} className={cn("crew-elbow relative", on && "crew-elbow-on")}>
                          <Card
                            hue={hue}
                            small
                            icon={<Pixels seed={sys.name} />}
                            title={sys.name}
                            status={on ? "working" : sys.state === "missing" ? "missing" : "idle"}
                            doing={sys.functions.join(", ")}
                            tag={t.crew.access[sys.state]}
                          />
                        </li>
                      );
                    })}
                  </ul>
                )}
              </li>
            );
          })}
        </ul>
      </div>
    </div>
  );
}

function ago(iso: string, t: ReturnType<typeof useT>) {
  const m = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 60000));
  const a = t.agentsView.ago;
  return m < 1 ? a.now : m < 60 ? a.min(m) : m < 1440 ? a.h(Math.round(m / 60)) : a.d(Math.round(m / 1440));
}
const order = (s: TopoScenario) => (s.kind === "scenario" ? 0 : s.kind === "object_action" ? 1 : 2);
const label = (topo: Topology, name: string) => topo.scenarios.find((s) => s.name === name)?.label ?? name;
function sub(s: TopoScenario, t: ReturnType<typeof useT>) {
  if (s.kind === "transition") return t.crew.transition;
  const tr = s.triggers[0];
  if (!tr) return s.kind === "object_action" ? t.agentPage.trigger.object : t.agentPage.trigger.call;
  const kind = t.agentPage.trigger[tr.type as keyof typeof t.agentPage.trigger] ?? tr.type;
  return tr.schedule ? `${kind} · ${tr.schedule}` : tr.source ? `${kind} · ${tr.source}` : kind;
}

type Status = "working" | "waiting" | "idle" | "failed" | "missing";

function Card({
  hue,
  icon,
  title,
  sub,
  status,
  doing,
  bar,
  foot,
  tag,
  small,
  selected,
  onClick,
}: {
  hue: Hue | "graphite";
  icon: ReactNode;
  title: string;
  sub?: string;
  status: Status;
  doing: string;
  bar?: { value: number; max: number; label: string };
  foot?: ReactNode;
  tag?: string;
  small?: boolean;
  selected?: boolean;
  onClick?: () => void;
}) {
  const Tag = onClick ? "button" : "div";
  return (
    <Tag
      type={onClick ? "button" : undefined}
      onClick={onClick}
      className={cn(
        "crew-card relative flex w-full flex-col rounded-[10px] border bg-card text-left shadow-panel transition-[border-color,box-shadow] duration-200",
        small ? "gap-1 px-3 py-2.5" : "gap-2 px-3.5 py-3",
        onClick && "hover:border-foreground/20",
        status === "waiting" && "crew-waiting",
        selected && "border-foreground/35 ring-2 ring-ring/20",
      )}
      style={{ "--hue": hue === "graphite" ? "var(--muted-foreground)" : `var(--crew-${hue})` } as CSSProperties}
    >
      <div className="flex items-start gap-2.5">
        <span className="grid size-7 shrink-0 place-items-center rounded-md border bg-card text-[var(--hue)]">{icon}</span>
        <div className="min-w-0 flex-1">
          <div className={cn("truncate font-medium", small ? "text-[13px]" : "text-[14px]")}>{title}</div>
          {sub && <div className="truncate text-[12px] text-faint">{sub}</div>}
        </div>
        <Chip status={status} compact={small} tag={tag} />
      </div>
      <div key={doing} className={cn("crew-doing truncate text-muted-foreground", small ? "text-[12px]" : "text-[13px]", status === "working" && "text-foreground")}>
        {doing}
      </div>
      {bar && (
        <div className="flex items-center gap-2.5">
          <span className="h-1 flex-1 overflow-hidden rounded-full bg-muted">
            <span className="crew-bar block h-full rounded-full bg-[var(--hue)]" style={{ transform: `scaleX(${Math.max(0.02, Math.min(1, bar.value / bar.max))})` }} />
          </span>
          <span className="shrink-0 text-[12px] text-faint tabular-nums">{bar.label}</span>
        </div>
      )}
      {foot}
    </Tag>
  );
}

function Chip({ status, compact, tag }: { status: Status; compact?: boolean; tag?: string }) {
  const t = useT();
  const c = t.crew;
  if (status === "working")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-info/10 px-1.5 py-0.5 text-[12px] text-info">
        <span className="crew-spin size-3 rounded-full border-[1.5px] border-current border-r-transparent" />
        {!compact && c.status.working}
      </span>
    );
  if (status === "waiting")
    return <span className="shrink-0 rounded-md bg-warning/15 px-1.5 py-0.5 text-[12px] text-warning">{c.status.waiting}</span>;
  if (status === "failed")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-destructive/10 px-1.5 py-0.5 text-[12px] text-destructive">
        <CircleAlert size={12} /> {!compact && c.status.failed}
      </span>
    );
  if (status === "missing")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-destructive/10 px-1.5 py-0.5 text-[12px] text-destructive">
        <CircleAlert size={12} /> {tag}
      </span>
    );
  if (tag)
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-muted px-1.5 py-0.5 text-[12px] text-muted-foreground">
        <Check size={12} /> {tag}
      </span>
    );
  return (
    <span className="flex shrink-0 items-center gap-1.5 rounded-md bg-muted px-1.5 py-0.5 text-[12px] text-muted-foreground">
      <span className="size-1.5 rounded-full bg-current" />
      {!compact && c.status.idle}
    </span>
  );
}

function Handoff({ to, what }: { to: string; what: string }) {
  return (
    <div key={to + what} className="crew-doing flex min-w-0 items-center gap-1.5 border-t pt-2 text-[12px]">
      <CornerDownRight size={13} className="shrink-0 text-faint" />
      <span className="shrink-0 font-medium">{to}</span>
      <span className="truncate text-faint">{what}</span>
    </div>
  );
}

// a small glyph of dots, one pattern per name: tells cards apart without words, in the card's hue
function Pixels({ seed }: { seed: string }) {
  let h = 2166136261;
  for (const ch of seed) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0;
  const cells = Array.from({ length: 9 }, (_, i) => ((h >> i) & 1) === 1 || i === 4);
  return (
    <svg viewBox="0 0 12 12" width="14" height="14" aria-hidden>
      {cells.map((on, i) => (on ? <rect key={i} x={(i % 3) * 4 + 0.6} y={Math.floor(i / 3) * 4 + 0.6} width="2.8" height="2.8" rx="0.8" fill="currentColor" opacity={i % 2 ? 0.55 : 1} /> : null))}
    </svg>
  );
}
