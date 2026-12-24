import { animate, useMotionValue, useMotionValueEvent, useReducedMotionConfig, type AnimationPlaybackControls } from "motion/react";
import { createContext, useContext, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { cn } from "@/lib/utils";

// Collapse follows the height of its content: a row that comes in, a panel that opens or closes moves
// the rest down smoothly instead of jumping. At rest the height is auto; a change runs a spring from the
// old height to the new one, then the height goes back to auto. A spring and not a CSS transition: when
// the reader opens and closes fast, the spring turns around with the speed it has, a transition would
// start over with a jolt and a long tail. Code runs only while something moves; Reduce motion skips it.
//
// What moves is the way left, not the height itself: at any frame the height is that of the content less what is
// left. So when the content grows meanwhile, the way goes on over the new height and never chases it.
//
// Collapses nest: a step opens inside a list that grows. While an inner one moves, the outer ones take the height
// of their content in the same frame, whether they stand on auto or are still on their own way.

const spring = { type: "spring", visualDuration: 0.3, bounce: 0 } as const;

type Hold = (on: boolean) => void;
const Parent = createContext<Hold | null>(null);

export function Collapse({ open = true, id, className, children }: { open?: boolean; id?: string; className?: string; children: ReactNode }) {
  const hold = useContext(Parent);
  const reduce = useReducedMotionConfig();
  const outer = useRef<HTMLDivElement>(null);
  const inner = useRef<HTMLDivElement>(null);
  const openRef = useRef(open);
  const held = useRef(0); // inner collapses moving right now
  const run = useRef<AnimationPlaybackControls | null>(null);
  const last = useRef(0); // the height of the content as it was last seen
  const [initial] = useState(open ? undefined : 0);
  const left = useMotionValue(0); // the way left: the height to come to less the one on screen

  const own = useMemo<Hold>(
    () => (on) => {
      held.current += on ? 1 : -1;
      hold?.(on);
    },
    [hold],
  );

  const goal = () => (openRef.current ? last.current : 0);
  const draw = () => {
    if (run.current && outer.current) outer.current.style.height = `${Math.max(0, goal() - left.get())}px`;
  };
  useMotionValueEvent(left, "change", draw);

  const settle = () => {
    if (outer.current) outer.current.style.height = openRef.current ? "auto" : "0px";
    if (!run.current) return;
    run.current = null;
    left.jump(0);
    hold?.(false);
  };

  // go covers the way from the height on screen; a spring already running keeps its speed and turns around.
  const go = (from: number) => {
    const way = goal() - from;
    if (Math.abs(way) < 0.5 || reduce) {
      run.current?.stop();
      return settle();
    }
    const velocity = run.current ? left.getVelocity() : 0;
    if (run.current) run.current.stop();
    else hold?.(true);
    left.jump(way);
    run.current = animate(left, 0, { ...spring, velocity, onComplete: settle });
    draw();
  };
  const shown = () => goal() - (run.current ? left.get() : 0);

  useLayoutEffect(() => {
    const el = inner.current;
    if (!el) return;
    last.current = el.offsetHeight;
    const ro = new ResizeObserver(() => {
      const h = el.offsetHeight;
      const was = shown();
      const by = Math.abs(h - last.current);
      if (!by) return;
      last.current = h;
      if (!openRef.current) return;
      // an inner one moves and we go along; a pixel is what is left of rounding when it came to rest
      if (held.current > 0 || by <= 1) return draw();
      go(was);
    });
    ro.observe(el);
    return () => {
      ro.disconnect();
      if (run.current) {
        run.current.stop();
        run.current = null;
        hold?.(false);
      }
    };
  }, []); // go and settle read refs only

  useLayoutEffect(() => {
    if (openRef.current === open) return;
    // the content may be gone already when it closes: what is on screen is told from what was seen, not measured
    const from = shown();
    openRef.current = open;
    if (open) last.current = inner.current?.offsetHeight ?? 0;
    go(from);
  }, [open]);

  return (
    <Parent.Provider value={own}>
      <div ref={outer} id={id} inert={!open} aria-hidden={!open || undefined} style={{ height: initial }} className={cn("overflow-clip", open && "[overflow-clip-margin:4px]", className)}>
        <div ref={inner} className={cn("transition-opacity", open ? "duration-150" : "opacity-0 duration-75")}>
          {children}
        </div>
      </div>
    </Parent.Provider>
  );
}
