import { useEffect, useId, useRef, type CSSProperties } from "react";
import { cn } from "@/lib/utils";
import "./cube.css";

// The agent's avatar: a small 3D cube with a face, drawn into SVG. Our own code after the mechanics of
// Arc Pro cube-mascot (read from the demo, not copied): the cube is turned in 3D every frame, projected,
// its sides shaded by a light, its outline rounded; the face lives on a side and follows the turns.
// One shared animation loop drives every cube on screen; a cube off screen, on a hidden tab, under
// reduced motion, in a still state (stopped, no data) or asked to stand still is drawn once and not
// animated; the rest rest between their moves (see SETTLE below). The site draws the same cube with a copy
// of this geometry (site/src/scripts/cube-geometry.ts): change them together.

export type CubeState = "idle" | "working" | "waiting" | "broken" | "stopped" | "paused" | "unknown" | "done";

// The palette: a slug the core stores, the colour lives in cube.css. An unknown slug falls back to the
// colour picked from the agent's name, so one agent is always one colour.
export const CUBE_COLORS = ["graphite", "teal", "sky", "violet", "orchid", "rose", "amber", "green"] as const;
export type CubeColor = (typeof CUBE_COLORS)[number];

export function cubeColor(name: string, slug?: string): CubeColor {
  if (slug && (CUBE_COLORS as readonly string[]).includes(slug)) return slug as CubeColor;
  let h = 0;
  for (const c of name) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return CUBE_COLORS[h % CUBE_COLORS.length];
}

export function Cube({ name, color, state, size = 48, still = false, className }: { name: string; color?: string; state: CubeState; size?: number; still?: boolean; className?: string }) {
  const svg = useRef<SVGSVGElement>(null);
  const anim = useRef<Animator | null>(null);
  const clip = `cube-${useId().replace(/[^a-zA-Z0-9_-]/g, "")}`;
  const compact = size < 56;

  useEffect(() => {
    const a = new Animator(svg.current!, state, compact, still);
    anim.current = a;
    return () => a.destroy();
    // the animator lives as long as the element; state and size reach it below
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  useEffect(() => anim.current?.setState(state), [state]);
  useEffect(() => anim.current?.setCompact(compact), [compact]);
  useEffect(() => anim.current?.setStill(still), [still]);

  const tone = state === "stopped" || state === "unknown" ? "graphite" : cubeColor(name, color);
  return (
    <svg
      ref={svg}
      viewBox="0 0 100 100"
      width={size}
      height={size}
      aria-hidden
      data-state={state}
      className={cn("cube shrink-0 overflow-visible", state === "stopped" && "cube-dim", state === "paused" && "cube-doze", className)}
      style={{ "--cube-body": `var(--cube-${tone})` } as CSSProperties}
    >
      <defs>
        <clipPath id={clip}>
          <path data-clip />
        </clipPath>
      </defs>
      <path data-shadow className="cube-shadow" />
      <g clipPath={`url(#${clip})`}>
        <path data-under className="cube-under" />
        {[0, 1, 2, 3, 4].map((i) => (
          <path key={i} data-side className="cube-side" />
        ))}
        {[0, 1, 2, 3].map((i) => (
          <g key={i} data-face display="none">
            <rect data-eye className="cube-eye" />
            <rect data-eye className="cube-eye" />
            <path data-lid className="cube-ink" />
            <path data-lid className="cube-ink" />
            <path data-brow className="cube-ink" />
            <path data-brow className="cube-ink" />
            <path data-mouth className="cube-ink" />
          </g>
        ))}
      </g>
      <path data-spark className="cube-spark" display="none" />
    </svg>
  );
}

// ---- the pose of the cube at a moment of a state ----

type Pose = {
  turn: number; // part of a quarter turn under way (working)
  yaw: number; // degrees
  roll: number;
  pitch: number;
  lift: number; // up, in cube halves
  shift: number; // sideways, in cube halves
  gx: number; // gaze, -1..1
  gy: number;
  open: number; // eyes, 0 closed .. 1 open
  blink: number; // 1 – blinks from time to time
  happy: number; // eyes turn into arcs
  worry: number; // brows
  mouth: number; // depth: + smile, - frown
  mouthW: number;
  next: number; // how far the face has moved to the next side
  sparkle: number;
};

const TAU = Math.PI * 2;
const sin = Math.sin;
const clamp01 = (x: number) => (x < 0 ? 0 : x > 1 ? 1 : x);
const smooth = (a: number, b: number, x: number) => {
  const t = clamp01((x - a) / (b - a));
  return t * t * (3 - 2 * t);
};
const inOut = (x: number) => {
  const t = clamp01(x);
  return t < 0.5 ? 4 * t * t * t : 1 - (-2 * t + 2) ** 3 / 2;
};
const mix = (a: number, b: number, k: number) => a + (b - a) * k;

const REST: Pose = { turn: 0, yaw: 0, roll: 0, pitch: 0, lift: 0, shift: 0, gx: 0, gy: 0, open: 1, blink: 1, happy: 0, worry: 0, mouth: 0.35, mouthW: 0.7, next: 0, sparkle: 0 };

// t – seconds since the state began, clock – seconds since the cube appeared
function pose(state: CubeState, t: number, clock: number): Pose {
  const p = { ...REST };
  switch (state) {
    case "idle": // breathing: slow drift in three axes, the gaze wanders
      p.yaw = 4 * sin((TAU * clock) / 7.1);
      p.roll = 2.4 * sin((TAU * clock) / 5.5 + 0.7);
      p.pitch = 1.6 * sin((TAU * clock) / 6.3 + 2);
      p.lift = 0.04 * sin((TAU * clock) / 3.8);
      p.gx = 0.15 * sin((TAU * clock) / 8.7 + 0.4) + 0.05 * sin((TAU * clock) / 3.9);
      p.gy = 0.06 * sin((TAU * clock) / 6.1 + 1.1);
      return p;
    case "working": { // turns a quarter at a time, looks where it turns
      const c = t % 1.3;
      const a = c < 0.5 ? 0 : inOut((c - 0.5) / 0.8);
      const s = sin(Math.PI * a);
      p.turn = a;
      p.roll = -2.4 * s;
      p.pitch = -2.4;
      p.lift = 0.02 + 0.06 * s;
      p.gx = 0.22 - 0.44 * s;
      p.gy = -0.3 + 0.12 * s;
      p.open = 0.95;
      p.blink = 0;
      p.mouth = 0.05;
      p.mouthW = 0.4;
      p.next = smooth(0.4, 0.58, a);
      return p;
    }
    case "waiting": { // looks straight at you, hops lightly now and then
      const c = clock % 2.6;
      const hop = c < 0.5 ? sin((Math.PI * c) / 0.5) : 0;
      p.lift = 0.07 * hop;
      p.pitch = 3 - 2 * hop;
      p.gy = 0.05;
      p.open = 1.08;
      p.mouth = 0.2;
      p.mouthW = 0.5;
      return p;
    }
    case "done": { // settles with a sparkle
      const k = sin(Math.PI * clamp01(t / 0.6)) ** 2;
      p.lift = -0.05 * k + 0.015 * sin((TAU * clock) / 4.2);
      p.pitch = 3 * k;
      p.roll = -1.5;
      p.gy = -0.05;
      p.blink = 0;
      p.happy = 1;
      p.mouth = 1;
      p.mouthW = 1;
      p.sparkle = 1 - (1 - clamp01((t - 0.08) / 0.45)) ** 3;
      return p;
    }
    case "broken": { // shakes once and stays worried
      const k = clamp01(t / 0.56);
      const d = (1 - k) * (1 - k) * sin(3.5 * TAU * k);
      p.shift = 0.1 * d;
      p.yaw = 7 * d;
      p.roll = -2.5;
      p.pitch = 2;
      p.gy = 0.15;
      p.open = 0.72;
      p.worry = 1;
      p.mouth = -0.8;
      p.mouthW = 0.55;
      return p;
    }
    case "stopped": // asleep: eyes shut, no motion
      p.open = 0;
      p.blink = 0;
      p.mouth = 0;
      p.mouthW = 0.4;
      p.pitch = 2;
      return p;
    case "paused": // dozing: eyes half shut, no motion; it keeps its colour – it wakes on its own work
      p.open = 0.3;
      p.blink = 0;
      p.mouth = 0;
      p.mouthW = 0.45;
      p.pitch = 1;
      return p;
    case "unknown":
      p.open = 0.25;
      p.blink = 0;
      p.mouth = 0;
      p.mouthW = 0.5;
      return p;
  }
}

const STILL: CubeState[] = ["stopped", "paused", "unknown"];
const blend = (a: Pose, b: Pose, k: number): Pose => {
  const r = { ...b };
  for (const key of Object.keys(b) as (keyof Pose)[]) r[key] = mix(a[key], b[key], k);
  return r;
};

// blinks at uneven intervals, ~.17 s each
const BLINKS = [3.1, 4.4, 0.34, 3.7, 2.6, 4.9];
const BLINK_CYCLE = BLINKS.reduce((s, x) => s + x, 0);
function blinkAt(clock: number) {
  let t = (((clock - 1.2) % BLINK_CYCLE) + BLINK_CYCLE) % BLINK_CYCLE;
  for (const gap of BLINKS) {
    if (t < 0.17) return sin((Math.PI * t) / 0.17) ** 2;
    t -= gap;
    if (t < 0) break;
  }
  return 0;
}

// ---- geometry: turn, project, shade ----

type V3 = [number, number, number];
const DEG = Math.PI / 180;
const TILT = 32 * DEG; // the viewer looks down on the cube
const BASE_YAW = -30 * DEG; // a corner towards the viewer, the face side on the left
const LIGHT = [-0.45, 0.75, 0.48];

// four sides around and the top: normal n, and the side's own axes u (right) and v (up)
const SIDES: { n: V3; u: V3; v: V3 }[] = [0, 1, 2, 3, 4].map((i) => {
  if (i === 4) return { n: [0, 1, 0], u: [1, 0, 0], v: [0, 0, -1] };
  const a = (i * Math.PI) / 2;
  const s = Math.round(sin(a));
  const c = Math.round(Math.cos(a));
  return { n: [s, 0, c], u: [c, 0, -s], v: [0, 1, 0] };
});
const CORNERS = [
  [-1, 1],
  [1, 1],
  [1, -1],
  [-1, -1],
];

function dot3(a: V3, b: number[]) {
  return a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
}
// a point turned by yaw (around up), roll (around the view axis), pitch (around the side axis), then the tilt
function turnOf(yaw: number, roll: number, pitch: number) {
  const cy = Math.cos(yaw), sy = Math.sin(yaw), cr = Math.cos(roll), sr = Math.sin(roll), cp = Math.cos(pitch), sp = Math.sin(pitch);
  const ct = Math.cos(TILT), st = Math.sin(TILT);
  return ([x, y, z]: V3 | number[]): V3 => {
    const x1 = x * cy + z * sy;
    const z1 = -x * sy + z * cy;
    const x2 = x1 * cr - y * sr;
    const y2 = x1 * sr + y * cr;
    const y3 = y2 * cp - z1 * sp;
    const z3 = y2 * sp + z1 * cp;
    return [x2, y3 * ct - z3 * st, y3 * st + z3 * ct];
  };
}
const LIGHT0 = dot3(turnOf(BASE_YAW, 0, 0)(SIDES[0].n), LIGHT); // the face side at rest has the base tone

const r2 = (x: number) => (Math.round(x * 10) / 10).toString();

function hull(pts: [number, number][]) {
  const s = [...pts].sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  const cross = (o: number[], a: number[], b: number[]) => (a[0] - o[0]) * (b[1] - o[1]) - (a[1] - o[1]) * (b[0] - o[0]);
  const lo: [number, number][] = [];
  for (const p of s) {
    while (lo.length >= 2 && cross(lo[lo.length - 2], lo[lo.length - 1], p) <= 1e-6) lo.pop();
    lo.push(p);
  }
  const hi: [number, number][] = [];
  for (let i = s.length - 1; i >= 0; i--) {
    const p = s[i];
    while (hi.length >= 2 && cross(hi[hi.length - 2], hi[hi.length - 1], p) <= 1e-6) hi.pop();
    hi.push(p);
  }
  return lo.slice(0, -1).concat(hi.slice(0, -1));
}

// a polygon with its corners rounded by radius (cut back along both edges, a quadratic through the corner)
function rounded(poly: [number, number][], radius: number) {
  let d = "";
  const n = poly.length;
  poly.forEach((p, i) => {
    const a = poly[(i + n - 1) % n];
    const b = poly[(i + 1) % n];
    const ax = a[0] - p[0], ay = a[1] - p[1], bx = b[0] - p[0], by = b[1] - p[1];
    const la = Math.hypot(ax, ay) || 1, lb = Math.hypot(bx, by) || 1;
    const angle = Math.acos(Math.max(-1, Math.min(1, (ax * bx + ay * by) / (la * lb))));
    const cut = Math.min(radius / Math.tan(angle / 2 || 1e-6), la / 2, lb / 2);
    d += `${i ? "L" : "M"}${r2(p[0] + (ax / la) * cut)} ${r2(p[1] + (ay / la) * cut)}Q${r2(p[0])} ${r2(p[1])} ${r2(p[0] + (bx / lb) * cut)} ${r2(p[1] + (by / lb) * cut)}`;
  });
  return d + "Z";
}

// sizes in the 100 box: a compact cube fills more of it and has no mouth or ground
const LOOK = {
  full: { S: 24, cy: 47.6, radius: 6.2, eyeX: 14, eyeY: -8, eyeW: 10, eyeH: 17, gazeX: 8, gazeY: 7, stroke: 3.4, mouthY: 12, mouth: true, ground: true },
  compact: { S: 28, cy: 51, radius: 8.4, eyeX: 16, eyeY: -4, eyeW: 14, eyeH: 24, gazeX: 6, gazeY: 6, stroke: 6, mouthY: 14, mouth: false, ground: false },
};

// ---- the shared loop ----

const live = new Set<Animator>();
let frame = 0;
const seconds = () => performance.now() / 1000;
function tick() {
  const now = seconds();
  for (const a of live) a.step(now);
  frame = live.size ? requestAnimationFrame(tick) : 0;
}
function wake() {
  if (!frame && live.size) frame = requestAnimationFrame(tick);
}

// A cube moves only while something happens: working turns all the time; idle rests at once; broken
// rests after its shake, done after it settles; waiting rests between its hops. A resting cube is one
// still frame, woken by a timer for a blink or the next hop, or by the pointer over its card. A blink
// redraws the eyes alone. A small waiting cube hops by CSS ([data-hop] in cube.css): its hop is a pixel,
// the compositor moves it and the page does not redraw.
const SETTLE: Partial<Record<CubeState, number>> = { idle: 0, broken: 0.7, done: 1.3 };
const HOP = 2.6;
const HOP_LEN = 0.55;

type Els = {
  clip: Element;
  under: Element;
  sides: SVGPathElement[];
  shadow: Element;
  spark: Element;
  faces: { g: SVGGElement; eyes: SVGRectElement[]; lids: Element[]; brows: Element[]; mouth: Element }[];
};

class Animator {
  private els: Els;
  private look = LOOK.full;
  private state: CubeState;
  private t0 = seconds();
  private clock = 0; // seconds since the cube appeared
  private since = 0; // the clock when the state began
  private mixAt = 0; // the clock when the blend from the last pose began
  private from: Pose;
  private now: Pose;
  private fade = 0.42;
  private lastDraw = 0;
  private hovered = false;
  private blinkFrom = -1; // a blink of a resting cube under way, from this clock
  private timer = 0;
  private host: Element;
  private svg: SVGSVGElement;
  private visible = true;
  private reduce: MediaQueryList;
  private io: IntersectionObserver;

  constructor(svg: SVGSVGElement, state: CubeState, compact: boolean, private still: boolean) {
    this.svg = svg;
    const q = <T extends Element>(s: string, root: ParentNode = svg) => Array.from(root.querySelectorAll<T>(s));
    this.els = {
      clip: svg.querySelector("[data-clip]")!,
      under: svg.querySelector("[data-under]")!,
      sides: q<SVGPathElement>("[data-side]"),
      shadow: svg.querySelector("[data-shadow]")!,
      spark: svg.querySelector("[data-spark]")!,
      faces: q<SVGGElement>("[data-face]").map((g) => ({ g, eyes: q<SVGRectElement>("[data-eye]", g), lids: q("[data-lid]", g), brows: q("[data-brow]", g), mouth: g.querySelector("[data-mouth]")! })),
    };
    this.look = compact ? LOOK.compact : LOOK.full;
    this.state = state;
    this.from = this.now = this.rest();
    this.reduce = window.matchMedia("(prefers-reduced-motion: reduce)");
    this.reduce.addEventListener("change", this.update);
    document.addEventListener("visibilitychange", this.update);
    this.io = new IntersectionObserver(
      ([e]) => {
        this.visible = e.isIntersecting;
        this.update();
      },
      { rootMargin: "48px" },
    );
    this.io.observe(svg);
    // the card or button around the cube wakes it up on hover
    this.host = svg.closest("button, a, [data-cube-host]") ?? svg;
    this.host.addEventListener("pointerenter", this.enter);
    this.host.addEventListener("pointerleave", this.leave);
    this.draw(this.now);
    this.update();
  }

  private time() {
    return seconds() - this.t0;
  }
  // blends on from the pose on screen
  private mixIn() {
    this.clock = this.time();
    this.from = this.now;
    this.mixAt = this.clock;
    this.blinkFrom = -1;
  }
  // The pointer wakes a resting cube. One that turns goes on as it was, and what a state plays once
  // stays played: only the shake of a broken one is worth another look.
  private hover(on: boolean) {
    this.hovered = on;
    if (this.state !== "working") {
      this.mixIn();
      if (on && this.state === "broken" && this.clock - this.since > SETTLE.broken!) this.since = this.clock;
    }
    this.update();
  }
  private enter = () => this.hover(true);
  private leave = () => this.hover(false);

  // the calm frame of the state: no turn, no shake, no hop
  private rest(): Pose {
    return pose(this.state, this.state === "working" ? 0.2 : 2, this.state === "waiting" ? 2 : 0);
  }
  private can() {
    return this.visible && !document.hidden && !this.reduce.matches && !this.still && !STILL.includes(this.state);
  }
  // a small waiting cube hops by CSS
  private cssHop() {
    return this.state === "waiting" && this.look === LOOK.compact;
  }
  // seconds until the cube has to move again: 0 – now, Infinity – not by itself
  private due(): number {
    if (this.hovered || this.state === "working" || this.blinkFrom >= 0) return 0;
    const t = this.time() - this.since;
    if (this.time() - this.mixAt < this.fade) return 0;
    if (this.state === "waiting" && !this.cssHop()) {
      const phase = this.time() % HOP;
      return phase < HOP_LEN ? 0 : HOP - phase;
    }
    return t < (SETTLE[this.state] ?? 0) ? 0 : Infinity;
  }
  private update = () => {
    window.clearTimeout(this.timer);
    // an attribute React does not own: a class would be wiped when the card renders again
    this.svg.toggleAttribute("data-hop", this.can() && this.cssHop() && !this.hovered);
    if (!this.can()) {
      live.delete(this);
      this.now = this.rest();
      this.draw(this.now);
      return;
    }
    const due = this.due();
    if (due === 0) {
      live.add(this);
      wake();
      return;
    }
    live.delete(this);
    this.now = this.rest();
    this.draw(this.now);
    const blinkIn = 2.5 + Math.random() * 3.5;
    const next = Math.min(due, blinkIn);
    this.timer = window.setTimeout(() => {
      if (next === blinkIn) this.blinkFrom = this.time();
      this.update();
    }, next * 1000);
  };

  setState(s: CubeState) {
    if (s === this.state) return;
    // a cube past half of its turn finishes it instead of turning back: 0.6 of a quarter with the face on the
    // next side looks the same as -0.4 with the face on its own, and ends with the face to the viewer
    if (this.now.turn > 0.5) this.now = { ...this.now, turn: this.now.turn - 1, next: 0 };
    this.state = s;
    this.mixIn();
    this.since = this.clock;
    this.fade = s === "broken" ? 0.24 : 0.42;
    this.update();
  }
  setCompact(c: boolean) {
    this.look = c ? LOOK.compact : LOOK.full;
    this.draw(this.now);
    this.update();
  }
  setStill(still: boolean) {
    this.still = still;
    this.update();
  }

  step(now: number) {
    // a small cube moves and blinks at 20 frames a second: the eye does not tell, the page does
    const fps = this.look === LOOK.compact ? 20 : 120;
    if (now - this.lastDraw < 1 / (fps + 1)) return;
    this.lastDraw = now;
    this.clock = now - this.t0;
    const t = this.clock - this.since;

    if (this.blinkFrom >= 0 && !this.hovered && this.state !== "working") {
      const b = this.clock - this.blinkFrom;
      if (b > 0.2) {
        this.blinkFrom = -1;
        this.update();
        return;
      }
      this.now = { ...this.rest(), blink: 0, open: this.rest().open * (1 - sin((Math.PI * Math.min(b, 0.17)) / 0.17) ** 2) };
      this.drawEyes(this.now);
      return;
    }
    // working: a finished quarter turn starts the next one from zero – the cube looks the same after a
    // quarter turn, and the face is on the front side again; nothing to move
    const settled = !this.hovered && t >= (SETTLE[this.state] ?? (this.cssHop() ? 0 : Infinity));
    const target = settled ? this.rest() : pose(this.state, t, this.clock);
    const k = (this.clock - this.mixAt) / this.fade;
    this.now = k < 1 ? blend(this.from, target, inOut(k)) : target;
    this.draw(this.now);
    if (this.due() !== 0) this.update();
  }

  // a blink of a resting cube: only the eyes change, the sides and the face stay where they are
  private drawEyes(p: Pose) {
    const L = this.look;
    const h = Math.max(0.3 * L.eyeW, L.eyeH * p.open * (1 - p.happy));
    const cy = L.eyeY + p.gy * L.gazeY;
    for (const f of this.els.faces) {
      if (f.g.getAttribute("display") === "none") continue;
      for (const eye of f.eyes) {
        set(eye, "y", r2(cy - h / 2));
        set(eye, "height", r2(h));
      }
    }
  }

  private draw(p: Pose) {
    const L = this.look;
    const e = this.els;
    const yaw = BASE_YAW + p.yaw * DEG - (p.turn * Math.PI) / 2;
    const turn = turnOf(yaw, p.roll * DEG, p.pitch * DEG);
    const S = L.S;
    const ox = 50 + S * p.shift;
    const oy = L.cy - S * p.lift;
    const X = (x: number) => ox + S * x;
    const Y = (y: number) => oy - S * y;

    // outline: the hull of the eight corners, rounded – it clips the sides into a soft cube
    const corners: [number, number][] = [];
    for (let i = 0; i < 8; i++) {
      const v = turn([i & 1 ? 1 : -1, i & 2 ? 1 : -1, i & 4 ? 1 : -1]);
      corners.push([X(v[0]), Y(v[1])]);
    }
    const outline = rounded(hull(corners), L.radius);
    set(e.clip, "d", outline);
    set(e.under, "d", outline);

    const depth: number[] = [];
    SIDES.forEach(({ n, u, v }, i) => {
      const nv = turn(n);
      depth[i] = nv[2];
      const el = e.sides[i];
      if (nv[2] <= 0) return show(el, false);
      let d = "";
      CORNERS.forEach(([a, b], j) => {
        const c = turn([n[0] + a * u[0] + b * v[0], n[1] + a * u[1] + b * v[1], n[2] + a * u[2] + b * v[2]]);
        d += `${j ? "L" : "M"}${r2(X(c[0]))} ${r2(Y(c[1]))}`;
      });
      set(el, "d", d + "Z");
      show(el, true);
      // light: towards the top tone when lit more than the face side at rest, towards the side tone when less
      const l = dot3(nv, LIGHT) - LIGHT0;
      const pct = 4 * Math.round(Math.min(25, (Math.abs(l) / 0.63) * 25)); // in steps: fewer style changes
      const fill = pct === 0 ? "var(--cube-front)" : `color-mix(in oklab, var(--cube-front), var(${l > 0 ? "--cube-top" : "--cube-side"}) ${pct}%)`;
      if (el.dataset.fill !== fill) {
        el.dataset.fill = fill;
        el.style.fill = fill;
      }
    });

    // the face: on its side, fading in on the next one as the cube turns
    const blink = p.blink > 0 ? p.blink * blinkAt(this.clock) : 0;
    e.faces.forEach((f, i) => {
      // the face leaves its side as it comes onto the next one: one face at a time, a short crossfade
      const weight = (i === 0 ? 1 - p.next : i === 1 ? p.next : 0) * smooth(0.08, 0.4, depth[i]);
      if (weight < 0.005) return show(f.g, false);
      const { n, u, v } = SIDES[i];
      const cu = turn(u), cv = turn(v), cn = turn(n);
      const s = S / 50;
      show(f.g, true);
      set(f.g, "opacity", r2(weight));
      set(f.g, "transform", `matrix(${[s * cu[0], -s * cu[1], -s * cv[0], s * cv[1], X(cn[0]), Y(cn[1])].map((x) => x.toFixed(4)).join(" ")})`);

      const gx = p.gx * L.gazeX;
      const gy = p.gy * L.gazeY;
      const open = p.open * (1 - blink) * (1 - p.happy);
      const h = Math.max(0.3 * L.eyeW, L.eyeH * open);
      const arcH = (0.3 + 0.7 * p.happy) * L.eyeW * 0.8;
      const arcW = 0.66 * L.eyeW;
      [-1, 1].forEach((side, j) => {
        const cx = side * L.eyeX + gx;
        const cy = L.eyeY + gy;
        const eye = f.eyes[j];
        set(eye, "x", r2(cx - L.eyeW / 2));
        set(eye, "y", r2(cy - h / 2));
        set(eye, "width", r2(L.eyeW));
        set(eye, "height", r2(h));
        set(eye, "rx", r2(L.eyeW / 2));
        set(eye, "opacity", r2(1 - smooth(0.55, 0.95, p.happy)));
        set(f.lids[j], "d", `M${r2(cx - arcW)} ${r2(cy + 0.45 * arcH)}Q${r2(cx)} ${r2(cy - 1.1 * arcH)} ${r2(cx + arcW)} ${r2(cy + 0.45 * arcH)}`);
        set(f.lids[j], "opacity", r2(smooth(0.35, 0.85, p.happy)));
        set(f.lids[j], "stroke-width", r2(1.15 * L.stroke));
        const by = L.eyeY - L.eyeH / 2 - 0.5 * L.eyeW + 0.6 * gy;
        const inner = side * (L.eyeX - 0.7 * L.eyeW) + gx;
        const outer = side * (L.eyeX + 0.7 * L.eyeW) + gx;
        set(f.brows[j], "d", `M${r2(outer)} ${r2(by + 2 * p.worry)}L${r2(inner)} ${r2(by - 3.5 * p.worry)}`);
        set(f.brows[j], "opacity", r2(p.worry));
        set(f.brows[j], "stroke-width", r2(L.stroke));
      });
      show(f.mouth, L.mouth);
      if (L.mouth) {
        const w = 1.5 + 5.5 * p.mouthW;
        const my = L.mouthY + 0.5 * gy;
        const d = 5.5 * p.mouth;
        const mx = 0.5 * gx;
        set(f.mouth, "d", `M${r2(mx - w)} ${r2(my - 0.3 * d)}Q${r2(mx)} ${r2(my + d)} ${r2(mx + w)} ${r2(my - 0.3 * d)}`);
        set(f.mouth, "stroke-width", r2(L.stroke));
      }
    });

    // the shadow on the ground under the cube, lighter as it lifts
    show(e.shadow, L.ground);
    if (L.ground) {
      const flat = turnOf(yaw, 0, 0);
      const pts = CORNERS.map(([a, b]) => {
        const c = flat([1.08 * a, -1.06, 1.08 * b]);
        return [ox + S * c[0], L.cy - S * c[1]] as [number, number];
      });
      set(e.shadow, "d", rounded(pts, L.radius));
      set(e.shadow, "opacity", r2(Math.max(0.4, 1 - 6 * Math.max(0, p.lift))));
    }

    // the sparkle of done
    if (p.sparkle < 0.005) show(e.spark, false);
    else {
      const r = 10;
      const c = 0.16 * r;
      show(e.spark, true);
      set(e.spark, "opacity", r2(Math.min(1, 1.6 * p.sparkle)));
      set(e.spark, "transform", `translate(82 ${r2(L.cy - 36)}) rotate(${r2(-60 * (1 - p.sparkle))}) scale(${p.sparkle.toFixed(3)})`);
      set(e.spark, "d", `M0 ${-r}Q${c} ${-c} ${r} 0Q${c} ${c} 0 ${r}Q${-c} ${c} ${-r} 0Q${-c} ${-c} 0 ${-r}Z`);
    }
  }

  destroy() {
    live.delete(this);
    window.clearTimeout(this.timer);
    this.host.removeEventListener("pointerenter", this.enter);
    this.host.removeEventListener("pointerleave", this.leave);
    this.io.disconnect();
    this.reduce.removeEventListener("change", this.update);
    document.removeEventListener("visibilitychange", this.update);
  }
}

function set(el: Element, attr: string, value: string) {
  if (el.getAttribute(attr) !== value) el.setAttribute(attr, value);
}
function show(el: Element, on: boolean) {
  set(el, "display", on ? "inline" : "none");
}
