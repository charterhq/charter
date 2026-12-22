import {
  CircleDashed,
  FlaskConical,
  ListChecks,
  MessageCircleQuestion,
  Send,
  ShieldCheck,
  X,
  Zap,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { BriefCard, isEmpty } from "./BriefCard";
import { Boat } from "./Mascot";
import { useT } from "@/i18n";
import type { Field } from "@/lib/api";
import { draft, label, partTitles, question, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";

// The brief drawn as the agent it describes. What starts it and what it reads come in from the left,
// the agent sits in the middle with its limits over it, the people it answers and what it hands them
// go out to the right; the check stands on a shelf below. An empty field is a dashed node that asks its
// question; when the builder fills one, a mark runs down its edge into the agent (or out of it) once.
//
// The package says where each field sits (`x-charter-node` in the state schema, `node` on a field);
// a field without a place goes to the shelf as a plain node.
// An icon by place in the flow; a known field may have its own.
const NODE_ICONS: Record<string, LucideIcon> = { input: Zap, output: Send, check: ListChecks, note: MessageCircleQuestion, limits: ShieldCheck };

type Pt = { x: number; y: number };
type Box = { x: number; y: number; w: number; h: number };
// An edge: the path to draw, and its curve sampled by length so a mark can ride it.
type Curve = { d: string; bare: string; xs: Float32Array; ys: Float32Array; acc: Float32Array; len: number; vis: [number, number]; from: Pt; to: Pt };
type Geometry = {
  w: number;
  h: number;
  stacked: boolean;
  core: number;
  c: Pt;
  ins: Box[];
  outs: Box[];
  inCurves: Curve[];
  outCurves: Curve[];
  limits: Box;
  link: string;
  caption: Box;
};

const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v));
const ease = (t: number) => 0.5 - Math.cos(Math.PI * clamp(t, 0, 1)) / 2;
const f2 = (n: number) => n.toFixed(1);

// A cubic that leaves and enters along the main axis; `lead` runs on under the agent to its centre.
function curve(a: Pt, b: Pt, axis: "x" | "y", leadIn?: Pt, leadOut?: Pt): Curve {
  const k = axis === "x" ? (b.x - a.x) / 2 : (b.y - a.y) / 2;
  const p1 = axis === "x" ? { x: a.x + k, y: a.y } : { x: a.x, y: a.y + k };
  const p2 = axis === "x" ? { x: b.x - k, y: b.y } : { x: b.x, y: b.y - k };
  // The samples run the whole edge, the part under the agent too, so a mark rides into its centre.
  const pts: Pt[] = leadIn ? [leadIn] : [];
  const n = 48;
  for (let i = 0; i <= n; i++) {
    const t = i / n, u = 1 - t;
    pts.push({
      x: u * u * u * a.x + 3 * u * u * t * p1.x + 3 * u * t * t * p2.x + t * t * t * b.x,
      y: u * u * u * a.y + 3 * u * u * t * p1.y + 3 * u * t * t * p2.y + t * t * t * b.y,
    });
  }
  if (leadOut) pts.push(leadOut);
  const xs = new Float32Array(pts.length), ys = new Float32Array(pts.length), acc = new Float32Array(pts.length);
  pts.forEach((p, i) => {
    xs[i] = p.x;
    ys[i] = p.y;
    acc[i] = i ? acc[i - 1] + Math.hypot(p.x - pts[i - 1].x, p.y - pts[i - 1].y) : 0;
  });
  const len = acc[pts.length - 1] || 1;
  const c = `${f2(a.x)} ${f2(a.y)} C${f2(p1.x)} ${f2(p1.y)} ${f2(p2.x)} ${f2(p2.y)} ${f2(b.x)} ${f2(b.y)}`;
  const d = (leadIn ? `M${f2(leadIn.x)} ${f2(leadIn.y)} L` : "M") + c + (leadOut ? ` L${f2(leadOut.x)} ${f2(leadOut.y)}` : "");
  // [start, end] of the visible part along the samples: the trail stays off the agent.
  const vis: [number, number] = [leadIn ? acc[1] : 0, leadOut ? acc[pts.length - 2] : len];
  return { d, bare: "M" + c, xs, ys, acc, len, vis, from: a, to: b };
}

function at(c: Curve, s: number): Pt {
  const v = clamp(s, 0, c.len);
  let lo = 0, hi = c.acc.length - 1;
  while (hi - lo > 1) {
    const m = (lo + hi) >> 1;
    if (c.acc[m] < v) lo = m;
    else hi = m;
  }
  const t = (v - c.acc[lo]) / (c.acc[hi] - c.acc[lo] || 1);
  return { x: c.xs[lo] + (c.xs[hi] - c.xs[lo]) * t, y: c.ys[lo] + (c.ys[hi] - c.ys[lo]) * t };
}

// Everything is placed from the width alone: no measuring of nodes, one layout per width.
function layout(w: number, nIn: number, nOut: number): Geometry {
  const spreadAt = (cs: number) => (i: number, n: number) => (n === 1 ? 0 : (i / (n - 1) - 0.5) * 2 * Math.min(14, 0.16 * cs));
  if (w >= 600) {
    const h = Math.round(clamp(0.44 * w, 330, 390));
    const cw = Math.round(clamp(0.25 * w, 156, 212));
    const cs = Math.round(clamp(0.12 * w, 88, 104));
    const c = { x: Math.round(w / 2), y: Math.round(h / 2 - 2) };
    const ys = (n: number) => {
      const t = Math.min(0.28 * h, 104);
      return Array.from({ length: n }, (_, i) => Math.round(c.y + (n === 1 ? 0 : (i / (n - 1) - 0.5) * 2 * t)));
    };
    const off = spreadAt(cs);
    const ins = ys(nIn).map((y) => ({ x: 1, y: y - 28, w: cw, h: 56 }));
    const outs = ys(nOut).map((y) => ({ x: w - 1 - cw, y: y - 28, w: cw, h: 56 }));
    const lw = Math.min(176, w - 2 * cw - 40);
    const limits = { x: Math.round(c.x - lw / 2), y: Math.round(c.y - cs / 2 - 18 - 30), w: Math.round(lw), h: 30 };
    const cap = Math.min(260, w - 2 * cw - 32);
    return {
      w,
      h,
      stacked: false,
      core: cs,
      c,
      ins,
      outs,
      inCurves: ins.map((b, i) => curve({ x: b.x + b.w, y: b.y + b.h / 2 }, { x: c.x - cs / 2, y: c.y + off(i, nIn) }, "x", undefined, c)),
      outCurves: outs.map((b, i) => curve({ x: c.x + cs / 2, y: c.y + off(i, nOut) }, { x: b.x, y: b.y + b.h / 2 }, "x", c)),
      limits,
      link: `M${c.x + 0.5} ${limits.y + limits.h} V${c.y - cs / 2}`,
      caption: { x: Math.round(c.x - cap / 2), y: c.y + cs / 2 + 10, w: Math.round(cap), h: 40 },
    };
  }
  // Narrow: inputs in a row on top, outputs in a row at the bottom, the edges run down.
  const h = Math.round(clamp(0.72 * w, 340, 390));
  const cs = 84;
  const ch = 60;
  const c = { x: Math.round(w / 2), y: Math.round(h / 2) };
  const row = (n: number, y: number) => {
    const cw = (w - 2 - 8 * (n - 1)) / n;
    return Array.from({ length: n }, (_, i) => ({ x: Math.round(1 + i * (cw + 8)), y, w: Math.round(cw), h: ch }));
  };
  const off = (i: number, n: number) => (n === 1 ? 0 : (i / (n - 1) - 0.5) * 28);
  const ins = row(nIn, 1);
  const outs = row(nOut, h - 1 - ch);
  const side = Math.round(w / 2 - cs / 2 - 14);
  const lw = 76;
  const limits = { x: c.x - cs / 2 - 14 - lw, y: c.y - 15, w: lw, h: 30 };
  return {
    w,
    h,
    stacked: true,
    core: cs,
    c,
    ins,
    outs,
    inCurves: ins.map((b, i) => curve({ x: b.x + b.w / 2, y: b.y + b.h }, { x: c.x + off(i, nIn), y: c.y - cs / 2 }, "y", undefined, c)),
    outCurves: outs.map((b, i) => curve({ x: c.x + off(i, nOut), y: c.y + cs / 2 }, { x: b.x + b.w / 2, y: b.y }, "y", c)),
    limits,
    link: `M${limits.x + limits.w} ${c.y + 0.5} H${c.x - cs / 2}`,
    caption: { x: c.x + cs / 2 + 14, y: c.y - 30, w: side, h: 60 },
  };
}

const reducedMotion = () =>
  document.documentElement.classList.contains("reduce-motion") || window.matchMedia("(prefers-reduced-motion: reduce)").matches;

// panel: the flow stands in the side panel, a phone wide on any screen, so the width of the window says nothing.
export function AgentFlow({ d, panel = false }: { d: Draft; panel?: boolean }) {
  const t = useT();
  const fields = d.fields.filter((f) => !f.readonly_model && f.node !== "none");
  const by = (n: NonNullable<Field["node"]>) => fields.filter((f) => f.node === n);
  // Without a subject there is nothing to draw a flow around: every field stands on the shelf.
  const core = by("subject")[0];
  const flow = !!core;
  const ins = flow ? by("input") : [];
  const limits = flow ? by("limits")[0] : undefined;
  const outs = flow ? by("output") : [];
  const shelf = flow ? [...by("check"), ...fields.filter((f) => !f.node)] : fields.filter((f) => f.node !== "note");
  const notes = by("note");
  const filled = (name?: string) => !!name && !isEmpty(d.brief[name]);
  const running = d.rooms.some((r) => r.running);

  const stage = useRef<HTMLDivElement>(null);
  const [w, setW] = useState(0);
  useLayoutEffect(() => {
    const el = stage.current;
    if (!el) return;
    const set = () => setW(Math.floor(el.clientWidth));
    set();
    const ro = new ResizeObserver(set);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const g = useMemo(() => (w ? layout(w, Math.max(1, ins.length), Math.max(1, outs.length)) : null), [w, ins.length, outs.length]);

  const [open, setOpen] = useState<string>();
  const [hover, setHover] = useState<string>();
  // A second click on the node whose card is open closes the card.
  const toggle = (name: string) => setOpen((o) => (o === name ? undefined : name));
  // The chat pointed at a field ("Записал в бриф" → a field): its card opens.
  const focusN = d.focus?.n ?? 0;
  useEffect(() => {
    if (!focusN || !d.focus) return;
    setOpen(d.focus.field);
    draft.set({ focus: undefined }); // taken: coming back to the flow does not open the card again
  }, [focusN]); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (!open) return;
    const k = (e: KeyboardEvent) => e.key === "Escape" && setOpen(undefined);
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [open]);

  // The mark: one run down one edge when a field is filled, then the loop stops. Attributes are set
  // straight on the SVG nodes – a frame of React per frame of motion would be waste.
  const mark = useRef<SVGGElement>(null);
  const trail = useRef<SVGPathElement>(null);
  const pulse = useRef<SVGRectElement>(null);
  const coreEl = useRef<HTMLDivElement>(null);
  const fresh = d.lastFilled;
  useEffect(() => {
    if (!fresh || !g || !stage.current) return;
    const done = () => draft.set((s) => (s.lastFilled === fresh ? { lastFilled: undefined } : {}));
    const chip = stage.current.querySelector<HTMLElement>(`[data-node="${fresh}"]`);
    const i = ins.findIndex((f) => f.name === fresh);
    const o = outs.findIndex((f) => f.name === fresh);
    const intoCore = i >= 0 || fresh === core?.name || fresh === limits?.name;
    if (reducedMotion()) {
      const timer = setTimeout(done, 1200);
      return () => clearTimeout(timer);
    }
    const path = i >= 0 ? g.inCurves[i] : o >= 0 ? g.outCurves[o] : undefined;
    // Timings as measured on Arc data-flow (.tmp/ui-qa/arc-peek/flow-frames.cjs): a raw dot rides in
    // over 1.75 s on a cosine ease, swells in the agent for 0.55 s and turns into a filled square;
    // a square rides out over 1.85 s and shrinks into its node. The agent's glow starts at the arrival
    // and fades as (1-u)² over 0.8 s; a node glows 0.12 s up and 0.6 s down.
    const TRAVEL = i >= 0 ? 1.75 : o >= 0 ? 1.85 : 0;
    const ABSORB = i >= 0 ? 0.55 : 0;
    const HIT = 0.8;
    const END = Math.max(TRAVEL + ABSORB, TRAVEL + HIT, 0.8);
    const glow = (x: number) => (x < -0.12 ? 0 : x < 0 ? 1 + x / 0.12 : (1 - clamp(x / 0.6, 0, 1)) ** 2);
    const source = i >= 0 ? chip : null;
    const target = o >= 0 || (!intoCore && i < 0) ? chip : null;
    const [rawDot, doneMark] = [mark.current?.children[0] as SVGElement | undefined, mark.current?.children[1] as SVGElement | undefined];
    if (trail.current) trail.current.style.stroke = i >= 0 ? "color-mix(in oklab, var(--muted-foreground) 45%, transparent)" : "color-mix(in oklab, var(--primary) 50%, transparent)";
    rawDot?.setAttribute("opacity", i >= 0 ? "1" : "0");
    doneMark?.setAttribute("opacity", i >= 0 ? "0" : "1");
    const t0 = performance.now();
    let frame = 0;
    const tick = (now: number) => {
      const s = (now - t0) / 1000;
      if (path && mark.current && trail.current) {
        if (s < TRAVEL) {
          const dist = ease(s / TRAVEL) * path.len;
          const p = at(path, dist);
          // Leaving: fades in over 0.18 s. Arriving at a node (out): shrinks and fades over the last tenth.
          const end = o >= 0 ? clamp((s / TRAVEL - 0.9) / 0.1, 0, 1) : 0;
          mark.current.setAttribute("transform", `translate(${f2(p.x)} ${f2(p.y)}) scale(${(1 - 0.6 * end).toFixed(3)})`);
          mark.current.setAttribute("opacity", (clamp(s / 0.18, 0, 1) * (1 - end)).toFixed(3));
          // The trail rides the visible part only: measured from where the edge leaves the agent.
          const [v0, v1] = path.vis;
          const head = clamp(dist, v0, v1) - v0;
          const seg = Math.min(42, head);
          trail.current.setAttribute("d", path.bare);
          trail.current.setAttribute("stroke-dasharray", `${f2(seg)} 4000`);
          trail.current.setAttribute("stroke-dashoffset", f2(seg - head));
          trail.current.setAttribute("opacity", clamp(Math.min(s / 0.3, (v1 - (dist - 42)) / 42), 0, 1).toFixed(3));
        } else if (s < TRAVEL + ABSORB) {
          // In the agent: the dot swells once and becomes the filled square of a written field.
          const k = ease((s - TRAVEL) / ABSORB);
          mark.current.setAttribute("transform", `translate(${g.c.x} ${g.c.y}) scale(${(1 + 0.3 * Math.sin(Math.PI * k)).toFixed(3)})`);
          mark.current.setAttribute("opacity", "1");
          rawDot?.setAttribute("opacity", (1 - k).toFixed(3));
          doneMark?.setAttribute("opacity", k.toFixed(3));
          trail.current.setAttribute("opacity", "0");
        } else {
          mark.current.setAttribute("opacity", "0");
          trail.current.setAttribute("opacity", "0");
        }
      }
      source?.style.setProperty("--hit", glow(s).toFixed(3));
      target?.style.setProperty("--hit", glow(s - TRAVEL).toFixed(3));
      if (intoCore) {
        const u = (s - TRAVEL) / HIT;
        const hit = u < 0 || u > 1 ? 0 : (1 - u) ** 2;
        coreEl.current?.style.setProperty("--hit", hit.toFixed(3));
        if (pulse.current) {
          pulse.current.setAttribute("transform", `translate(${g.c.x} ${g.c.y}) scale(${(1 + 0.16 * ease(Math.min(1, Math.max(0, u) * 1.3))).toFixed(4)})`);
          pulse.current.setAttribute("opacity", (u < 0 || u > 1 ? 0 : 0.5 * (1 - u) ** 2).toFixed(3));
        }
      }
      if (s < END) frame = requestAnimationFrame(tick);
      else {
        coreEl.current?.style.setProperty("--hit", "0");
        chip?.style.setProperty("--hit", "0");
        pulse.current?.setAttribute("opacity", "0");
        mark.current?.setAttribute("opacity", "0");
        done();
      }
    };
    frame = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(frame);
      coreEl.current?.style.setProperty("--hit", "0");
      chip?.style.setProperty("--hit", "0");
      mark.current?.setAttribute("opacity", "0");
      trail.current?.setAttribute("opacity", "0");
    };
  }, [fresh, g]); // eslint-disable-line react-hooks/exhaustive-deps

  const lit = (a: string, b?: string) => !!hover && (hover === a || hover === b);
  const chip = (f: Field, b: Box, side: "in" | "out") => (
    <Chip key={f.name} d={d} f={f} box={b} side={side} stacked={!!g?.stacked} active={open === f.name} dim={!!hover && hover !== f.name}
      onOpen={() => toggle(f.name)} onHover={(on) => setHover(on ? f.name : undefined)} />
  );

  // Not positioned on purpose: the card of a node anchors to the canvas frame, not to the scrolled content.
  return (
    <div>
      <div className={cn("mx-auto w-full max-w-[880px]", panel ? "pb-2" : "pb-10", panel ? "pt-1" : "pt-6 sm:px-4")}>
        <div ref={stage} className={cn("relative w-full", !flow && "hidden")} style={{ height: g?.h ?? 380 }}>
          {g && flow && (
            <div className="absolute inset-0 animate-[fade-in_.36s_var(--ease-standard)]">
              <svg className="pointer-events-none absolute inset-0 overflow-visible" width={g.w} height={g.h} aria-hidden>
                {g.inCurves.map((c, i) => (
                  <Wire key={"i" + i} d={c.d} live={filled(ins[i]?.name)} on={lit(ins[i]?.name, core?.name)} dim={!!hover && !lit(ins[i]?.name, core?.name)} />
                ))}
                {g.outCurves.map((c, i) => (
                  <Wire key={"o" + i} d={c.d} live={filled(outs[i]?.name)} on={lit(outs[i]?.name, core?.name)} dim={!!hover && !lit(outs[i]?.name, core?.name)} />
                ))}
                {limits && <Wire d={g.link} live={filled(limits.name)} on={lit(limits.name, core?.name)} dim={!!hover && !lit(limits.name, core?.name)} />}
              </svg>

              {ins.map((f, i) => g.ins[i] && chip(f, g.ins[i], "in"))}
              {outs.map((f, i) => g.outs[i] && chip(f, g.outs[i], "out"))}

              {core && (
                <>
                  <div
                    ref={coreEl}
                    data-node={core.name}
                    role="button"
                    tabIndex={0}
                    aria-label={core.short || label(d, core.name)}
                    onClick={() => toggle(core.name)}
                    onKeyDown={(e) => (e.key === "Enter" || e.key === " ") && toggle(core.name)}
                    onPointerEnter={(e) => e.pointerType === "mouse" && setHover(core.name)}
                    onPointerLeave={() => setHover(undefined)}
                    className={cn(
                      "absolute z-[1] grid cursor-pointer place-items-center rounded-[28%] border bg-card shadow-raised outline-none transition-[border-color,box-shadow] duration-200 focus-visible:ring-2 focus-visible:ring-ring",
                      (open === core.name || hover === core.name) && "shadow-[0_0_0_3px_color-mix(in_oklab,var(--primary)_14%,transparent)]",
                    )}
                    style={{
                      left: g.c.x - g.core / 2,
                      top: g.c.y - g.core / 2,
                      width: g.core,
                      height: g.core,
                      borderColor: `color-mix(in oklab, var(--primary) calc(var(--hit, 0) * 50% + ${open === core.name ? 45 : 0}%), var(--border))`,
                      background:
                        "radial-gradient(80% 80% at 50% 0%, color-mix(in oklab, var(--gradient-from) 35%, transparent), transparent 70%), var(--card)",
                    }}
                  >
                    <Boat size={Math.round(g.core * 0.42)} />
                  </div>
                  <button
                    type="button"
                    onClick={() => toggle(core.name)}
                    className={cn("absolute z-[1] grid min-w-0 rounded-md text-center", g.stacked && "text-left")}
                    style={{ left: g.caption.x, top: g.caption.y, width: g.caption.w }}
                  >
                    <span className="truncate text-[14px] font-semibold">{d.name || core.short || label(d, core.name)}</span>
                    <span className={cn("line-clamp-2 text-[12px] leading-snug", filled(core.name) ? "text-muted-foreground" : "italic text-faint")}>
                      {filled(core.name) ? String(d.brief[core.name]) : question(d, core.name) || label(d, core.name)}
                    </span>
                  </button>
                </>
              )}

              {limits && <Limits d={d} f={limits} box={g.limits} compact={g.stacked} active={open === limits.name} onOpen={() => toggle(limits.name)} onHover={(on) => setHover(on ? limits.name : undefined)} />}

              <svg className="pointer-events-none absolute inset-0 z-[2] overflow-visible" width={g.w} height={g.h} aria-hidden>
                <g transform={`translate(${g.c.x} ${g.c.y})`}>
                  <circle r={g.core * 0.4} fill="none" strokeWidth="1.25" strokeDasharray="1.5 5" strokeLinecap="round"
                    className={cn("origin-center stroke-border-strong [transform-box:fill-box]", running && "animate-[spin_7s_linear_infinite]")} />
                </g>
                <rect ref={pulse} x={-g.core / 2} y={-g.core / 2} width={g.core} height={g.core} rx={g.core * 0.28} fill="none" strokeWidth="1.25"
                  vectorEffect="non-scaling-stroke" className="stroke-primary" opacity="0" transform={`translate(${g.c.x} ${g.c.y})`} />
                {ins.map((f, i) => g.ins[i] && <Port key={f.name} p={g.inCurves[i].from} live={filled(f.name)} />)}
                {outs.map((f, i) => g.outs[i] && <Port key={f.name} p={g.outCurves[i].to} live={filled(f.name)} />)}
                <path ref={trail} data-trail fill="none" strokeWidth="2" strokeLinecap="round" opacity="0" />
                <g ref={mark} data-mark opacity="0">
                  <rect x="-4" y="-4" width="8" height="8" rx="4" strokeWidth="1.5" className="fill-card stroke-muted-foreground" />
                  <rect x="-4.5" y="-4.5" width="9" height="9" rx="2.5" className="fill-primary" opacity="0" />
                </g>
              </svg>
            </div>
          )}
        </div>

        {(shelf.length > 0 || notes.length > 0) && (
          <fieldset className={cn("rounded-2xl border border-dashed border-border-strong/70 p-3 pt-1.5", panel ? "mt-5" : "mt-8")}>
            <legend className="flex items-center gap-1.5 px-1.5 text-[12px] font-medium text-faint">
              <FlaskConical size={12} aria-hidden />
              {t.graph.check}
            </legend>
            <div className={cn("grid gap-2.5", panel ? w >= 440 && "grid-cols-2" : "sm:grid-cols-2")}>
              {shelf.map((f) => (
                <Chip key={f.name} d={d} f={f} active={open === f.name} onOpen={() => toggle(f.name)} />
              ))}
              {notes.map((f) => (
                <Chip key={f.name} d={d} f={f} active={open === f.name} onOpen={() => toggle(f.name)} note />
              ))}
            </div>
          </fieldset>
        )}
      </div>

      <Inspector d={d} name={open} panel={panel} onClose={() => setOpen(undefined)} />
    </div>
  );
}

function Wire({ d, live, on, dim }: { d: string; live: boolean; on: boolean; dim: boolean }) {
  return (
    <path
      d={d}
      fill="none"
      strokeWidth="1.25"
      strokeDasharray={live ? undefined : "3 4"}
      className={cn(
        "transition-[stroke,opacity] duration-200",
        on ? "stroke-primary/60" : live ? "stroke-[color-mix(in_oklab,var(--muted-foreground)_45%,var(--border-strong))]" : "stroke-border-strong",
        dim && "opacity-40",
      )}
    />
  );
}

function Port({ p, live }: { p: Pt; live: boolean }) {
  return <circle cx={p.x} cy={p.y} r="3.5" strokeWidth="1.25" className={cn("fill-card", live ? "stroke-muted-foreground/70" : "stroke-border-strong")} />;
}

// A short reading of a value for a node: text as is, an object as its filled parts.
function preview(d: Draft, f: Field): string {
  const v = d.brief[f.name];
  if (typeof v === "string") return v;
  if (v && typeof v === "object" && !Array.isArray(v)) {
    const titles = partTitles(d, f.name);
    return Object.entries(v as Record<string, unknown>)
      .filter(([, x]) => !isEmpty(x))
      .map(([k, x]) => `${titles[k] ?? k}: ${x}`)
      .join(" · ");
  }
  return v == null ? "" : String(v);
}

// A node. On the stage it is placed by the layout; on the shelf it sits in the flow.
function Chip(props: {
  d: Draft;
  f: Field;
  box?: Box;
  side?: "in" | "out";
  stacked?: boolean;
  active: boolean;
  dim?: boolean;
  note?: boolean;
  onOpen: () => void;
  onHover?: (on: boolean) => void;
}) {
  const { d, f, box, stacked, active, dim, note, onOpen, onHover } = props;
  const t = useT();
  const Icon = NODE_ICONS[f.node ?? ""] ?? CircleDashed;
  const value = d.brief[f.name];
  const full = !isEmpty(value);
  const missing = d.missing.includes(f.name);
  const name = f.short || label(d, f.name);
  const list = f.collection || Array.isArray(value);
  const style: CSSProperties = {
    borderColor: `color-mix(in oklab, var(--primary) calc(var(--hit, 0) * 45% + ${active ? 50 : 0}%), ${full ? "var(--border)" : "var(--border-strong)"})`,
    ...(box ? { left: box.x, top: box.y, width: box.w, height: box.h } : null),
  };
  return (
    <button
      type="button"
      data-node={f.name}
      aria-pressed={active}
      onClick={onOpen}
      onPointerEnter={(e) => e.pointerType === "mouse" && onHover?.(true)}
      onPointerLeave={() => onHover?.(false)}
      style={style}
      className={cn(
        "group flex min-w-0 items-center gap-3 rounded-2xl border px-3.5 text-left transition-[opacity,background-color,box-shadow] duration-200",
        box ? "absolute z-[1]" : "relative h-14",
        full ? "bg-card shadow-resting" : "border-dashed bg-card/40 hover:bg-card",
        active && "shadow-[0_0_0_3px_color-mix(in_oklab,var(--primary)_14%,transparent)]",
        dim && "opacity-55",
        stacked && "flex-col justify-center gap-1 rounded-[14px] px-2 text-center",
      )}
    >
      <span className={cn("grid size-4 shrink-0 place-items-center", full ? "text-muted-foreground" : "text-faint")}>
        <Icon size={stacked ? 14 : 16} strokeWidth={1.75} aria-hidden />
      </span>
      <span className={cn("grid min-w-0", stacked ? "w-full justify-items-center" : "flex-1")}>
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cn("truncate font-medium", stacked ? "text-[12px] leading-4" : "text-[13px]", full ? "text-foreground" : "text-muted-foreground")}>{name}</span>
          {(missing || (note && full)) && <span className="size-1.5 shrink-0 rounded-full bg-warning" title={t.graph.required} />}
        </span>
        {!stacked &&
          (list ? (
            <Count n={Array.isArray(value) ? value.length : 0} of={f.min_items ?? 0} />
          ) : (
            <span className={cn("truncate text-[12px]", full ? "text-faint" : "italic text-faint")}>{full ? preview(d, f) : question(d, f.name) || label(d, f.name)}</span>
          ))}
      </span>
    </button>
  );
}

// A collection that needs N items: a tick per item, the missing ones hollow.
function Count({ n, of }: { n: number; of: number }) {
  const t = useT();
  const slots = Math.max(n, of);
  return (
    <span className="flex items-center gap-2">
      <span className="flex gap-0.5" aria-hidden>
        {Array.from({ length: slots }, (_, i) => (
          <span key={i} className={cn("h-1 w-3 rounded-full", i < n ? (n >= of ? "bg-success" : "bg-muted-foreground") : "bg-border-strong")} />
        ))}
      </span>
      <span className="text-[12px] tabular-nums text-faint">{t.graph.count(n, of)}</span>
    </span>
  );
}

// The limits over the agent: what it does alone, with approval, never – a dot each, filled once said.
function Limits({ d, f, box, compact, active, onOpen, onHover }: { d: Draft; f: Field; box: Box; compact?: boolean; active: boolean; onOpen: () => void; onHover: (on: boolean) => void }) {
  const t = useT();
  const v = (d.brief[f.name] ?? {}) as Record<string, unknown>;
  const titles = partTitles(d, f.name);
  const keys = Object.keys(titles).length ? Object.keys(titles) : ["self", "approval", "never"];
  const tone: Record<string, string> = { self: "bg-success", approval: "bg-warning", never: "bg-destructive" };
  const full = !isEmpty(v);
  return (
    <button
      type="button"
      data-node={f.name}
      aria-pressed={active}
      onClick={onOpen}
      onPointerEnter={(e) => e.pointerType === "mouse" && onHover(true)}
      onPointerLeave={() => onHover(false)}
      style={{
        left: box.x,
        top: box.y,
        width: box.w,
        height: box.h,
        borderColor: `color-mix(in oklab, var(--primary) calc(var(--hit, 0) * 45% + ${active ? 50 : 0}%), ${full ? "var(--border)" : "var(--border-strong)"})`,
      }}
      className={cn(
        "absolute z-[1] flex items-center justify-center gap-2 rounded-full border px-3 text-[12px] transition-[background-color,box-shadow] duration-200",
        full ? "bg-card shadow-resting" : "border-dashed bg-card/60",
        active && "shadow-[0_0_0_3px_color-mix(in_oklab,var(--primary)_14%,transparent)]",
      )}
      title={keys.map((k) => `${titles[k] ?? k}: ${v[k] || "—"}`).join("\n")}
    >
      <ShieldCheck size={13} aria-hidden className={full ? "text-muted-foreground" : "text-faint"} />
      {!compact && <span className="truncate font-medium text-muted-foreground">{t.graph.limits}</span>}
      <span className="flex gap-1" aria-hidden>
        {keys.map((k) => (
          <span key={k} className={cn("size-1.5 rounded-full", v[k] ? tone[k] ?? "bg-foreground" : "border border-border-strong")} />
        ))}
      </span>
    </button>
  );
}

// The card of a node: slides in over the canvas from the right, from the bottom on a phone.
function Inspector({ d, name, panel, onClose }: { d: Draft; name?: string; panel: boolean; onClose: () => void }) {
  const t = useT();
  const [last, setLast] = useState(name);
  useEffect(() => {
    if (name) setLast(name);
  }, [name]);
  const f = d.fields.find((x) => x.name === last);
  const Icon = NODE_ICONS[f?.node ?? ""] ?? CircleDashed;
  return (
    <aside
      aria-hidden={!name}
      inert={!name}
      className={cn(
        "absolute z-20 flex flex-col border bg-popover shadow-floating transition-[transform,visibility] duration-200 ease-[var(--ease-enter)]",
        "inset-x-2 bottom-2 max-h-[75%] rounded-xl",
        !panel && "sm:inset-x-auto sm:bottom-3 sm:right-3 sm:top-3 sm:max-h-none sm:w-[380px]",
        name ? "translate-y-0" : "invisible translate-y-[110%]",
        !panel && (name ? "sm:translate-x-0" : "sm:translate-x-[calc(100%+24px)] sm:translate-y-0"),
      )}
    >
      {f && (
        <>
          <header className="flex items-center gap-2.5 border-b px-4 py-3">
            {f.node === "subject" ? <Boat size={22} /> : <Icon size={15} aria-hidden className="text-muted-foreground" />}
            <span className="min-w-0 flex-1 truncate text-[14px] font-semibold">{f.short || label(d, f.name)}</span>
            <button type="button" onClick={onClose} aria-label={t.graph.close} className="grid size-7 place-items-center rounded-md text-faint hover:bg-surface hover:text-foreground">
              <X size={15} />
            </button>
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
            {d.stage > 0 && <p className="mb-3 rounded-lg bg-surface px-3 py-2 text-[12px] text-muted-foreground">{d.labels.frozen || t.canvas.frozen}</p>}
            <BriefCard key={f.name} d={d} field={f} bare />
          </div>
        </>
      )}
    </aside>
  );
}
