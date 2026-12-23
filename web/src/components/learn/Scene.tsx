import { AnimatePresence, LayoutGroup, animate, m, useMotionValue } from "motion/react";
import { ArrowLeft, ArrowRight, BookOpenText, Check, KeyRound, ListChecks, Lock, LockOpen, Mail, PencilLine, RotateCcw, SquareKanban, UserCheck, type LucideIcon } from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Button } from "../arc/button/button";
import { Cube, type CubeState } from "../agents/Cube";
import { Systems } from "../agents/Systems";
import { Approval } from "../blocks/Approval";
import { useLang } from "@/i18n";
import type { SystemItem, Wait } from "@/lib/api";
import { cn } from "@/lib/utils";
import { mcpCopy } from "./scene-copy";
import "./learn.css";

// The scene a person tries by hand at the end of the lesson about MCP. One idea is acted out by one tracker and one
// issue, and the tracker lands in the real card of the product. Every state of the scene follows from the step, so
// any step can be opened on its own.

type Sys = "tracker" | "mail" | "wiki";
const SYSTEMS: Sys[] = ["tracker", "mail", "wiki"];
const ICONS: Record<Sys, LucideIcon> = { tracker: SquareKanban, mail: Mail, wiki: BookOpenText };
const LOCK_AT = 0.6; // where the lock sits on a wire, by its length
const LAST = 5;

const OUT = [0.23, 1, 0.32, 1] as const; // arrivals
const MOVE = [0.77, 0, 0.175, 1] as const; // travel across the scene

const still = () => document.documentElement.classList.contains("reduce-motion") || matchMedia("(prefers-reduced-motion: reduce)").matches;
const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, still() ? Math.min(ms, 250) : ms));

// where an element stands in the scene by layout: a transform under way does not count
function placeOf(el: HTMLElement, root: HTMLElement) {
  let x = 0;
  let y = 0;
  for (let e: HTMLElement | null = el; e && e !== root; e = e.offsetParent as HTMLElement | null) {
    x += e.offsetLeft;
    y += e.offsetTop;
  }
  return { left: x, top: y, right: x + el.offsetWidth, width: el.offsetWidth, height: el.offsetHeight };
}

type Point = { x: number; y: number };
type Wire = { d: string; lock: Point; at: number; len: number };
type Capsule = { text: string; kind: "call" | "answer" };

export default function Scene({ onClose }: { onClose: () => void }) {
  const lang = useLang();
  const c = mcpCopy[lang];
  const [step, setStep] = useState(0);
  const [done, setDone] = useState(false);
  // the tracker turns into the card one way only: on the way back the scene stands up anew
  const [visit, setVisit] = useState(0);
  const go = (n: number) => {
    if (step === LAST && n !== LAST) setVisit((v) => v + 1);
    setDone(false);
    setStep(n);
  };
  const s = c.steps[step];

  return (
        <div className="learn flex min-h-full flex-col">
          <button type="button" onClick={onClose} className="mx-auto flex w-full max-w-[1120px] items-center gap-1.5 px-4 pb-1 pt-4 text-[13px] text-muted-foreground hover:text-foreground sm:px-6">
            <ArrowLeft size={14} aria-hidden /> {c.lesson}
          </button>

          <div className="mx-auto flex w-full max-w-[1120px] flex-1 flex-col px-4 sm:px-6">
            <div aria-live="polite" className="learn-head">
              <AnimatePresence mode="wait" initial={false}>
                <m.div key={`${step}${lang}`} initial={{ opacity: 0, y: 14 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6, transition: { duration: 0.14 } }} transition={{ duration: 0.5, ease: OUT }}>
                  <h1 className="font-display text-[30px] font-medium leading-[1.08] tracking-[-0.035em] sm:text-[44px]">{s.title}</h1>
                  <p className="mt-3 max-w-[680px] text-pretty text-[15px] leading-relaxed text-muted-foreground sm:text-[17px]">{s.text}</p>
                </m.div>
              </AnimatePresence>
            </div>
            <LayoutGroup key={visit}>
              <AnimatePresence mode="popLayout" initial={false}>
                {step < LAST ? (
                  <m.div key="scene" exit={{ opacity: 0, transition: { duration: 0.35 } }}>
                    <Stage key={lang} step={step} done={done} onDone={() => setDone(true)} c={c} />
                  </m.div>
                ) : (
                  <Landing key="landing" c={c} />
                )}
              </AnimatePresence>
            </LayoutGroup>
          </div>

          <footer className="sticky bottom-0 z-20 border-t bg-background">
            <div className="mx-auto flex h-16 w-full max-w-[1120px] items-center gap-3 px-4 sm:px-6">
              <Button variant="ghost" disabled={step === 0} onClick={() => go(step - 1)}>
                <ArrowLeft size={15} /> <span className="max-sm:sr-only">{c.back}</span>
              </Button>
              <ol className="mx-auto flex items-center">
                {c.steps.map((x, i) => (
                  <li key={i}>
                    <button type="button" aria-label={`${i + 1}. ${x.title}`} aria-current={i === step ? "step" : undefined} onClick={() => go(i)} className="learn-dot">
                      <i data-on={i <= step} data-now={i === step} />
                    </button>
                  </li>
                ))}
              </ol>
              {step < LAST ? (
                <Button variant={done ? "primary" : "secondary"} onClick={() => go(step + 1)}>
                  {c.next} <ArrowRight size={15} />
                </Button>
              ) : (
                <Button variant="secondary" onClick={() => go(0)}>
                  <RotateCcw size={15} /> {c.again}
                </Button>
              )}
            </div>
          </footer>
        </div>
  );
}

type Copy = (typeof mcpCopy)["ru"];

function Stage({ step, done, onDone, c }: { step: number; done: boolean; onDone: () => void; c: Copy }) {
  const box = useRef<HTMLDivElement>(null);
  const cubeBox = useRef<HTMLDivElement>(null);
  const sockets = useRef<Partial<Record<Sys, HTMLSpanElement | null>>>({});
  const locks = useRef<Partial<Record<Sys, HTMLSpanElement | null>>>({});
  const paths = useRef<Partial<Record<Sys, SVGPathElement | null>>>({});
  const lines = useRef<Partial<Record<Sys, SVGPathElement | null>>>({});
  const heads = useRef<Partial<Record<Sys, SVGCircleElement | null>>>({});
  const reach = useRef<Record<Sys, number>>({ tracker: 0, mail: 0, wiki: 0 }); // how far a wire is drawn, 0..1
  const capsuleBox = useRef<HTMLDivElement>(null);
  const capsuleAt = useRef(0);
  const turn = useRef(0); // a new step or a new try cancels the play under way

  const [wires, setWires] = useState<Partial<Record<Sys, Wire>>>({});
  const [size, setSize] = useState({ w: 0, h: 0 });
  const [cube, setCube] = useState<CubeState>("idle");
  const [say, setSay] = useState<string>();
  const [bump, setBump] = useState<Sys>();
  const [capsule, setCapsule] = useState<Capsule>();
  const [hot, setHot] = useState<"find" | "assign">();
  const [asked, setAsked] = useState(false);
  const [gate, setGate] = useState(false); // the change stands at the lock
  const [answer, setAnswer] = useState<"yes" | "no">();
  const [busy, setBusy] = useState(false);

  const installed = step > 1 || (step === 1 && done);
  const keyed = step > 2 || (step === 2 && done);

  // ---- the wires: measured from where the cube and the entrances stand ----
  const drawWire = useCallback((k: Sys) => {
    const line = lines.current[k];
    const head = heads.current[k];
    const path = paths.current[k];
    if (!line || !head || !path?.getAttribute("d")) return; // not measured yet
    const at = reach.current[k];
    line.style.strokeDashoffset = String(1 - at);
    line.style.opacity = at > 0.001 ? "1" : "0";
    const p = path.getPointAtLength(path.getTotalLength() * at);
    head.setAttribute("cx", String(p.x));
    head.setAttribute("cy", String(p.y));
    head.style.opacity = at > 0.02 ? "1" : "0";
  }, []);

  const drawCapsule = useCallback(() => {
    const el = capsuleBox.current;
    const path = paths.current.tracker;
    if (!el || !path?.getAttribute("d") || !box.current) return;
    const p = path.getPointAtLength(path.getTotalLength() * capsuleAt.current);
    const half = el.offsetWidth / 2;
    const x = Math.min(box.current.clientWidth - half - 6, Math.max(half + 6, p.x));
    el.style.transform = `translate(${x - half}px, ${p.y - el.offsetHeight / 2}px)`;
  }, []);

  useLayoutEffect(() => {
    const measure = () => {
      if (!box.current || !cubeBox.current) return;
      const b = { width: box.current.clientWidth, height: box.current.clientHeight };
      const q = placeOf(cubeBox.current, box.current);
      const wide = b.width >= 760;
      const next: Partial<Record<Sys, Wire>> = {};
      SYSTEMS.forEach((k, i) => {
        const el = sockets.current[k];
        if (!el) return;
        const r = placeOf(el, box.current!);
        const ex = r.left + r.width / 2;
        const ey = r.top + r.height / 2;
        let d: string;
        if (wide) {
          const sx = q.right - 6;
          const sy = q.top + q.height / 2 + (i - 1) * 9;
          const mid = (sx + ex) / 2;
          d = `M${sx} ${sy}C${mid} ${sy} ${mid} ${ey} ${ex} ${ey}`;
        } else {
          // a phone: down the gutter on the left, then into the entrance
          const sx = 34 - i * 13; // the first to leave runs on the right, so wires never cross
          const sy = q.top + q.height / 2 + 16;
          d = `M${q.left + 14} ${sy - 8}Q${sx} ${sy - 8} ${sx} ${sy + 12}L${sx} ${ey - 12}Q${sx} ${ey} ${ex} ${ey}`;
        }
        const probe = document.createElementNS("http://www.w3.org/2000/svg", "path");
        probe.setAttribute("d", d);
        const len = probe.getTotalLength();
        // on a phone the lock stands in the gutter just above its system
        let at = LOCK_AT;
        if (!wide) while (at < 0.98 && probe.getPointAtLength(len * at).y < ey - 46) at += 0.005;
        const lock = probe.getPointAtLength(len * at);
        next[k] = { d, lock: { x: lock.x, y: lock.y }, at, len };
      });
      setSize({ w: b.width, h: b.height });
      setWires(next);
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(box.current!);
    for (const k of SYSTEMS) if (sockets.current[k]) ro.observe(sockets.current[k]!.parentElement!);
    return () => ro.disconnect();
  }, []);
  // a change stops just before the lock, so the lock that holds it stays in sight
  const before = () => {
    const w = wires.tracker;
    if (!w) return LOCK_AT;
    return Math.max(0.05, w.at - (size.w >= 760 ? (capsuleBox.current?.offsetWidth ?? 130) / 2 + 26 : 38) / w.len);
  };

  useLayoutEffect(() => {
    SYSTEMS.forEach(drawWire);
    if (gate) capsuleAt.current = before();
    drawCapsule();
    // before() reads the wires of this very render
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [wires, capsule, gate, drawWire, drawCapsule]);

  const pull = useCallback(
    (k: Sys, to: number, duration: number, ease: readonly [number, number, number, number] = MOVE) =>
      new Promise<void>((resolve) => {
        animate(reach.current[k], to, {
          duration: still() ? 0 : duration,
          ease: [...ease],
          onUpdate: (v) => {
            reach.current[k] = v;
            drawWire(k);
          },
          onComplete: resolve,
        });
      }),
    [drawWire],
  );
  const send = (from: number, to: number, duration: number, ease: readonly [number, number, number, number] = MOVE) =>
    new Promise<void>((resolve) => {
      capsuleAt.current = from;
      drawCapsule();
      animate(from, to, {
        duration: still() ? 0 : duration,
        ease: [...ease],
        onUpdate: (v) => {
          capsuleAt.current = v;
          drawCapsule();
        },
        onComplete: resolve,
      });
    });

  // every step starts from its own state, wherever the person came from
  useEffect(() => {
    turn.current++;
    setCube(step === 0 ? "waiting" : "idle");
    setSay(undefined);
    setBump(undefined);
    setCapsule(undefined);
    setHot(undefined);
    setAsked(false);
    setGate(false);
    setAnswer(undefined);
    setBusy(false);
    void pull("tracker", step > 2 ? 1 : 0, 0.5);
    void pull("mail", 0, 0.3);
    void pull("wiki", 0, 0.3);
  }, [step, pull]);

  // play runs a sequence; alive says whether the person is still there
  const play = async (f: (alive: () => boolean) => Promise<void>) => {
    const mine = ++turn.current;
    setBusy(true);
    await f(() => mine === turn.current);
    if (mine === turn.current) setBusy(false);
  };

  const probe = (k: Sys) =>
    play(async (alive) => {
      setCube("waiting");
      setSay(undefined);
      await pull(k, 0.985, 0.55, [0.5, 0, 0.6, 1]);
      if (!alive()) return;
      setBump(k); // the plug hits an entrance of another shape
      setCube("broken");
      setSay(c.noFit(c.systems[k]));
      await pull(k, 0.9, 0.12, OUT);
      await wait(380);
      await pull(k, 0, 0.5);
      if (!alive()) return;
      setBump(undefined);
      onDone();
    });

  const install = () =>
    play(async (alive) => {
      onDone();
      setCube("done");
      setSay(c.installed);
      await wait(900);
      if (alive()) setCube("idle");
    });

  const open = () => {
    onDone();
    setCube("done");
    setSay(c.opened);
    void pull("tracker", 1, 0.8);
  };

  const ask = () =>
    play(async (alive) => {
      setAsked(true);
      setCube("working");
      await wait(700);
      if (!alive()) return;
      setCapsule({ text: c.fns.find, kind: "call" });
      await wait(260);
      if (!alive()) return;
      await send(0.04, 0.94, 1.1);
      if (!alive()) return;
      setCapsule(undefined);
      setHot("find");
      await wait(850);
      if (!alive()) return;
      setCapsule({ text: "OPS-311", kind: "answer" });
      await send(0.94, 0.04, 0.95);
      if (!alive()) return;
      setCapsule(undefined);
      setHot(undefined);
      setCube("done");
      setSay(c.answer);
      onDone();
    });

  const change = () =>
    play(async (alive) => {
      setAnswer(undefined);
      setSay(undefined);
      setAsked(true);
      setCube("working");
      await wait(500);
      if (!alive()) return;
      setCapsule({ text: c.fns.assign, kind: "call" });
      await wait(260);
      if (!alive()) return;
      await send(0.04, before(), 0.8, OUT);
      if (!alive()) return;
      setCube("waiting");
      setGate(true);
    });

  const decide = async (yes: boolean) => {
    await wait(260);
    void play(async (alive) => {
      setGate(false);
      if (yes) {
        setCube("working");
        await send(capsuleAt.current, 0.94, 0.6);
        if (!alive()) return;
        setCapsule(undefined);
        setHot("assign");
        setAnswer("yes");
        await wait(700);
        if (!alive()) return;
        setHot(undefined);
        setCube("done");
        setSay(c.yes);
      } else {
        await send(capsuleAt.current, 0.04, 0.7);
        if (!alive()) return;
        setCapsule(undefined);
        setAnswer("no");
        setCube("idle");
        setSay(c.no);
      }
      onDone();
    });
  };

  // ---- the key ----
  const [wrong, setWrong] = useState<Sys>();
  const drop = (p: Point): "open" | "wrong" | undefined => {
    const near = SYSTEMS.map((k) => {
      const r = locks.current[k]?.getBoundingClientRect();
      return { k, far: r ? Math.hypot(r.left - p.x, r.top - p.y) : Infinity };
    }).sort((a, b) => a.far - b.far)[0];
    if (near.far > 56) return undefined;
    if (near.k === "tracker") return "open";
    setWrong(near.k);
    setSay(c.wrongLock);
    setTimeout(() => setWrong(undefined), 500);
    return "wrong";
  };

  const change$ = useMemo<Wait>(
    () =>
      ({
        id: "w1",
        run_id: "r1",
        fingerprint: "f",
        deadline: new Date(Date.now() + 864e5).toISOString(),
        tool: "tracker.assign_issue",
        action: { [c.whyLabel]: c.why },
        change: { title: c.systems.tracker, function_title: c.fns.assign, address: "https://tracker.example.com", target: "OPS-311", acts_as: "m.orlov", recipient_title: c.assignee },
      }) as unknown as Wait,
    [c],
  );

  const todo = c.steps[step].todo;
  return (
    <div ref={box} className="learn-scene" data-step={step} data-gate={gate || undefined}>
      <svg className="learn-wires" width={size.w} height={size.h} aria-hidden>
        {SYSTEMS.map((k) => (
          <g key={k}>
            <path ref={(el) => void (paths.current[k] = el)} d={wires[k]?.d} className="learn-wire-base" style={{ opacity: installed ? 1 : 0 }} />
            <path ref={(el) => void (lines.current[k] = el)} d={wires[k]?.d} pathLength={1} className="learn-wire" />
            <circle ref={(el) => void (heads.current[k] = el)} r={6} className="learn-plug" />
          </g>
        ))}
      </svg>

      {/* the talk: the cube and what is said */}
      <section className="learn-talk">
        <div ref={cubeBox} className="learn-cube">
          <Cube name="agent" color="sky" state={cube} size={size.w >= 760 ? 164 : 84} />
        </div>
        <div className="learn-slot">
          <AnimatePresence mode="popLayout" initial={false}>
            {step === 0 && (
              <Pop key="q0">
                <Bubble mine>{c.question}</Bubble>
                <Bubble>{say ?? c.blind}</Bubble>
              </Pop>
            )}
            {step === 1 && (
              <Pop key="install">
                {done ? (
                  <Bubble>{say ?? c.installed}</Bubble>
                ) : (
                  <Button onClick={() => void install()}>
                    <ListChecks size={15} /> {c.install}
                  </Button>
                )}
              </Pop>
            )}
            {step === 2 && (
              <Pop key="key">
                {done ? (
                  <Bubble>{c.opened}</Bubble>
                ) : (
                  <>
                    <KeyChip label={c.key} hint={say ?? c.keyHint} target={() => locks.current.tracker} drop={drop} onOpen={open} />
                  </>
                )}
              </Pop>
            )}
            {step === 3 && (
              <Pop key="ask">
                {asked ? <Bubble mine>{c.question}</Bubble> : <AskButton text={c.question} onClick={() => void ask()} />}
                {say && <Bubble>{say}</Bubble>}
              </Pop>
            )}
            {step === 4 && !gate && (
              <Pop key="change">
                {asked ? <Bubble mine>{c.ask}</Bubble> : <AskButton text={c.ask} onClick={() => void change()} />}
                {say && <Bubble>{say}</Bubble>}
                {answer === "no" && !busy && (
                  <Button size="sm" variant="secondary" onClick={() => void change()}>
                    <RotateCcw size={14} /> {c.retry}
                  </Button>
                )}
              </Pop>
            )}
            {step === 4 && gate && (
              <Pop key="gate">
                <Approval wait={change$} onAnswer={decide} />
              </Pop>
            )}
          </AnimatePresence>
        </div>
      </section>

      {/* the systems and their entrances */}
      <section className="learn-systems">
        {SYSTEMS.map((k, i) => {
          const Icon = ICONS[k];
          const far = step > 2 && k !== "tracker";
          const fns: { id: string; text: string; change?: boolean }[] =
            k === "tracker"
              ? [{ id: "find", text: c.fns.find }, { id: "assign", text: c.fns.assign, change: true }]
              : k === "mail"
                ? [{ id: "read", text: c.fns.read }, { id: "send", text: c.fns.send, change: true }]
                : [{ id: "page", text: c.fns.page }];
          const body = (
            <>
              <span className="flex items-center gap-2 text-[14px] font-medium">
                <Icon size={16} className="text-muted-foreground" aria-hidden /> {c.systems[k]}
              </span>
              {k === "tracker" ? (
                <span className="learn-ticket" data-hot={hot !== undefined || undefined}>
                  <i className="size-1.5 shrink-0 rounded-full bg-destructive" />
                  <span className="font-mono text-[12px]">OPS-311</span>
                  <span className="min-w-0 truncate">{c.ticket}</span>
                  <span className={cn("learn-who ml-auto shrink-0 text-[12px]", step === 4 && answer === "yes" ? "font-medium text-success" : "text-faint")}>
                    {step === 4 && answer === "yes" ? c.assignee : c.nobody}
                  </span>
                </span>
              ) : (
                <span className="mt-1 block text-[13px] text-muted-foreground">{c.inside[k]}</span>
              )}
              <span className="learn-fns" data-open={installed || undefined} style={{ transitionDelay: installed ? `${i * 110}ms` : "0ms" }}>
                <span>
                  {fns.map((f) => (
                    <span key={f.id} className="learn-fn" data-hot={(k === "tracker" && hot === f.id) || undefined}>
                      {f.change ? <PencilLine size={12} aria-hidden /> : <BookOpenText size={12} aria-hidden />} {f.text}
                    </span>
                  ))}
                </span>
              </span>
            </>
          );
          return (
            <m.div
              key={k}
              layoutId={k === "tracker" ? "tracker" : undefined}
              layoutDependency={0}
              className="learn-system"
              data-far={far || undefined}
              animate={bump === k ? { x: [0, 7, -3, 0] } : { x: 0 }}
              transition={{ x: { duration: 0.4 }, layout: { duration: 0.7, ease: MOVE } }}
            >
              <span ref={(el) => void (sockets.current[k] = el)} className="learn-socket" data-mcp={installed || undefined} style={{ transitionDelay: installed ? `${i * 110}ms` : "0ms" }}>
                <span className="learn-socket-old">
                  <OldEntrance kind={k} />
                </span>
                <span className="learn-socket-new" />
              </span>
              {step === 0 ? (
                <button type="button" className="learn-system-body learn-touch" disabled={busy} onClick={() => void probe(k)}>
                  {body}
                </button>
              ) : (
                <div className="learn-system-body">{body}</div>
              )}
            </m.div>
          );
        })}
      </section>

      {/* the locks stand on the wires: the key goes here and a change waits here */}
      {SYSTEMS.map((k, i) => {
        const at = wires[k]?.lock;
        const isOpen = k === "tracker" && keyed;
        const LockIcon = isOpen ? (gate ? UserCheck : LockOpen) : Lock;
        return (
          at && (
            <span key={k} ref={(el) => void (locks.current[k] = el)} className="learn-lock-at" style={{ left: at.x, top: at.y }} aria-hidden>
              <span
                className="learn-lock"
                data-shown={step >= 2 || undefined}
                data-open={isOpen || undefined}
                data-gate={(gate && k === "tracker") || undefined}
                data-want={(step === 2 && !done && k === "tracker") || undefined}
                data-wrong={wrong === k || undefined}
                style={{ transitionDelay: step === 2 && !done ? `${i * 70}ms` : "0ms" }}
              >
                <LockIcon size={15} />
              </span>
            </span>
          )
        );
      })}

      <AnimatePresence>
        {capsule && (
          <div ref={capsuleBox} key={capsule.kind} className="learn-capsule-at" aria-hidden>
            <m.span className="learn-capsule" data-kind={capsule.kind} initial={{ opacity: 0, scale: 0.9 }} animate={{ opacity: 1, scale: 1 }} transition={{ duration: 0.22, ease: OUT }}>
              {capsule.kind === "answer" ? <Check size={13} /> : null}
              {capsule.text}
            </m.span>
          </div>
        )}
      </AnimatePresence>

      <p className="learn-todo" data-hidden={done || asked || undefined}>
        <i /> {todo}
      </p>
    </div>
  );
}

const Pop = ({ children, ref }: { children: ReactNode; ref?: React.Ref<HTMLDivElement> }) => (
  <m.div
    ref={ref}
    className="flex w-full flex-col items-start gap-2"
    initial={{ opacity: 0, y: 12 }}
    animate={{ opacity: 1, y: 0 }}
    exit={{ opacity: 0, transition: { duration: 0.12 } }}
    transition={{ duration: 0.42, ease: OUT }}
  >
    {children}
  </m.div>
);

const Bubble = ({ children, mine }: { children: ReactNode; mine?: boolean }) => (
  <m.p key={String(children)} initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.35, ease: OUT }} role={mine ? undefined : "status"} className={cn("learn-bubble", mine && "learn-bubble-mine")}>
    {children}
  </m.p>
);

const AskButton = ({ text, onClick }: { text: string; onClick: () => void }) => (
  <button type="button" onClick={onClick} className="learn-bubble learn-bubble-mine learn-touch flex items-center gap-2">
    {text} <ArrowRight size={14} aria-hidden />
  </button>
);

// The key goes to the lock by hand or by a press; it lands on the wire, never in the cube.
function KeyChip({ label, hint, target, drop, onOpen }: { label: string; hint: string; target: () => HTMLElement | null | undefined; drop: (p: Point) => "open" | "wrong" | undefined; onOpen: () => void }) {
  const el = useRef<HTMLButtonElement>(null);
  const x = useMotionValue(0);
  const y = useMotionValue(0);
  const scale = useMotionValue(1);
  const gone = useRef(false);
  const dragged = useRef(false); // letting go after a drag is not a press
  const fly = async () => {
    const a = el.current?.getBoundingClientRect();
    const b = target()?.getBoundingClientRect();
    if (!a || !b || gone.current) return;
    gone.current = true;
    const o = { duration: still() ? 0 : 0.5, ease: [...MOVE] as [number, number, number, number] };
    await Promise.all([
      animate(x, x.get() + b.left + b.width / 2 - a.left - a.width / 2, o),
      animate(y, y.get() + b.top + b.height / 2 - a.top - a.height / 2, o),
      animate(scale, 0.35, o),
    ]);
    onOpen();
  };
  return (
    <>
      <m.button
        ref={el}
        type="button"
        drag
        dragMomentum={false}
        style={{ x, y, scale }}
        whileDrag={{ cursor: "grabbing" }}
        onPointerDown={() => (dragged.current = false)}
        onDragStart={() => (dragged.current = true)}
        onTap={() => !dragged.current && void fly()}
        onDragEnd={() => {
          const r = el.current!.getBoundingClientRect();
          if (drop({ x: r.left + r.width / 2, y: r.top + r.height / 2 }) === "open") return void fly();
          const back = { type: "spring", stiffness: 260, damping: 26 } as const;
          void animate(x, 0, back);
          void animate(y, 0, back);
        }}
        className="learn-key learn-touch"
      >
        <KeyRound size={16} aria-hidden /> {label}
      </m.button>
      <p className="text-[13px] text-faint">{hint}</p>
    </>
  );
}

// Before MCP every system has an entrance of its own shape.
function OldEntrance({ kind }: { kind: Sys }) {
  return (
    <svg viewBox="0 0 24 24" width="22" height="22" aria-hidden>
      {kind === "tracker" && <path d="M12 5 20 19H4Z" />}
      {kind === "mail" && <path d="M5 7h5v10H5zM14 7h5v10h-5z" />}
      {kind === "wiki" && <path d="M9.5 4h5v5.5H20v5h-5.5V20h-5v-5.5H4v-5h5.5Z" />}
    </svg>
  );
}

// The landing: the tracker of the scene becomes the card of the product, the real component on made-up data.
function Landing({ c, ref }: { c: Copy; ref?: React.Ref<HTMLDivElement> }) {
  const item: SystemItem = {
    kind: "system",
    name: "tracker",
    title: c.systems.tracker,
    state: "ok",
    address: "https://tracker.example.com",
    addresses: ["https://tracker.example.com"],
    fields: [{ name: "key", secret: true }],
    digest: "sha256:x",
    acts_as: "m.orlov",
    functions: [
      { name: "find", title: c.fns.find, effect: "read", undo: false, state: "ok", auto_allowed: false },
      { name: "assign", title: c.fns.assign, effect: "change", undo: true, state: "ok", auto_allowed: false, mode: "approval" },
    ],
  };
  const icons = [ListChecks, KeyRound, UserCheck];
  return (
    <m.div ref={ref} className="learn-landing" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0, transition: { duration: 0.2 } }} transition={{ duration: 0.3 }}>
      <div className="flex items-end gap-4">
        <Cube name="agent" color="sky" state="done" size={76} className="max-sm:hidden" />
        <m.div layoutId="tracker" transition={{ layout: { duration: 0.7, ease: MOVE } }} className="min-w-0 flex-1 rounded-xl border bg-card shadow-panel">
          <Systems bare items={[item]} />
        </m.div>
      </div>
      <ul className="mt-8 grid gap-x-8 gap-y-5 sm:grid-cols-3">
        {c.notes.map((n, i) => {
          const Icon = icons[i];
          return (
            <m.li key={n.title} initial={{ opacity: 0, y: 14 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.5, ease: OUT, delay: 0.55 + i * 0.12 }}>
              <h2 className="flex items-center gap-2 text-[14px] font-medium">
                <Icon size={15} className="text-[var(--tone-sky)]" aria-hidden /> {n.title}
              </h2>
              <p className="mt-1 text-[13.5px] leading-relaxed text-muted-foreground">{n.text}</p>
            </m.li>
          );
        })}
      </ul>
      <p className="mt-10 flex flex-wrap items-center gap-x-5 gap-y-2 border-t pt-5 text-[13.5px]">
        <span className="text-faint">{c.deeper}</span>
        {c.links.map((l) => (
          <a key={l.href} href={l.href} target="_blank" rel="noreferrer" className="underline decoration-[var(--border-strong)] underline-offset-4 hover:decoration-current">
            {l.label}
          </a>
        ))}
      </p>
    </m.div>
  );
}
