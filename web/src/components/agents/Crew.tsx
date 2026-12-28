import { Check, CircleAlert, CornerDownRight, Hand } from "lucide-react";
import * as PopoverPrimitive from "@radix-ui/react-popover";
import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Popover, PopoverContent } from "../arc/popover/popover";
import { Collapse } from "../blocks/Collapse";
import { Shimmer } from "../blocks/Shimmer";
import { Cube } from "./Cube";
import { Peek, stepBar } from "./Peek";
import type { Nodes, ScenarioAccess, Topology, TopoScenario } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";
import "./crew.css";

// The overview of an agent as one live tree (spec 012, story 3; the look after affectUI agent-crew, our own
// code): the agent on top, its scenarios under it, the systems each scenario reaches under that. Every
// card says what it does right now; a card that waits for a person turns amber. Lines stay still: only an
// event moves them – a scenario starts, a scenario calls a system – and then a light runs down the line once
// and the card it reaches lights up from that side. Lines are measured from the cards, so the tree reflows
// with the width; on a narrow screen every level hangs off a line on the left.

export type Live = {
  // the freshest running run of a scenario, as GET /v1/agents/{name} gives it (nodes.scenarios[].live):
  // doing – words of the journal (a function, else a step of the machine); step of max_steps; elapsed –
  // seconds; cost – what it spent so far; call – its last call of a function
  scenarios: Record<string, { run_id?: string; doing?: string; step?: number; elapsed?: number; cost?: number; call?: { system: string; function: string } | null }>;
};

const HUES = ["violet", "sky", "green", "amber", "rose", "teal", "orchid"] as const;
type Hue = (typeof HUES)[number] | "graphite";
const ROOT = "@root";
const hueVar = (h: Hue) => (h === "graphite" ? "var(--muted-foreground)" : `var(--crew-${h})`);

type System = { name: string; functions: string[]; missing: string[]; state: "read" | "change" | "missing" | "builtin" };

// the systems a scenario reaches: functions grouped by the part before the dot
function systemsOf(s: TopoScenario, access?: ScenarioAccess): System[] {
  const by = new Map<string, System>();
  const add = (fn: string, state: System["state"]) => {
    const sys = fn.startsWith("@") ? "core" : fn.split(".")[0];
    const cur = by.get(sys) ?? { name: sys, functions: [], missing: [], state };
    const rank = { missing: 3, change: 2, read: 1, builtin: 0 };
    if (rank[state] > rank[cur.state]) cur.state = state;
    const short = fn.startsWith("@") ? fn : fn.slice(sys.length + 1);
    if (!cur.functions.includes(short)) cur.functions.push(short);
    if (state === "missing" && !cur.missing.includes(short)) cur.missing.push(short);
    by.set(sys, cur);
  };
  for (const step of s.rail) {
    if (step.step === "model" || step.step === "preparing")
      for (const t of step.tools ?? []) {
        if (t.kind === "builtin") continue;
        const missing = access?.missing.some((m) => m.function === t.name);
        if (t.kind === "pattern") (access?.visible ?? []).filter((f) => f.startsWith(t.name.slice(0, -1))).forEach((f) => add(f, access?.read.includes(f) ? "read" : "change"));
        else add(t.name, missing ? "missing" : access?.read.includes(t.name) ? "read" : "change");
      }
    if (step.step === "executing" && !step.builtin) add(step.function, access?.missing.some((m) => m.function === step.function) ? "missing" : "change");
  }
  return [...by.values()];
}

const reduced = () => document.documentElement.classList.contains("reduce-motion") || window.matchMedia("(prefers-reduced-motion: reduce)").matches;

type Link = { id: string; d: string; hue: Hue; from: Hue; on: boolean; dot: [number, number]; side: "top" | "left" };
type Light = { key: number; link: string; to: string };

export function Crew({
  agent,
  topo,
  nodes,
  access = [],
  live,
  waits = [],
  selected,
  column = false,
  onNode,
  onJournal,
  onStopRun,
  onDecide,
}: {
  // one column on a wide screen too: the tree stands in a side panel, not on a page
  column?: boolean;
  // the journal of the agent, of one scenario, of one run
  onJournal?: (scenario?: string, run?: string) => void;
  onStopRun?: (run: string) => void;
  // a wait is decided where it is decided now: its object (FR-022)
  onDecide?: (w: WaitRow) => void;
  agent: AgentRow;
  topo: Topology;
  nodes?: Nodes;
  access?: ScenarioAccess[];
  live?: Live;
  waits?: WaitRow[];
  selected?: string;
  onNode?: (name: string) => void;
}) {
  const t = useT();
  const c = t.crew;
  const box = useRef<HTMLDivElement>(null);
  const [links, setLinks] = useState<Link[]>([]);
  const [size, setSize] = useState({ w: 0, h: 0 });
  const linksRef = useRef<Link[]>([]);
  const shapeRef = useRef("");
  const [lights, setLights] = useState<Light[]>([]);
  // the card whose popover is open; on a phone the same body comes up as a sheet
  const [peek, setPeek] = useState<string>();
  const narrow = useNarrow();
  const [got, setGot] = useState<Record<string, { n: number; side: Link["side"] }>>({});

  const scenarios = [...topo.scenarios].sort((a, b) => order(a) - order(b));
  // the words of the journal for what a run does: a function as it is, a step of the machine by the dictionary
  const words = (d?: string) => (d ? (c.doingState[d as keyof typeof c.doingState] ?? d) : c.running);
  const counter = (n: string) => nodes?.scenarios.find((s) => s.scenario === n);
  const working = scenarios.filter((s) => (counter(s.name)?.running ?? 0) > 0).length;

  // Lines, measured by offsets and not by getBoundingClientRect: a card that comes in with a transform
  // must not bend them. Wide: the agent hangs its scenarios on elbows from the middle of its bottom edge.
  // Narrow, and from a scenario to its systems: a line down from under the parent's icon, turning into
  // the middle of the child's icon row. Every line starts at a dot on the parent's edge.
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const at = (n: HTMLElement) => {
      let x = 0;
      let y = 0;
      for (let p: HTMLElement | null = n; p && p !== el; p = p.offsetParent as HTMLElement | null) {
        x += p.offsetLeft;
        y += p.offsetTop;
      }
      return { x, y, w: n.offsetWidth, h: n.offsetHeight };
    };
    const draw = () => {
      const wide = !column && el.offsetWidth >= 768;
      const card = new Map<string, HTMLElement>();
      el.querySelectorAll<HTMLElement>("[data-crew-node]").forEach((n) => card.set(n.dataset.crewNode!, n));
      const level = el.querySelector<HTMLElement>("[data-crew-level]");
      const levelTop = level ? at(level).y : 0;
      const out: Link[] = [];
      card.forEach((child, id) => {
        const pid = child.dataset.crewParent;
        const parent = pid ? card.get(pid) : undefined;
        if (!parent || !pid) return;
        const p = at(parent);
        const ch = at(child);
        const hue = (parent.dataset.hue ?? "graphite") as Hue;
        const on = child.dataset.on === "1";
        if (wide && pid === ROOT) {
          const x0 = p.x + p.w / 2;
          const y0 = p.y + p.h;
          const x1 = ch.x + ch.w / 2;
          const y1 = ch.y;
          const mid = Math.round(y0 + (Math.min(levelTop, y1) - y0) / 2);
          const dx = x1 - x0;
          const dir = Math.sign(dx);
          const r1 = Math.max(0, Math.min(10, Math.abs(dx) / 2, (mid - y0) / 2));
          const r2 = Math.max(0, Math.min(10, Math.abs(dx) / 2, (y1 - mid) / 2));
          const d =
            Math.abs(dx) < 1
              ? `M${x0} ${y0}V${y1}`
              : `M${x0} ${y0}V${mid - r1}Q${x0} ${mid} ${x0 + dir * r1} ${mid}H${x1 - dir * r2}Q${x1} ${mid} ${x1} ${mid + r2}V${y1}`;
          out.push({ id: `${pid}>${id}`, d, hue: (child.dataset.hue ?? hue) as Hue, from: hue, on, dot: [x0, y0], side: "top" });
          return;
        }
        const pi = parent.querySelector<HTMLElement>("[data-crew-icon]");
        const ci = child.querySelector<HTMLElement>("[data-crew-icon]");
        const x0 = pi ? at(pi).x + pi.offsetWidth / 2 : p.x + 28;
        const y0 = p.y + p.h;
        const x1 = ch.x;
        const y1 = ci ? at(ci).y + ci.offsetHeight / 2 : ch.y + 24;
        const r = Math.max(0, Math.min(10, (x1 - x0) / 2, (y1 - y0) / 2));
        const d = x1 - x0 < 2 ? `M${x0} ${y0}V${ch.y}` : `M${x0} ${y0}V${y1 - r}Q${x0} ${y1} ${x0 + r} ${y1}H${x1}`;
        out.push({ id: `${pid}>${id}`, d, hue: pid === ROOT ? ((child.dataset.hue ?? hue) as Hue) : hue, from: hue, on, dot: [x0, y0], side: "left" });
      });
      linksRef.current = out;
      // Geometry goes straight into the DOM, in the frame the cards moved in: through React state the
      // lines would land a frame later and trail the cards. State changes only when lines come or go.
      const shape = JSON.stringify(out.map((l) => [l.id, l.hue, l.from, l.on]));
      for (const l of out) {
        el.querySelector(`path[data-link="${CSS.escape(l.id)}"]`)?.setAttribute("d", l.d);
        const dot = el.querySelector(`circle[data-dot="${CSS.escape(l.id.split(">")[0])}"]`);
        dot?.setAttribute("cx", String(l.dot[0]));
        dot?.setAttribute("cy", String(l.dot[1]));
      }
      if (shape !== shapeRef.current) {
        shapeRef.current = shape;
        setLinks(out);
      }
      setSize((s) => (s.w === el.scrollWidth && s.h === el.scrollHeight ? s : { w: el.scrollWidth, h: el.scrollHeight }));
    };
    draw();
    // the box grows with a card that grows; a card that changes alone (its foot opens) is watched too
    const ro = new ResizeObserver(draw);
    ro.observe(el);
    el.querySelectorAll("[data-crew-node]").forEach((n) => ro.observe(n));
    return () => ro.disconnect();
  }, [topo, nodes, access, column]);

  // Events out of the difference of two polls: a new run of a scenario lights the line to it, a new last
  // call the line from it to the system; several events between two polls light once.
  const prev = useRef<Live | undefined>(undefined);
  const seq = useRef(0);
  useEffect(() => {
    const was = prev.current;
    prev.current = live;
    if (!live || !was) return;
    const fire: { link: string; to: string }[] = [];
    for (const [name, now] of Object.entries(live.scenarios)) {
      const before = was.scenarios[name];
      if (!before || (now.run_id && now.run_id !== before.run_id)) fire.push({ link: `${ROOT}>${name}`, to: name });
      const call = now.call;
      if (call && (!before?.call || call.system !== before.call.system || call.function !== before.call.function || now.run_id !== before.run_id))
        fire.push({ link: `${name}>${name}/${call.system}`, to: `${name}/${call.system}` });
    }
    const known = fire.filter((f) => linksRef.current.some((l) => l.id === f.link));
    if (!known.length) return;
    if (reduced()) return;
    setLights((ls) => [...ls.slice(-8), ...known.map((f) => ({ key: ++seq.current, ...f }))]);
  }, [live]);

  const arrive = (l: Light) => {
    const side = linksRef.current.find((x) => x.id === l.link)?.side ?? "top";
    setGot((g) => ({ ...g, [l.to]: { n: (g[l.to]?.n ?? 0) + 1, side } }));
  };
  const done = (l: Light) => setLights((ls) => ls.filter((x) => x.key !== l.key));

  // a dot where lines leave a card, one per parent: all its lines leave from the same point
  const dots = new Map<string, { at: [number, number]; hue: Hue; on: boolean }>();
  for (const l of links) {
    const k = l.id.split(">")[0];
    dots.set(k, { at: l.dot, hue: l.from, on: (dots.get(k)?.on ?? false) || l.on });
  }

  const waiting = scenarios.filter((s) => (counter(s.name)?.waiting ?? 0) > 0).length;
  // The root is the agent at work, not its name again (the page header has that): what goes on now over
  // all scenarios, the runs of the day, and the last thing it handed on. A click leads to what waits.
  const all = nodes?.scenarios ?? [];
  const total = {
    running: all.reduce((a, x) => a + x.running, 0),
    stuck: all.reduce((a, x) => a + x.stuck, 0),
    waiting: all.reduce((a, x) => a + x.waiting, 0),
    runs: all.reduce((a, x) => a + x.day_runs, 0),
    failed: all.reduce((a, x) => a + x.day_failed, 0),
  };
  const busy = Object.entries(live?.scenarios ?? {}).find(([name, x]) => x.doing && (counter(name)?.running ?? 0) > 0);
  const now = busy && ([busy[0], words(busy[1].doing)] as const);
  // the last call of a running scenario, for the foot of the root
  const callingAt = Object.entries(live?.scenarios ?? {}).find(([name, x]) => x.call && (counter(name)?.running ?? 0) > 0);
  const calling = callingAt && ([callingAt[0], callingAt[1].call!.system] as const);
  const statusOf = (s: TopoScenario): Status => {
    const cnt = counter(s.name);
    // as the cube: broken (a run hangs) over waiting for a person over working (FR-010)
    return (cnt?.stuck ?? 0) > 0 ? "failed" : (cnt?.waiting ?? 0) > 0 ? "waiting" : (cnt?.running ?? 0) > 0 ? "working" : "idle";
  };
  const maxOf = (s: TopoScenario) => {
    const m = s.rail.find((x) => x.step === "model");
    return m && "max_steps" in m ? (m.max_steps ?? 0) : 0;
  };
  const iconOf = (s: TopoScenario, busy: boolean) => (s.kind === "transition" ? <Hand size={14} /> : <Pixels seed={s.name} busy={busy} />);
  // what the popover of a scenario says: the run now, what waits, or the last run and the day
  const peekOf = (s: TopoScenario, i: number) => {
    const cnt = counter(s.name);
    const l = live?.scenarios[s.name];
    const running = (cnt?.running ?? 0) > 0;
    return (
      <Peek
        title={s.label || s.name}
        sub={sub(s, t)}
        hue={hueVar(HUES[i % HUES.length])}
        icon={iconOf(s, running)}
        run={
          running
            ? {
                doing: words(l?.doing),
                step: l?.step ?? 1,
                max: maxOf(s),
                elapsed: l?.elapsed,
                cost: l?.cost,
                call: l?.call ? { system: l.call.system, what: l.call.function } : undefined,
              }
            : undefined
        }
        waits={waits.filter((w) => w.agent.name === agent.name && w.scenario === s.name)}
        waiting={cnt?.waiting ?? 0}
        rest={{ last: cnt?.last_run_at ? ago(cnt.last_run_at, t) : c.never, day: c.day(cnt?.day_runs ?? 0, cnt?.day_failed ?? 0) }}
        onJournal={() => onJournal?.(s.name, l?.run_id)}
        onStop={running && l?.run_id && onStopRun ? () => onStopRun(l.run_id!) : undefined}
        onDecide={onDecide}
        onHow={() => {
          setPeek(undefined);
          onNode?.(s.name);
        }}
      />
    );
  };
  const peekIndex = scenarios.findIndex((s) => s.name === peek);
  const lastAt = all.map((x) => x.last_run_at).filter((x): x is string => !!x).sort().at(-1);
  // the root's popover: every run going on (a row opens its scenario), what waits, the day
  const rootPeek = () => (
    <Peek
      title={c.root.title}
      sub={[total.running ? c.root.runs(total.running) : c.resting, total.waiting ? c.root.wait(total.waiting) : ""].filter(Boolean).join(" · ")}
      hue={hueVar("graphite")}
      icon={<Cube name={agent.name} color={agent.color} state={agent.state} size={20} />}
      runs={scenarios.flatMap((s, i) => {
        if (!((counter(s.name)?.running ?? 0) > 0)) return [];
        const l = live?.scenarios[s.name];
        return [{ name: s.name, label: s.label || s.name, doing: words(l?.doing), step: l?.step ?? 1, max: maxOf(s), hue: hueVar(HUES[i % HUES.length]) }];
      })}
      onOpen={(name) => setPeek(name)}
      waits={waits.filter((w) => w.agent.name === agent.name)}
      waiting={total.waiting}
      rest={{ last: lastAt ? ago(lastAt, t) : c.never, day: c.day(total.runs, total.failed) }}
      onJournal={() => onJournal?.()}
      onDecide={onDecide}
    />
  );

  let n = 0; // the order cards come in
  return (
    <div className="crew" data-peek={peek ? "" : undefined}>
      <div className="mb-5 flex flex-wrap items-center gap-x-3 gap-y-1 text-ui">
        {working > 0 && <span className="text-info">{c.working(working)}</span>}
        {waiting > 0 && <span className="text-warning">{c.needYou(waiting)}</span>}
        <span className="text-faint">{c.scenarios(scenarios.length)}</span>
      </div>

      <div ref={box} className="relative">
        <svg className="pointer-events-none absolute top-0 left-0 overflow-visible" width={size.w} height={size.h} aria-hidden>
          {links.map((l) => (
            <path key={l.id} data-link={l.id} d={l.d} pathLength={1} className={cn("crew-line", l.on && "crew-line-on")} style={{ "--hue": hueVar(l.hue) } as CSSProperties} />
          ))}
          {lights.map((l) => {
            const link = linksRef.current.find((x) => x.id === l.link);
            return link ? <Comet key={l.key} d={link.d} hue={link.hue} onArrive={() => arrive(l)} onDone={() => done(l)} /> : null;
          })}
        </svg>

        <div className="flex justify-center">
          <div className={cn("w-full", !column && "md:w-72")}>
            <Popover open={!narrow && peek === ROOT} onOpenChange={(o) => !o && setPeek(undefined)}>
            <PopoverPrimitive.Anchor asChild>
            <div>
            <Card
              node={ROOT}
              order={n++}
              got={got[ROOT]}
              hue="graphite"
              icon={<Cube name={agent.name} color={agent.color} state={agent.state} size={26} />}
              title={c.root.title}
              sub={[total.running ? c.root.runs(total.running) : c.resting, total.stuck ? c.stuck(total.stuck) : "", total.waiting ? c.root.wait(total.waiting) : ""].filter(Boolean).join(" · ")}
              status={agent.state === "broken" || total.stuck ? "failed" : total.waiting ? "waiting" : total.running ? "working" : "idle"}
              doing={now ? `${label(topo, now[0])}: ${now[1]}` : (agent.now?.label ?? c.root.quiet)}
              bar={{ value: total.running, max: 10, quiet: true, label: c.day(total.runs, total.failed) }}
              peeked={peek === ROOT}
              selected={peek === ROOT}
              onClick={() => setPeek((p) => (p === ROOT ? undefined : ROOT))}
              foot={calling ? <Handoff to={label(topo, calling[0])} what={calling[1]} /> : undefined}
            />
            </div>
            </PopoverPrimitive.Anchor>
            <PopoverContent
              side="bottom"
              align="center"
              sideOffset={10}
              className="w-[21rem]"
              onOpenAutoFocus={(e) => e.preventDefault()}
              onInteractOutside={(e) => (e.target as Element | null)?.closest?.(`[data-crew-node="${ROOT}"]`) && e.preventDefault()}
            >
              {rootPeek()}
              <PopoverPrimitive.Arrow width={14} height={7} className="fill-[var(--arc-surface-raised)]" />
            </PopoverContent>
            </Popover>
          </div>
        </div>

        <ul data-crew-level className={cn("grid", column ? "mt-8 gap-y-8" : "mt-14 gap-y-14 md:mt-20 md:flex md:flex-wrap md:justify-center md:gap-x-4")}>
          {scenarios.map((s, i) => {
            const cnt = counter(s.name);
            const l = live?.scenarios[s.name];
            const hue = HUES[i % HUES.length];
            const running = (cnt?.running ?? 0) > 0;
            const systems = systemsOf(s, access.find((a) => a.scenario === s.name));
            const maxSteps = maxOf(s);
            return (
              <li key={s.name} className={cn("relative min-w-0", column ? "pl-8" : "pl-11 md:max-w-[18rem] md:flex-[1_1_12rem] md:pl-0")}>
                <Popover open={!narrow && peek === s.name} onOpenChange={(o) => !o && setPeek(undefined)}>
                <PopoverPrimitive.Anchor asChild>
                <div>
                <Card
                  node={s.name}
                  parent={ROOT}
                  on={running}
                  order={n++}
                  got={got[s.name]}
                  hue={hue}
                  selected={selected === s.name || peek === s.name}
                  peeked={peek === s.name}
                  onClick={() => setPeek((p) => (p === s.name ? undefined : s.name))}
                  icon={iconOf(s, running)}
                  title={s.label || s.name}
                  sub={sub(s, t)}
                  status={statusOf(s)}
                  doing={(cnt?.stuck ?? 0) > 0 ? c.stuck(cnt!.stuck) : (cnt?.waiting ?? 0) > 0 ? c.waitsYou(cnt!.waiting) : running ? words(l?.doing) : (cnt?.waiting ?? 0) > 0 ? c.waitsYou(cnt!.waiting) : cnt?.last_run_at ? t.agentsView.lastRun(ago(cnt.last_run_at, t)) : c.never}
                  bar={running ? stepBar(l?.step ?? 1, maxSteps, c.step) : { value: 0, max: 1, label: c.day(cnt?.day_runs ?? 0, cnt?.day_failed ?? 0) }}
                  foot={running && l?.call ? <Handoff to={l.call.system} what={l.call.function} /> : undefined}
                />
                </div>
                </PopoverPrimitive.Anchor>
                <PopoverContent
                  side="bottom"
                  align="center"
                  sideOffset={10}
                  className="w-[21rem]"
                  onOpenAutoFocus={(e) => e.preventDefault()}
                  // a click on the card itself toggles it; the popover must not close first and open again
                  onInteractOutside={(e) => (e.target as Element | null)?.closest?.(`[data-crew-node="${CSS.escape(s.name)}"]`) && e.preventDefault()}
                >
                  {peekOf(s, i)}
                  <PopoverPrimitive.Arrow width={14} height={7} className="fill-[var(--arc-surface-raised)]" />
                </PopoverContent>
                </Popover>
                {systems.length > 0 && (
                  <ul className={cn("space-y-2", column ? "mt-4 pl-8" : "mt-12 pl-11")}>
                    {systems.map((sys) => {
                      const id = `${s.name}/${sys.name}`;
                      const on = running && live?.scenarios[s.name]?.call?.system === sys.name;
                      return (
                        <li key={sys.name}>
                          <Card
                            node={id}
                            parent={s.name}
                            on={on}
                            order={n++}
                            got={got[id]}
                            hue={hue}
                            small
                            icon={<Pixels seed={sys.name} busy={on} />}
                            title={sys.name}
                            status={on ? "working" : sys.state === "missing" ? "missing" : "idle"}
                            doing={sys.functions.join(", ")}
                            // one function without access marks the system, but the tag says how many of its functions it is
                            tag={sys.state === "missing" && sys.missing.length < sys.functions.length
                              ? t.crew.missingOf(sys.missing.length, sys.functions.length)
                              : t.crew.access[sys.state]}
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

        <svg className="pointer-events-none absolute top-0 left-0 z-10 overflow-visible" width={size.w} height={size.h} aria-hidden>
          {[...dots].map(([k, d]) => (
            <circle key={k} data-dot={k} cx={d.at[0]} cy={d.at[1]} r="3" className={cn("crew-dot", d.on && "crew-dot-on")} style={{ "--hue": hueVar(d.hue) } as CSSProperties} />
          ))}
        </svg>
      </div>
      {narrow && peek && (peek === ROOT || peekIndex >= 0) && (
        <Sheet onClose={() => setPeek(undefined)}>{peek === ROOT ? rootPeek() : peekOf(scenarios[peekIndex], peekIndex)}</Sheet>
      )}
    </div>
  );
}

// the popover's body on a phone: a sheet from the bottom over a dimmed page
function Sheet({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  useEffect(() => {
    const esc = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", esc);
    return () => window.removeEventListener("keydown", esc);
  }, [onClose]);
  return (
    <>
      <div className="fixed inset-0 z-40 bg-black/30" onClick={onClose} aria-hidden />
      <div role="dialog" className="crew-panel fixed inset-x-0 bottom-0 z-50 max-h-[85dvh] overflow-y-auto rounded-t-2xl border bg-popover p-4 pb-6 shadow-floating">
        <div className="mx-auto mb-3 h-1 w-10 rounded-full bg-border" />
        {children}
      </div>
    </>
  );
}

function useNarrow() {
  const q = "(max-width: 767px)";
  const [narrow, setNarrow] = useState(() => window.matchMedia(q).matches);
  useEffect(() => {
    const m = window.matchMedia(q);
    const on = () => setNarrow(m.matches);
    m.addEventListener("change", on);
    return () => m.removeEventListener("change", on);
  }, []);
  return narrow;
}

// A light that runs down a line once: a few strokes of the same path, the longest faint, the shortest
// bright, all with the head at one point, so it reads as a spark with a tail. Web Animations on
// stroke-dashoffset, no frame loop; the time grows with the length of the line, within bounds.
const TAIL = 46;
const STROKES = 7;
function Comet({ d, hue, onArrive, onDone }: { d: string; hue: Hue; onArrive: () => void; onDone: () => void }) {
  const refs = useRef<(SVGPathElement | null)[]>([]);
  const cb = useRef({ onArrive, onDone });
  cb.current = { onArrive, onDone };
  useEffect(() => {
    const paths = refs.current.filter((p): p is SVGPathElement => !!p);
    if (!paths.length) return;
    const len = paths[0].getTotalLength();
    const ms = Math.max(420, Math.min(760, (len / 160) * 520));
    const runs = paths.map((p, i) => {
      const dash = (TAIL * (STROKES - i)) / STROKES;
      p.style.strokeDasharray = `${dash} ${len + TAIL * 2}`;
      // the head of every stroke goes from just before the start to just past the end
      const off = (head: number) => -(head - dash);
      return p.animate([{ strokeDashoffset: off(-4) }, { strokeDashoffset: off(len + TAIL) }], {
        duration: ms,
        easing: "cubic-bezier(0.45, 0, 0.3, 1)",
        fill: "both",
      });
    });
    // the card lights up as the head reaches it, not when the tail has gone
    const arrive = window.setTimeout(() => cb.current.onArrive(), ms * 0.8);
    runs[0].onfinish = () => cb.current.onDone();
    return () => {
      window.clearTimeout(arrive);
      runs.forEach((r) => r.cancel());
    };
  }, [d]);
  return (
    <g className="crew-light" style={{ "--hue": hueVar(hue) } as CSSProperties}>
      {Array.from({ length: STROKES }, (_, i) => (
        <path key={i} ref={(p) => void (refs.current[i] = p)} d={d} />
      ))}
    </g>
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
  node,
  parent,
  on,
  order,
  got,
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
  peeked,
  onClick,
}: {
  node: string;
  parent?: string;
  on?: boolean;
  order: number;
  got?: { n: number; side: "top" | "left" };
  hue: Hue;
  icon: ReactNode;
  title: string;
  sub?: string;
  status: Status;
  doing: string;
  // quiet: the track shows only while the value is above zero
  bar?: { value: number; max: number; label: string; quiet?: boolean };
  foot?: ReactNode;
  tag?: string;
  small?: boolean;
  selected?: boolean;
  peeked?: boolean;
  onClick?: () => void;
}) {
  const Tag = onClick ? "button" : "div";
  // the foot opens and closes with the height, and keeps its last words while it closes
  const lastFoot = useRef(foot);
  if (foot) lastFoot.current = foot;
  // The foot hangs into the gap under the card: the card gives back as much margin as the foot takes,
  // so the rows below stay where they are and only the lines move. Set in the frame the height changes.
  const self = useRef<HTMLElement>(null);
  const footBox = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const f = footBox.current;
    const card = self.current;
    if (!f || !card) return;
    const fit = () => void (card.style.marginBottom = `${-parseFloat(getComputedStyle(f).height)}px`);
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(f);
    return () => ro.disconnect();
  }, []);
  return (
    <Tag
      ref={self as never}
      type={onClick ? "button" : undefined}
      onClick={onClick}
      data-crew-node={node}
      data-crew-parent={parent}
      data-hue={hue}
      data-on={on ? "1" : "0"}
      data-peeked={peeked || undefined}
      className={cn(
        "crew-card relative flex w-full flex-col rounded-[10px] border bg-card text-left shadow-panel transition-[border-color,box-shadow,filter] duration-200",
        small ? "gap-1 px-3 py-2.5" : "gap-2 px-3.5 py-3",
        onClick && "hover:border-foreground/20",
        status === "waiting" && "crew-waiting",
        selected && "border-foreground/35 ring-2 ring-ring/20",
      )}
      style={{ "--hue": hueVar(hue), animationDelay: `${Math.min(order, 12) * 35}ms` } as CSSProperties}
    >
      {got && <Got key={got.n} side={got.side} />}
      <div className="relative flex items-start gap-2.5">
        <span data-crew-icon className="grid size-7 shrink-0 place-items-center rounded-md border bg-card text-[var(--hue)]">
          {icon}
        </span>
        <div className="min-w-0 flex-1">
          <div className={cn("truncate font-medium", small ? "text-ui" : "text-item")}>{title}</div>
          {sub && <div className="truncate text-small text-faint">{sub}</div>}
        </div>
        <Chip status={status} compact={small} tag={tag} />
      </div>
      <div key={doing} className={cn("crew-doing relative truncate text-muted-foreground", small ? "text-small" : "text-ui", status === "working" && "text-foreground")}>
        <Shimmer active={status === "working" && !small}>{doing}</Shimmer>
      </div>
      {bar && (
        <div className="relative flex items-center gap-2.5">
          <span className={cn("h-1 flex-1 overflow-hidden rounded-full bg-muted transition-opacity duration-300", bar.quiet && !bar.value && "opacity-0")}>
            <span className="crew-bar block h-full rounded-full bg-[var(--hue)]" style={{ transform: `scaleX(${Math.max(0.02, Math.min(1, bar.value / bar.max))})` }} />
          </span>
          <span className="shrink-0 text-small text-faint tabular-nums">{bar.label}</span>
        </div>
      )}
      {!small && (
        <div ref={footBox} className="relative -mt-2">
          <Collapse open={!!foot}>
            <div className="pt-2">{foot ?? lastFoot.current}</div>
          </Collapse>
        </div>
      )}
    </Tag>
  );
}

// The card takes a light that came down its line: a soft glow of its hue rises from the side it came in
// and fades. Transform and opacity only.
function Got({ side }: { side: "top" | "left" }) {
  return (
    <span className="pointer-events-none absolute inset-0 overflow-hidden rounded-[inherit]" aria-hidden>
      <span className={cn("crew-got absolute", side === "top" ? "crew-got-top" : "crew-got-left")} />
    </span>
  );
}

function Chip({ status, compact, tag }: { status: Status; compact?: boolean; tag?: string }) {
  const t = useT();
  const c = t.crew;
  if (status === "working")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-info/10 px-1.5 py-0.5 text-small text-info">
        <span className="crew-spin size-3 rounded-full border-[1.5px] border-current border-r-transparent" />
        {!compact && c.status.working}
      </span>
    );
  if (status === "waiting")
    return <span className="shrink-0 rounded-md bg-warning/15 px-1.5 py-0.5 text-small text-warning">{c.status.waiting}</span>;
  if (status === "failed")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-destructive/10 px-1.5 py-0.5 text-small text-destructive">
        <CircleAlert size={12} /> {!compact && c.status.failed}
      </span>
    );
  if (status === "missing")
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-destructive/10 px-1.5 py-0.5 text-small text-destructive">
        <CircleAlert size={12} /> {tag}
      </span>
    );
  if (tag)
    return (
      <span className="flex shrink-0 items-center gap-1 rounded-md bg-muted px-1.5 py-0.5 text-small text-muted-foreground">
        <Check size={12} /> {tag}
      </span>
    );
  return (
    <span className="flex shrink-0 items-center gap-1.5 rounded-md bg-muted px-1.5 py-0.5 text-small text-muted-foreground">
      <span className="size-1.5 rounded-full bg-current" />
      {!compact && c.status.idle}
    </span>
  );
}

function Handoff({ to, what }: { to: string; what: string }) {
  return (
    <div key={to + what} className="crew-doing flex min-w-0 items-center gap-1.5 border-t pt-2 text-small">
      <CornerDownRight size={13} className="shrink-0 text-faint" />
      <span className="shrink-0 font-medium">{to}</span>
      <span className="truncate text-faint">{what}</span>
    </div>
  );
}

// A small glyph of dots, one pattern per name: tells cards apart without words, in the card's hue. While
// the card works, the dots blink in a wave from the top left corner, and the empty cells show faintly.
const WAVE = [0, 120, 240, 120, 240, 360, 240, 360, 480];
function Pixels({ seed, busy }: { seed: string; busy?: boolean }) {
  let h = 2166136261;
  for (const ch of seed) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0;
  const cells = Array.from({ length: 9 }, (_, i) => ((h >> i) & 1) === 1 || i === 4);
  return (
    <svg viewBox="0 0 12 12" width="14" height="14" aria-hidden className={cn("crew-px", busy && "crew-px-busy")}>
      {cells.map((on, i) => (
        <rect
          key={i}
          x={(i % 3) * 4 + 0.6}
          y={Math.floor(i / 3) * 4 + 0.6}
          width="2.8"
          height="2.8"
          rx="0.8"
          fill="currentColor"
          data-on={on || undefined}
          style={{ "--o": on ? (i % 2 ? 0.55 : 1) : 0, animationDelay: `${WAVE[i]}ms` } as CSSProperties}
        />
      ))}
    </svg>
  );
}
