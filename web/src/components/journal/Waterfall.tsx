import { useT } from "@/i18n";
import type { Step, StepKind } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { seconds } from "./format";

// The waterfall of a run: each step a bar on one time scale. A stretch where no leaf step is active
// and that is longer than 10% of the run – a wait for approval, a pause between stages – is squeezed to
// a narrow break, so it does not press the other bars into dots.

const GAP_SHARE = 0.1; // a stretch without steps longer than this share of the run is squeezed
const GAP_WIDTH = 0.03; // the share of the width a squeezed stretch takes

type Segment = { from: number; to: number; gap: boolean; x: number; w: number };

export type Scale = { t0: number; t1: number; segments: Segment[]; at: (ms: number) => number };

const BAR: Record<StepKind, string> = {
  stage: "bg-border-strong/60",
  gather: "bg-tone-teal/50",
  model_call: "bg-tone-violet",
  tool_call: "bg-tone-teal",
  action: "bg-tone-amber",
  delivery: "bg-tone-sky",
  message: "bg-tone-sky",
};

function span(s: Step, now: number): [number, number] {
  const a = Date.parse(s.started_at);
  return [a, Math.max(a, s.finished_at ? Date.parse(s.finished_at) : now)];
}

// scale lays the steps of a run on 0..1 of the width.
export function scale(steps: Step[], now: number): Scale {
  let t0 = Infinity;
  let t1 = -Infinity;
  // the leaves are the steps inside stages; a stage alone – a wait for approval – is not work. A run
  // recorded before the journal has stages only: they are its leaves.
  const inner = steps.some((s) => s.kind !== "stage");
  const leaves: [number, number][] = [];
  for (const s of steps) {
    const [a, b] = span(s, now);
    t0 = Math.min(t0, a);
    t1 = Math.max(t1, b);
    if (s.kind !== "stage" || !inner) leaves.push([a, b]);
  }
  if (!Number.isFinite(t0)) return { t0: 0, t1: 1, segments: [], at: () => 0 };
  const total = Math.max(1, t1 - t0);
  leaves.sort((x, y) => x[0] - y[0]);
  // the stretches where a leaf step is active, merged, and the gaps between them
  const raw: { from: number; to: number; gap: boolean }[] = [];
  let cur = t0;
  for (const [a, b] of leaves) {
    if (a - cur > GAP_SHARE * total) {
      raw.push({ from: cur, to: a, gap: true });
      cur = a;
    }
    if (b > cur) {
      raw.push({ from: cur, to: b, gap: false });
      cur = b;
    }
  }
  if (t1 - cur > GAP_SHARE * total) raw.push({ from: cur, to: t1, gap: true });
  else if (t1 > cur) raw.push({ from: cur, to: t1, gap: false });

  const weight = (r: { from: number; to: number; gap: boolean }) => (r.gap ? GAP_WIDTH * total : r.to - r.from);
  const sum = raw.reduce((n, r) => n + weight(r), 0) || 1;
  let x = 0;
  const segments = raw.map((r) => {
    const w = weight(r) / sum;
    const seg = { ...r, x, w };
    x += w;
    return seg;
  });
  const at = (ms: number) => {
    if (ms <= t0) return 0;
    for (const g of segments) if (ms <= g.to) return g.x + (g.to > g.from ? ((ms - g.from) / (g.to - g.from)) * g.w : 0);
    return 1;
  };
  return { t0, t1, segments, at };
}

// Bar is the bar of one step in its row.
export function Bar({ step, sc, now, heavy }: { step: Step; sc: Scale; now: number; heavy?: boolean }) {
  const [a, b] = span(step, now);
  const left = sc.at(a) * 100;
  const width = Math.max(sc.at(b) * 100 - left, 0.4);
  return (
    <span className="relative block h-full w-full">
      {sc.segments
        .filter((g) => g.gap)
        .map((g) => (
          <span key={g.from} className="absolute inset-y-0 border-x border-dashed border-border" style={{ left: `${g.x * 100}%`, width: `${g.w * 100}%` }} />
        ))}
      <span
        className={cn(
          "absolute top-1/2 h-2.5 -translate-y-1/2 rounded-[3px]",
          step.status === "failed" ? "bg-destructive" : step.status === "interrupted" ? "bg-warning" : BAR[step.kind],
          step.status === "running" && "animate-pulse",
          heavy && "ring-1 ring-warning ring-offset-1 ring-offset-card",
        )}
        style={{ left: `${left}%`, width: `max(${width}%, 2px)` }}
      />
    </span>
  );
}

// Axis is the time scale over the bars: the start, the end and the squeezed breaks.
export function Axis({ sc }: { sc: Scale }) {
  const t = useT();
  return (
    <span className="relative block h-full w-full text-micro tabular-nums text-faint">
      <span className="absolute left-0 top-1/2 -translate-y-1/2">0</span>
      {sc.segments
        .filter((g) => g.gap)
        .map((g) => (
          <span
            key={g.from}
            title={t.journal.panel.gap(seconds(g.to - g.from))}
            className="absolute top-1/2 -translate-x-1/2 -translate-y-1/2 rounded bg-surface px-1"
            style={{ left: `${(g.x + g.w / 2) * 100}%` }}
          >
            ⋯
          </span>
        ))}
      <span className="absolute right-0 top-1/2 -translate-y-1/2">{seconds(sc.t1 - sc.t0)}</span>
    </span>
  );
}
