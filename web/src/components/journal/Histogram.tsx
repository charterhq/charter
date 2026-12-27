import { Filter, RotateCcw, ZoomIn } from "lucide-react";
import { useEffect, useRef, useState, type PointerEvent } from "react";
import { ContextMenu, type MenuEntry } from "@/components/ui/context-menu";
import { locale, useT } from "@/i18n";
import type { Histogram as Data } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { clock, dayClock } from "./format";

// The runs of the window by time, a column per bucket stacked by outcome. Dragging over the columns
// picks a stretch: the window becomes absolute and live updates stop; the legend filters by outcome;
// a column under the pointer tells its time and counts; a right click on a column zooms into it, with
// one outcome or all.

const ORDER = ["ok", "partial", "invalid", "budget_exceeded", "failed", "cancelled", "skipped", "suspended", "running"] as const;
const FILL: Record<string, string> = {
  ok: "fill-success",
  partial: "fill-warning",
  invalid: "fill-warning",
  budget_exceeded: "fill-warning",
  failed: "fill-destructive",
  cancelled: "fill-faint",
  skipped: "fill-faint",
  suspended: "fill-faint",
  running: "fill-info",
};
const DOT: Record<string, string> = {
  ok: "bg-success",
  partial: "bg-warning",
  invalid: "bg-warning",
  budget_exceeded: "bg-warning",
  failed: "bg-destructive",
  cancelled: "bg-faint",
  skipped: "bg-faint",
  suspended: "bg-faint",
  running: "bg-info",
};
const H = 72;
const DRAG = 4; // pixels before a press is a drag, not a click

export function Histogram({
  data,
  kept,
  absolute,
  onWindow,
  onReset,
  onStatus,
}: {
  data?: Data;
  kept: string[];
  absolute: boolean;
  onWindow: (from: string, to: string, status?: string) => void;
  onReset: () => void;
  onStatus: (s: string) => void;
}) {
  const t = useT();
  const h = t.journal.histogram;
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [hover, setHover] = useState<number>();
  const [drag, setDrag] = useState<{ a: number; b: number; x: number; moved: boolean }>();
  // the column a right click was on, while its menu is open
  const [menuAt, setMenuAt] = useState<number>();
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(([e]) => setWidth(Math.floor(e.contentRect.width)));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const buckets = data?.buckets ?? [];
  const n = buckets.length;
  const bw = n ? width / n : 0;
  const totals = buckets.map((b) => Object.values(b.by).reduce((x, y) => x + y, 0));
  const max = Math.max(1, ...totals);
  const present = ORDER.filter((s) => buckets.some((b) => b.by[s]));
  const label = (iso: string) => ((data?.bucket ?? 0) >= 86400 ? new Date(iso).toLocaleDateString(locale(), { day: "numeric", month: "short" }) : n > 0 && Date.parse(buckets[n - 1].t) - Date.parse(buckets[0].t) >= 12 * 36e5 ? dayClock(iso) : clock(iso));
  const at = (e: { clientX: number }) => {
    const r = box.current!.getBoundingClientRect();
    return Math.min(n - 1, Math.max(0, Math.floor(((e.clientX - r.left) / Math.max(1, r.width)) * n)));
  };

  const down = (e: PointerEvent<SVGSVGElement>) => {
    if (!n || e.button !== 0) return;
    e.currentTarget.setPointerCapture(e.pointerId);
    const i = at(e);
    setDrag({ a: i, b: i, x: e.clientX, moved: false });
  };
  const move = (e: PointerEvent<SVGSVGElement>) => {
    if (!n) return;
    const i = at(e);
    setHover(i);
    if (drag) setDrag({ ...drag, b: i, moved: drag.moved || Math.abs(e.clientX - drag.x) > DRAG });
  };
  const up = () => {
    if (drag?.moved && data) {
      const lo = Math.min(drag.a, drag.b), hi = Math.max(drag.a, drag.b);
      const end = new Date(Date.parse(buckets[hi].t) + data.bucket * 1000).toISOString();
      onWindow(new Date(buckets[lo].t).toISOString(), end);
    }
    setDrag(undefined);
  };

  const tip = hover !== undefined && !drag?.moved && menuAt === undefined ? buckets[hover] : undefined;
  const span = (i: number): [string, string] => [new Date(buckets[i].t).toISOString(), new Date(Date.parse(buckets[i].t) + (data?.bucket ?? 0) * 1000).toISOString()];
  const menu: MenuEntry[] = [];
  if (menuAt !== undefined && buckets[menuAt]) {
    const b = buckets[menuAt];
    const [from, to] = span(menuAt);
    menu.push(
      { label: h.zoom, icon: <ZoomIn size={14} />, hint: label(b.t), onSelect: () => onWindow(from, to) },
      {
        label: h.zoomOnly,
        icon: <Filter size={14} />,
        items: ORDER.filter((s) => b.by[s]).map((s) => ({
          label: t.journal.status[s as keyof typeof t.journal.status] ?? s,
          icon: <span className={cn("size-2 rounded-sm", DOT[s])} />,
          hint: b.by[s],
          onSelect: () => onWindow(from, to, s),
        })),
      },
    );
    if (absolute) menu.push({ label: h.reset, icon: <RotateCcw size={14} />, separatorBefore: true, onSelect: onReset });
  }
  return (
    <section aria-label={h.title} className="rounded-xl border bg-card px-3 pb-2 pt-2.5 shadow-panel">
      <div className="mb-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-small">
        <span className="font-medium">{h.title}</span>
        <span className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
          {present.map((s) => (
            <button
              key={s}
              type="button"
              aria-pressed={kept.includes(s)}
              onClick={() => onStatus(s)}
              title={h.filter}
              className={cn(
                "flex items-center gap-1 rounded px-1 text-muted-foreground hover:text-foreground",
                kept.length > 0 && !kept.includes(s) && "opacity-50",
                kept.includes(s) && "text-foreground",
              )}
            >
              <span className={cn("size-2 rounded-sm", DOT[s])} />
              {t.journal.status[s as keyof typeof t.journal.status] ?? s}
            </button>
          ))}
        </span>
        <span className="ml-auto flex items-center gap-2 text-faint">
          {!absolute && n > 0 && <span className="hidden sm:inline">{h.hint}</span>}
          {absolute && (
            <button type="button" onClick={onReset} className="rounded-md border px-2 py-0.5 text-muted-foreground hover:bg-surface hover:text-foreground">
              {h.reset}
            </button>
          )}
        </span>
      </div>
      <div ref={box} className="relative" onPointerLeave={() => setHover(undefined)}>
        <ContextMenu items={menu} label={h.menu} onOpenChange={(open) => !open && setMenuAt(undefined)}>
        <svg
          onContextMenu={(e) => {
            if (!n) return e.preventDefault();
            setDrag(undefined);
            setMenuAt(at(e));
          }}
          width={width}
          height={H}
          role="img"
          aria-label={h.title}
          className="block cursor-crosshair touch-none select-none"
          onPointerDown={down}
          onPointerMove={move}
          onPointerUp={up}
          onPointerCancel={() => setDrag(undefined)}
        >
          {buckets.map((b, i) => {
            let y = H;
            return (
              <g key={b.t} opacity={hover === i || hover === undefined ? 1 : 0.75}>
                {ORDER.filter((s) => b.by[s]).map((s) => {
                  const hh = Math.max(1, (b.by[s] / max) * (H - 2));
                  y -= hh;
                  return <rect key={s} x={i * bw + (bw > 4 ? 0.5 : 0)} y={y} width={Math.max(1, bw - (bw > 4 ? 1 : 0))} height={hh} className={FILL[s]} />;
                })}
              </g>
            );
          })}
          {drag?.moved && (
            <rect
              x={Math.min(drag.a, drag.b) * bw}
              y={0}
              width={(Math.abs(drag.b - drag.a) + 1) * bw}
              height={H}
              className="fill-primary/10 stroke-primary/40"
            />
          )}
          {menuAt !== undefined && <rect x={menuAt * bw} y={0} width={Math.max(1, bw)} height={H} className="pointer-events-none fill-primary/10 stroke-primary/40" />}
        </svg>
        </ContextMenu>
        {tip && (
          <div
            role="tooltip"
            className="pointer-events-none absolute bottom-full z-10 mb-1 min-w-32 -translate-x-1/2 rounded-lg border bg-popover px-2.5 py-1.5 text-small shadow-floating"
            style={{ left: Math.min(Math.max((hover! + 0.5) * bw, 64), Math.max(64, width - 64)) }}
          >
            <div className="mb-0.5 font-medium tabular-nums">{label(tip.t)}</div>
            {ORDER.filter((s) => tip.by[s]).map((s) => (
              <div key={s} className="flex items-center gap-1.5 tabular-nums text-muted-foreground">
                <span className={cn("size-2 rounded-sm", DOT[s])} />
                <span className="flex-1">{t.journal.status[s as keyof typeof t.journal.status] ?? s}</span>
                <span className="text-foreground">{tip.by[s]}</span>
              </div>
            ))}
            {!totals[hover!] && <div className="text-faint">{h.empty}</div>}
          </div>
        )}
      </div>
      {n > 0 && (
        <div className="mt-1 flex justify-between text-caption tabular-nums text-faint">
          <span>{label(buckets[0].t)}</span>
          <span>{label(buckets[n - 1].t)}</span>
        </div>
      )}
    </section>
  );
}
