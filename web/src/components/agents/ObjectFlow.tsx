import { useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import type { FlowPeriod, FlowStats, Nodes, Topology } from "./topo-data";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";
import "./flow.css";

// The life of the object of an agent (spec 012, story 3, tab Objects), two views over one choice of
// stage. The state machine: every stage of the package a card with the objects on it, every transition a
// line with how often it was taken in the period – the next stage straight on, a way back as a loop over
// the top, a jump ahead as a loop under. The funnel: how many objects reached each stage, and where they
// stopped. The look after affectUI agent-state-machine and guardrail-funnel, our own code.

type Stage = { id: string; title: string; gone?: boolean };
type Edge = { scenario: string; from: number; to: number; label: string; count: number; running: number; waiting: number };
type Box = { x: number; y: number; w: number; h: number };

const CARD_W = 172;
const CARD_H = 60;
const LANE = 16;

export function ObjectFlow({
  topo,
  nodes,
  stats,
  onPeriod,
  stage,
  onStage,
}: {
  topo: Topology;
  nodes?: Nodes;
  stats?: FlowStats;
  onPeriod?: (p: FlowPeriod) => void;
  stage?: string;
  onStage: (s?: string) => void;
}) {
  const t = useT();
  const f = t.agentUi.flow;
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setWidth(el.clientWidth));
    ro.observe(el);
    setWidth(el.clientWidth);
    return () => ro.disconnect();
  }, []);

  const object = topo.object!;
  const stages: Stage[] = [
    ...object.stages,
    ...(nodes?.stages ?? []).filter((s) => s.id && s.objects > 0 && !object.stages.some((x) => x.id === s.id)).map((s) => ({ id: s.id, title: s.id, gone: true })),
  ];
  const index = (id: string) => stages.findIndex((s) => s.id === id);
  const objects = (id: string) => nodes?.stages.find((s) => s.id === id)?.objects ?? 0;
  const node = (sc: string) => nodes?.scenarios.find((s) => s.scenario === sc);
  const edges: Edge[] = object.transitions
    .map((tr) => ({
      scenario: tr.scenario,
      from: index(tr.from),
      to: index(tr.to),
      label: tr.label ?? tr.scenario,
      count: stats?.transitions.find((x) => x.scenario === tr.scenario)?.count ?? 0,
      running: node(tr.scenario)?.running ?? 0,
      waiting: node(tr.scenario)?.waiting ?? 0,
    }))
    .filter((e) => e.from >= 0 && e.to >= 0);

  const live = stages.filter((s) => !s.gone);
  const wide = width > 0 && live.length * CARD_W + (live.length - 1) * 56 <= width;
  const g = wide ? layoutRow(stages, edges, width) : layoutColumn(stages, edges, width);

  return (
    <div className="flow grid gap-6">
      <div ref={box} className="relative" style={{ height: g.height }}>
        <svg className="pointer-events-none absolute inset-0 overflow-visible" width={width} height={g.height} aria-hidden>
          {g.paths.map((p) => (
            <g key={p.edge.scenario} className={cn("flow-edge", !p.edge.count && !p.edge.running && "flow-edge-never", p.edge.running > 0 && "flow-edge-now", stage && "flow-dim")}>
              <path d={p.d} pathLength={1} className="flow-line" />
              <path d={p.head} className="flow-head" />
            </g>
          ))}
        </svg>
        {stages.map((s, i) => {
          const b = g.cards[i];
          const n = objects(s.id);
          const waits = edges.filter((e) => e.from === i).reduce((a, e) => a + e.waiting, 0);
          const now = edges.some((e) => e.from === i && e.running > 0);
          return (
            <button
              key={s.id}
              type="button"
              onClick={() => onStage(stage === s.id ? undefined : s.id)}
              aria-pressed={stage === s.id}
              data-now={now || undefined}
              className={cn(
                "flow-card absolute grid content-center gap-1 rounded-[10px] border bg-card px-3 text-left shadow-panel transition-[opacity,box-shadow,border-color] duration-200 hover:border-foreground/25",
                stage === s.id && "border-foreground/40 ring-2 ring-ring/15",
                stage && stage !== s.id && "opacity-50",
                s.gone && "border-dashed shadow-none",
                waits > 0 && "flow-ask",
              )}
              style={{ left: b.x, top: b.y, width: b.w, height: b.h, animationDelay: `${i * 50}ms` } as CSSProperties}
            >
              <span className={cn("truncate text-[13px] font-medium", s.gone && "font-mono font-normal text-muted-foreground")}>{s.title}</span>
              <span className="flex min-w-0 items-center gap-2 text-[11.5px] whitespace-nowrap tabular-nums">
                <span className="shrink-0 text-muted-foreground">{f.objects(n)}</span>
                {waits > 0 && <span className="text-warning">{f.waiting(waits)}</span>}
                {s.gone && <span className="truncate text-faint">{f.dropped}</span>}
              </span>
            </button>
          );
        })}
        {g.paths.map((p) =>
          p.straight ? (
            <span
              key={`${p.edge.scenario}-label`}
              className={cn("flow-label absolute truncate text-center text-[11.5px]", p.edge.waiting > 0 ? "text-warning" : p.edge.running > 0 ? "text-info" : "text-muted-foreground", stage && "opacity-50")}
              style={{ left: p.straight.x, top: p.straight.y, width: p.straight.w, textAlign: wide ? "center" : "left" }}
              title={p.edge.label}
            >
              {p.edge.label}
            </span>
          ) : null,
        )}
        {g.paths.map((p) => (
          <span
            key={p.edge.scenario}
            title={p.edge.label}
            className={cn(
              "flow-count absolute flex h-[20px] max-w-[11rem] -translate-x-1/2 -translate-y-1/2 items-center gap-1 rounded-full border bg-card px-2 text-[11px] whitespace-nowrap shadow-panel",
              p.edge.running > 0 ? "text-info" : p.edge.waiting > 0 ? "text-warning" : p.edge.count ? "text-muted-foreground" : "text-faint",
              stage && "opacity-50",
            )}
            style={{ left: p.chip[0], top: p.chip[1] }}
          >
            {!p.straight && <span className="truncate">{p.edge.label}</span>}
            <span className="shrink-0 tabular-nums font-medium">
              {p.straight && !wide
                ? p.edge.running || p.edge.waiting || `${p.edge.count}×`
                : p.edge.running > 0
                  ? f.runningShort(p.edge.running)
                  : p.edge.waiting > 0
                    ? f.waitShort(p.edge.waiting)
                    : `${p.edge.count}×`}
            </span>
          </span>
        ))}
      </div>
      {stats && <Funnel stages={object.stages} stats={stats} onPeriod={onPeriod} stage={stage} onStage={onStage} />}
    </div>
  );
}

type Layout = { cards: Box[]; paths: { edge: Edge; d: string; head: string; chip: [number, number]; straight?: { x: number; y: number; w: number } }[]; height: number };

// Wide: the stages in one row in package order, dropped ones after a wider gap. Lines between neighbours
// run straight; the rest take a lane above (back) or under (ahead), shorter spans closer to the cards.
function layoutRow(stages: Stage[], edges: Edge[], width: number): Layout {
  const live = stages.filter((s) => !s.gone).length;
  const gap = Math.max(56, Math.min(170, (width - live * CARD_W) / Math.max(1, live - 1)));
  const total = live * CARD_W + (live - 1) * gap;
  const x0 = Math.max(0, (width - total) / 2);
  const loops = edges.filter((e) => e.to !== e.from + 1);
  const up = loops.filter((e) => e.to < e.from).sort((a, b) => Math.abs(a.to - a.from) - Math.abs(b.to - b.from));
  const down = loops.filter((e) => e.to > e.from).sort((a, b) => Math.abs(a.to - a.from) - Math.abs(b.to - b.from));
  const top = 30 + up.length * LANE + (up.length ? 18 : 0);
  const below = top + CARD_H + 24 + down.length * LANE + (down.length ? 18 : 0);
  // a stage the version dropped stands apart, under the end of the row, without lines
  const cards = stages.map((s, i) => (s.gone ? { x: x0 + total - CARD_W - (i - live) * (CARD_W + 16), y: below + 8, w: CARD_W, h: CARD_H } : { x: x0 + i * (CARD_W + gap), y: top, w: CARD_W, h: CARD_H }));
  const paths: Layout["paths"] = [];
  for (const e of edges) {
    const a = cards[e.from];
    const b = cards[e.to];
    if (e.to === e.from + 1) {
      const y = a.y + a.h / 2;
      const x1 = a.x + a.w;
      const x2 = b.x - 2;
      paths.push({ edge: e, d: `M${x1} ${y}H${x2}`, head: arrow(x2, y, "right"), chip: [(x1 + x2) / 2, y], straight: { x: x1 + 6, y: y - 22, w: x2 - x1 - 12 } });
      continue;
    }
    const back = e.to < e.from;
    const lane = (back ? up : down).indexOf(e);
    const xa = a.x + a.w / 2 + (back ? -14 : 14);
    const xb = b.x + b.w / 2 + (back ? 14 : -14);
    const ya = back ? a.y : a.y + a.h;
    const yb = back ? b.y - 2 : b.y + b.h + 2;
    const yl = back ? a.y - 24 - lane * LANE : a.y + a.h + 24 + lane * LANE;
    const r = 8;
    const s1 = back ? -1 : 1;
    const dx = Math.sign(xb - xa);
    const d = `M${xa} ${ya}V${yl - s1 * r}Q${xa} ${yl} ${xa + dx * r} ${yl}H${xb - dx * r}Q${xb} ${yl} ${xb} ${yl + s1 * r}V${yb}`;
    paths.push({ edge: e, d, head: arrow(xb, yb, back ? "down" : "up"), chip: [(xa + xb) / 2, yl] });
  }
  const gone = stages.length - live;
  return { cards, paths, height: gone ? below + 8 + CARD_H + 4 : below };
}

// Narrow: one column, the next stage under the one before; every other line takes a lane on the right.
function layoutColumn(stages: Stage[], edges: Edge[], width: number): Layout {
  const loops = edges.filter((e) => e.to !== e.from + 1).sort((a, b) => Math.abs(a.to - a.from) - Math.abs(b.to - b.from));
  const lanes = loops.length;
  const w = Math.max(140, width - 28 - lanes * LANE);
  const step = CARD_H + 44;
  const cards = stages.map((s, i) => ({ x: 0, y: i * step + (s.gone ? 12 : 0), w, h: CARD_H - 8 }));
  const paths: Layout["paths"] = [];
  for (const e of edges) {
    const a = cards[e.from];
    const b = cards[e.to];
    if (e.to === e.from + 1) {
      const x = 28;
      const y1 = a.y + a.h;
      const y2 = b.y - 2;
      paths.push({ edge: e, d: `M${x} ${y1}V${y2}`, head: arrow(x, y2, "down"), chip: [x, (y1 + y2) / 2], straight: { x: x + 26, y: (y1 + y2) / 2 - 9, w: w - x - 30 } });
      continue;
    }
    const lane = loops.indexOf(e);
    const xl = w + 14 + lane * LANE;
    const ya = a.y + a.h / 2 + (e.to < e.from ? -6 : 6);
    const yb = b.y + b.h / 2 + (e.to < e.from ? 6 : -6);
    const r = 8;
    const dy = Math.sign(yb - ya);
    const d = `M${w} ${ya}H${xl - r}Q${xl} ${ya} ${xl} ${ya + dy * r}V${yb - dy * r}Q${xl} ${yb} ${xl - r} ${yb}H${w + 2}`;
    paths.push({ edge: e, d, head: arrow(w + 2, yb, "left"), chip: [Math.max(70, xl - 70), (ya + yb) / 2] });
  }
  return { cards, paths, height: stages.length * step - 44 + 16 };
}

function arrow(x: number, y: number, dir: "right" | "left" | "up" | "down") {
  const s = 4.5;
  if (dir === "right") return `M${x} ${y}l${-s * 1.4} ${-s}v${s * 2}z`;
  if (dir === "left") return `M${x} ${y}l${s * 1.4} ${-s}v${s * 2}z`;
  if (dir === "down") return `M${x} ${y}l${-s} ${-s * 1.4}h${s * 2}z`;
  return `M${x} ${y}l${-s} ${s * 1.4}h${s * 2}z`;
}

// ---- the funnel: how many objects reached each stage in the period, where they stopped ----

const PERIODS = ["24h", "7d", "30d"] as const;

function Funnel({
  stages,
  stats,
  onPeriod,
  stage,
  onStage,
}: {
  stages: { id: string; title: string }[];
  stats: FlowStats;
  onPeriod?: (p: FlowPeriod) => void;
  stage?: string;
  onStage: (s?: string) => void;
}) {
  const t = useT();
  const f = t.agentUi.flow;
  // a period not asked yet is asked when chosen or pointed at; the one shown stays until it has come
  const has = (p: FlowPeriod) => p === stats.period || !!stats.periods?.[p];
  const [period, setPeriod] = useState<FlowPeriod>(stats.period);
  const [shownPeriod, setShownPeriod] = useState<FlowPeriod>(stats.period);
  if (shownPeriod !== period && has(period)) setShownPeriod(period);
  const data = (shownPeriod !== stats.period && stats.periods?.[shownPeriod]) || stats;
  const rows = stages.map((s) => ({ ...s, ...(data.stages.find((x) => x.id === s.id) ?? { reached: 0, here: 0, back: 0 }) }));
  const max = Math.max(1, ...rows.map((r) => r.reached));
  const first = rows[0]?.reached || 1;
  const ROW = 44;
  const W = 100; // the bar column in percent
  const half = (n: number) => (Math.max(n / max, 0.02) * W) / 2;
  return (
    <section className="rounded-xl border bg-card p-3 shadow-panel">
      <header className="mb-2 flex items-center gap-3 px-1">
        <span className="text-[13px] font-medium">{f.funnel}</span>
        <span className="text-[12px] text-faint">{f.funnelHint}</span>
        <span role="radiogroup" className="ml-auto flex gap-0.5">
          {PERIODS.map((p) => (
            <button
              key={p}
              type="button"
              role="radio"
              aria-checked={period === p}
              onClick={() => {
                setPeriod(p);
                if (!has(p)) onPeriod?.(p);
              }}
              onPointerEnter={() => !has(p) && onPeriod?.(p)}
              className={cn("h-6 rounded-md px-2 text-[11.5px] font-medium", period === p ? "bg-accent text-foreground" : "text-muted-foreground hover:text-foreground")}
            >
              {f.period[p]}
            </button>
          ))}
        </span>
      </header>
      <div className="relative grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)_4.5rem] sm:grid-cols-[minmax(0,13rem)_minmax(0,1fr)_5rem]" style={{ gridTemplateRows: `repeat(${rows.length}, ${ROW}px)` }}>
        {rows.map((r, i) => (
          <button
            key={r.id}
            type="button"
            onClick={() => onStage(stage === r.id ? undefined : r.id)}
            aria-pressed={stage === r.id}
            className={cn("col-span-3 col-start-1 grid grid-cols-subgrid items-center rounded-lg px-1 text-left transition-colors hover:bg-accent/50", stage === r.id && "bg-accent")}
            style={{ gridRowStart: i + 1 }}
          >
            <span className="grid min-w-0 pr-3">
              <span className="truncate text-[12.5px]">{r.title}</span>
              <span className="truncate text-[11.5px] text-faint">
                {[r.here ? f.here(r.here) : "", r.back ? f.back(r.back) : ""].filter(Boolean).join(" · ") || " "}
              </span>
            </span>
            <span />
            <span className="grid justify-items-end tabular-nums">
              <span className="text-[12.5px] font-medium">{r.reached}</span>
              <span className="text-[11px] text-faint">{Math.round((r.reached / first) * 100)}%</span>
            </span>
          </button>
        ))}
        <svg className="pointer-events-none relative z-10 col-start-2 row-span-full row-start-1 h-full w-full overflow-visible" viewBox={`0 0 ${W} ${rows.length * ROW}`} preserveAspectRatio="none" aria-hidden>
          <path
            className="flow-taper"
            d={
              rows.map((r, i) => `${i ? "L" : "M"}${W / 2 - half(r.reached)} ${i * ROW + ROW / 2}`).join("") +
              rows
                .slice()
                .reverse()
                .map((r, i) => `L${W / 2 + half(r.reached)} ${(rows.length - 1 - i) * ROW + ROW / 2}`)
                .join("") +
              "Z"
            }
          />
          {rows.map((r, i) => {
            const h = half(r.reached);
            const keep = half(Math.max(0, r.reached - r.back));
            return (
              <g key={r.id} className="flow-bar" style={{ "--i": i } as CSSProperties}>
                <rect x={W / 2 - h} y={i * ROW + 12} width={h * 2} height={ROW - 24} rx={3} className="flow-bar-stop" vectorEffect="non-scaling-stroke" />
                <rect x={W / 2 - keep} y={i * ROW + 12} width={keep * 2} height={ROW - 24} rx={3} className="flow-bar-core" vectorEffect="non-scaling-stroke" />
              </g>
            );
          })}
        </svg>
      </div>
    </section>
  );
}
