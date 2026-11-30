import {
  Bot,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  Columns3,
  Filter,
  Pause,
  RefreshCw,
  Sparkles,
  ThumbsDown,
  ThumbsUp,
  TriangleAlert,
  Wrench,
  X,
  Zap,
} from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { Button } from "../arc/button/button";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { cn } from "@/lib/utils";

// A prototype of the Journal screen on made-up data (spec 004, T003): the layout, the run panel with
// the step tree and the waterfall, the numbers, the histogram. Opened with ?kit=journal in development,
// approved by screenshots before the real screen is written. Texts are English only here.

type Status = "ok" | "failed" | "invalid" | "skipped" | "cancelled" | "running";
type Run = {
  id: string;
  at: string;
  status: Status;
  category: string;
  outcome?: { label: string; polarity: "positive" | "neutral" | "negative" };
  agent: string;
  scenario: string;
  trigger: string;
  seconds: number;
  cost: number | null;
  stuck?: boolean;
};

const AGENTS = ["alert-triage", "ticket-router", "builder", "release-notes", "invoice-check"];
const SCN: Record<string, string> = {
  "alert-triage": "triage",
  "ticket-router": "classify",
  builder: "intake",
  "release-notes": "draft",
  "invoice-check": "review",
};
const TRIG = ["event:alertmanager", "message:web", "call", "schedule", "event:raw"];
const OUTCOMES = [
  { label: "ticket created", polarity: "positive" as const },
  { label: "handed to a person", polarity: "neutral" as const },
  { label: "declined", polarity: "negative" as const },
];

// a fixed pseudo-random sequence: the same screen on every load
function rng(seed: number) {
  return () => ((seed = (seed * 1103515245 + 12345) % 2147483648) / 2147483648);
}

function makeRuns(): Run[] {
  const r = rng(7);
  const out: Run[] = [];
  for (let i = 0; i < 40; i++) {
    const agent = AGENTS[Math.floor(r() * AGENTS.length)];
    const p = r();
    const status: Status = i === 2 ? "running" : p < 0.78 ? "ok" : p < 0.88 ? "failed" : p < 0.93 ? "invalid" : p < 0.97 ? "skipped" : "cancelled";
    const o = r();
    const min = 14 * 60 + 32 - i * 7;
    out.push({
      id: Math.floor(r() * 0xffffffff).toString(16).padStart(8, "0"),
      at: `${String(Math.floor(min / 60)).padStart(2, "0")}:${String(min % 60).padStart(2, "0")}:${String(Math.floor(r() * 60)).padStart(2, "0")}`,
      status,
      category:
        status === "running" ? "running" : status !== "ok" ? "not successful" : agent === "builder" ? "conversation turn" : o < 0.7 ? "with result" : "no result",
      outcome: status === "ok" && agent !== "builder" && o < 0.7 ? OUTCOMES[Math.floor(r() * 3)] : undefined,
      agent,
      scenario: SCN[agent],
      trigger: agent === "builder" ? "message:web" : TRIG[Math.floor(r() * TRIG.length)],
      seconds: status === "running" ? 41 : Math.round((1 + r() * r() * 40) * 10) / 10,
      cost: agent === "invoice-check" && i % 3 === 0 ? null : Math.round(r() * 400) / 10000,
      stuck: i === 9,
    });
  }
  return out;
}

const STATUS_TONE: Record<Status, string> = {
  ok: "text-success",
  failed: "text-destructive",
  invalid: "text-warning",
  skipped: "text-faint",
  cancelled: "text-faint",
  running: "text-info",
};
const STATUS_BAR: Record<string, string> = { ok: "fill-success", failed: "fill-destructive", invalid: "fill-warning", other: "fill-faint" };
const POLARITY_TONE = { positive: "text-success", neutral: "text-muted-foreground", negative: "text-destructive" };

function money(v: number | null) {
  return v === null ? "–" : v === 0 ? "$0" : v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(3)}`;
}

function StatusBadge({ s }: { s: Status }) {
  return (
    <span className={cn("inline-flex items-center gap-1.5 text-[13px] font-medium", STATUS_TONE[s])}>
      <span className={cn("size-1.5 rounded-full bg-current", s === "running" && "animate-pulse")} />
      {s}
    </span>
  );
}

// Numbers of the window with deltas to the previous window of the same length (FR-032).
const NUMBERS: { label: string; value: string; delta?: string; good?: boolean; later?: boolean }[] = [
  { label: "Runs", value: "1,284", delta: "+12%" },
  { label: "Success", value: "94.2%", delta: "−1.8 pt", good: false },
  { label: "p50 / p95", value: "3.1 s · 18 s", delta: "+9%", good: false },
  { label: "Tokens", value: "4.2M" },
  { label: "Cost", value: "$12.40", delta: "+6%", good: false },
  { label: "Positive", value: "61%", delta: "+4 pt", good: true, later: true },
  { label: "Cost of usefulness", value: "$0.016", later: true },
  { label: "No result", value: "8.3%", later: true },
  { label: "Stuck", value: "0.3%" },
];

function NumberStrip() {
  return (
    <div className="grid grid-cols-2 gap-px overflow-hidden rounded-xl border bg-border sm:grid-cols-3 xl:grid-cols-9">
      {NUMBERS.map((n, i) => (
        // nine numbers: the last one spans the row of two on a phone
        <div key={n.label} className={cn("bg-card px-3 py-2.5", i === NUMBERS.length - 1 && "max-sm:col-span-2")}>
          <div className="flex items-center gap-1 text-[12px] text-faint">
            {n.label}
            {n.later && <span className="rounded bg-surface px-1 text-[10px]">S3a</span>}
          </div>
          <div className="mt-0.5 flex items-baseline gap-1.5">
            <span className="text-[17px] font-semibold tabular-nums">{n.value}</span>
            {n.delta && (
              <span className={cn("text-[12px] tabular-nums", n.good === undefined ? "text-faint" : n.good ? "text-success" : "text-destructive")}>
                {n.delta}
              </span>
            )}
          </div>
        </div>
      ))}
    </div>
  );
}

// Runs over time in bars by status; dragging selects a range (FR-040).
function Histogram() {
  const r = rng(3);
  const buckets = Array.from({ length: 48 }, (_, i) => {
    const base = 12 + Math.round(18 * Math.sin(i / 7) ** 2 + r() * 10);
    return { ok: base, failed: Math.round(r() * (i > 30 && i < 35 ? 9 : 2)), invalid: Math.round(r() * 1.5), other: Math.round(r() * 1.2) };
  });
  const max = Math.max(...buckets.map((b) => b.ok + b.failed + b.invalid + b.other));
  const [sel] = useState<[number, number]>([31, 35]);
  const W = 100 / buckets.length;
  return (
    <div className="rounded-xl border bg-card p-3">
      <div className="mb-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-[12px] text-muted-foreground">
        <span className="font-medium text-foreground">Runs over time</span>
        {(["ok", "failed", "invalid", "other"] as const).map((k) => (
          <button key={k} className="inline-flex items-center gap-1.5 hover:text-foreground">
            <svg width="8" height="8" aria-hidden>
              <rect width="8" height="8" rx="2" className={STATUS_BAR[k]} />
            </svg>
            {k}
          </button>
        ))}
        <span className="ml-auto text-faint">bar = 30 min · drag to zoom</span>
      </div>
      <svg viewBox="0 0 100 40" preserveAspectRatio="none" className="h-24 w-full" role="img" aria-label="Runs over time">
        <rect x={sel[0] * W} width={(sel[1] - sel[0]) * W} y="0" height="40" className="fill-foreground/[0.06]" />
        {buckets.map((b, i) => {
          let y = 40;
          return (["ok", "failed", "invalid", "other"] as const).map((k) => {
            const h = (b[k] / max) * 38;
            y -= h;
            return h > 0 ? <rect key={k + i} x={i * W + W * 0.12} width={W * 0.76} y={y} height={h} className={STATUS_BAR[k]} /> : null;
          });
        })}
      </svg>
      <div className="mt-1 flex justify-between text-[11px] tabular-nums text-faint">
        <span>Nov 29 15:00</span>
        <span>21:00</span>
        <span>03:00</span>
        <span>09:00</span>
        <span>Nov 30 14:30</span>
      </div>
    </div>
  );
}

const FACETS: { title: string; values: [string, number, boolean?][] }[] = [
  { title: "Status", values: [["ok", 1209, true], ["failed", 52], ["invalid", 11], ["skipped", 9], ["cancelled", 3]] },
  { title: "Category", values: [["with result", 702], ["no result", 107], ["conversation turn", 388], ["not successful", 75], ["running", 4], ["stuck", 4]] },
  { title: "Agent", values: AGENTS.map((a, i) => [a, [412, 301, 388, 96, 87][i]]) },
  { title: "Trigger", values: [["event:alertmanager", 405], ["message:web", 388], ["call", 211], ["schedule", 192], ["event:raw", 88]] },
  { title: "Model", values: [["gpt-x-mini", 702], ["coding", 388], ["reasoning-l", 194]] },
];

function Facets() {
  return (
    <div className="space-y-4">
      {FACETS.map((f) => (
        <div key={f.title}>
          <button className="mb-1 flex w-full items-center justify-between text-[12px] font-medium text-muted-foreground">
            {f.title}
            <ChevronDown size={13} />
          </button>
          {f.values.map(([v, n, on]) => (
            <label key={v} className="group flex cursor-pointer items-center gap-2 rounded-md px-1.5 py-1 text-[13px] hover:bg-surface">
              <span className={cn("grid size-3.5 place-items-center rounded border", on ? "border-primary bg-primary" : "border-border-strong")}>
                {on && <span className="size-1.5 rounded-sm bg-primary-foreground" />}
              </span>
              <span className="min-w-0 flex-1 truncate">{v}</span>
              <span className="hidden text-[11px] text-faint group-hover:inline">only · exclude</span>
              <span className="text-[12px] tabular-nums text-faint group-hover:hidden">{n}</span>
            </label>
          ))}
        </div>
      ))}
    </div>
  );
}

function Toolbar({ onFilters }: { onFilters: () => void }) {
  const [win, setWin] = useState("24h");
  return (
    <div className="flex flex-wrap items-center gap-2">
      <h1 className="mr-2 text-[17px] font-semibold">Journal</h1>
      <span className="lg:hidden">
        <Button variant="secondary" size="sm" onClick={onFilters}>
          <Filter size={14} /> Filters · 1
        </Button>
      </span>
      <div className="ml-auto flex items-center gap-2">
        <SegmentedControl
          label="Window"
          value={win}
          onValueChange={setWin}
          options={[
            { value: "1h", label: "1 h" },
            { value: "24h", label: "24 h" },
            { value: "7d", label: "7 d" },
            { value: "30d", label: "30 d" },
          ]}
        />
        <button className="hidden items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-[13px] sm:inline-flex">
          <span className="size-1.5 rounded-full bg-success" /> Live
        </button>
        <button aria-label="Pause" className="hidden rounded-md border p-1.5 text-muted-foreground sm:block">
          <Pause size={14} />
        </button>
        <button aria-label="Refresh" className="rounded-md border p-1.5 text-muted-foreground">
          <RefreshCw size={14} />
        </button>
        <button aria-label="Columns" className="hidden rounded-md border p-1.5 text-muted-foreground sm:block">
          <Columns3 size={14} />
        </button>
      </div>
    </div>
  );
}

const COLS = "grid-cols-[72px_96px_minmax(0,1.1fr)_minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,0.8fr)_minmax(0,1fr)_64px_72px]";
// with the run panel open the feed keeps the columns that tell runs apart
const COMPACT = "grid-cols-[72px_96px_minmax(0,1fr)_minmax(0,1fr)_64px_72px]";

function Feed({ runs, selected, onSelect, compact }: { runs: Run[]; selected?: string; onSelect: (id: string) => void; compact: boolean }) {
  const cols = compact ? COMPACT : COLS;
  return (
    <div className="min-w-0 overflow-hidden rounded-xl border bg-card">
      {/* wide: a table */}
      <div className={cn("hidden gap-3 border-b px-3 py-2 text-[12px] text-faint md:grid", cols)}>
        <span>Time</span>
        <span>Status</span>
        {!compact && <span>Category</span>}
        <span>{compact ? "Agent" : "Outcome"}</span>
        <span>{compact ? "Outcome" : "Agent"}</span>
        {!compact && <span>Scenario</span>}
        {!compact && <span>Trigger</span>}
        <span className="text-right">Duration</span>
        <span className="text-right">Cost</span>
      </div>
      {runs.map((r) => (
        <button
          key={r.id}
          onClick={() => onSelect(r.id)}
          className={cn(
            "w-full border-b text-left last:border-b-0 hover:bg-surface",
            selected === r.id && "bg-surface shadow-[inset_2px_0_0_var(--primary)]",
            r.stuck && "bg-warning/10",
          )}
        >
          <div className={cn("hidden items-center gap-3 px-3 py-2 text-[13px] md:grid", cols)}>
            <span className="tabular-nums text-muted-foreground">{r.at}</span>
            <StatusBadge s={r.status} />
            {!compact && <span className="truncate text-muted-foreground">{r.stuck ? <span className="text-warning">stuck</span> : r.category}</span>}
            {compact && <span className="truncate font-medium">{r.agent}</span>}
            <span className={cn("truncate", r.outcome ? POLARITY_TONE[r.outcome.polarity] : "text-faint")}>
              {compact && r.stuck ? <span className="text-warning">stuck</span> : (r.outcome?.label ?? "–")}
            </span>
            {!compact && <span className="truncate font-medium">{r.agent}</span>}
            {!compact && <span className="truncate text-muted-foreground">{r.scenario}</span>}
            {!compact && <span className="truncate text-muted-foreground">{r.trigger}</span>}
            <span className="text-right tabular-nums">{r.seconds} s</span>
            <span className="text-right tabular-nums">{money(r.cost)}</span>
          </div>
          {/* narrow: two lines a run */}
          <div className="px-3 py-2.5 md:hidden">
            <div className="flex items-center gap-2 text-[14px]">
              <StatusBadge s={r.status} />
              <span className="min-w-0 flex-1 truncate font-medium">{r.agent}</span>
              <span className="tabular-nums text-muted-foreground">{money(r.cost)}</span>
            </div>
            <div className="mt-0.5 flex items-center gap-2 text-[12px] text-faint">
              <span className="tabular-nums">{r.at}</span>
              <span className="truncate">
                {r.scenario} · {r.trigger}
              </span>
              <span className="ml-auto tabular-nums">{r.seconds} s</span>
            </div>
          </div>
        </button>
      ))}
    </div>
  );
}

// Steps of one run: engine stages by attempt, inside the model stage model and tool calls (FR-042).
type Step = {
  id: string;
  name: string;
  kind: "stage" | "model" | "tool" | "reasoning" | "action" | "delivery";
  depth: number;
  start: number;
  end: number;
  cost?: number;
  tokens?: number;
  status?: "ok" | "failed" | "interrupted";
  event?: string;
  heavy?: boolean;
};

const STEPS: Step[] = [
  { id: "s1", name: "accepted → filtering", kind: "stage", depth: 0, start: 0, end: 0.02 },
  { id: "s2", name: "preparing", kind: "stage", depth: 0, start: 0.02, end: 0.15 },
  { id: "s3", name: "modeling · attempt 1", kind: "stage", depth: 0, start: 0.15, end: 4.1, status: "failed", cost: 0.0021, tokens: 3120 },
  { id: "s4", name: "gpt-x-mini", kind: "model", depth: 1, start: 0.16, end: 2.2, cost: 0.0021, tokens: 3120 },
  { id: "s5", name: "metrics.query", kind: "tool", depth: 1, start: 2.25, end: 4.1, status: "failed", event: "tool timed out" },
  { id: "s6", name: "modeling · attempt 2", kind: "stage", depth: 0, start: 5.1, end: 14.9, cost: 0.0103, tokens: 11480 },
  { id: "s7", name: "gpt-x-mini", kind: "model", depth: 1, start: 5.12, end: 7.0, cost: 0.0022, tokens: 3300 },
  { id: "s8", name: "metrics.query", kind: "tool", depth: 1, start: 7.05, end: 8.1 },
  { id: "s9", name: "logs.search", kind: "tool", depth: 1, start: 7.06, end: 9.4 },
  { id: "s10", name: "reasoning", kind: "reasoning", depth: 1, start: 9.45, end: 9.5 },
  { id: "s11", name: "gpt-x-mini", kind: "model", depth: 1, start: 9.5, end: 14.9, cost: 0.0081, tokens: 8180, heavy: true },
  { id: "s12", name: "validating", kind: "stage", depth: 0, start: 14.9, end: 14.95 },
  { id: "s13", name: "executing", kind: "stage", depth: 0, start: 14.95, end: 16.1 },
  { id: "s14", name: "tracker.create_issue", kind: "action", depth: 1, start: 14.96, end: 16.1 },
  { id: "s15", name: "responding", kind: "stage", depth: 0, start: 16.1, end: 16.6 },
  { id: "s16", name: "chat · thread", kind: "delivery", depth: 1, start: 16.12, end: 16.6 },
  { id: "s17", name: "recording", kind: "stage", depth: 0, start: 16.6, end: 16.65 },
];
const TOTAL = 16.65;

const KIND_ICON: Record<Step["kind"], ReactNode> = {
  stage: <span className="size-1.5 rounded-full bg-border-strong" />,
  model: <Sparkles size={13} className="text-tone-violet" />,
  tool: <Wrench size={13} className="text-tone-teal" />,
  reasoning: <Bot size={13} className="text-faint" />,
  action: <Zap size={13} className="text-tone-amber" />,
  delivery: <ChevronRight size={13} className="text-tone-sky" />,
};

function StepTree({ selected, onSelect, waterfall }: { selected: string; onSelect: (id: string) => void; waterfall: boolean }) {
  return (
    <div className="text-[13px]">
      {waterfall && (
        <div className="mb-1 ml-[45%] flex justify-between pr-1 text-[11px] tabular-nums text-faint">
          <span>0 s</span>
          <span>5 s</span>
          <span>10 s</span>
          <span>16.6 s</span>
        </div>
      )}
      {STEPS.map((s) => (
        <button
          key={s.id}
          onClick={() => onSelect(s.id)}
          className={cn(
            "flex w-full items-center gap-2 rounded-md px-2 py-1 text-left hover:bg-surface",
            selected === s.id && "bg-surface shadow-[inset_0_0_0_1px_var(--border-strong)]",
          )}
        >
          <span className={cn("flex min-w-0 items-center gap-1.5", waterfall ? "w-[45%] shrink-0" : "flex-1")} style={{ paddingLeft: s.depth * 16 }}>
            <span className="grid size-4 shrink-0 place-items-center">{KIND_ICON[s.kind]}</span>
            <span className={cn("truncate", s.kind === "stage" ? "text-muted-foreground" : "font-medium", s.status === "failed" && "text-destructive")}>
              {s.name}
            </span>
            {s.event && (
              <span title={s.event} className="shrink-0 text-warning">
                <TriangleAlert size={12} />
              </span>
            )}
            {s.heavy && <span className="shrink-0 rounded bg-warning/15 px-1 text-[10px] font-medium text-warning">49%</span>}
          </span>
          {waterfall ? (
            <span className="relative h-3 flex-1">
              <span
                className={cn(
                  "absolute inset-y-0 rounded-sm",
                  s.status === "failed" ? "bg-destructive/70" : s.kind === "stage" ? "bg-border-strong" : s.kind === "model" ? "bg-tone-violet/70" : "bg-tone-teal/70",
                )}
                style={{ left: `${(s.start / TOTAL) * 100}%`, width: `max(2px, ${((s.end - s.start) / TOTAL) * 100}%)` }}
              />
            </span>
          ) : (
            <>
              <span className="w-16 shrink-0 text-right tabular-nums text-faint">{s.tokens ? `${(s.tokens / 1000).toFixed(1)}k` : ""}</span>
              <span className="w-16 shrink-0 text-right tabular-nums text-faint">{s.cost ? money(s.cost) : ""}</span>
              <span className="w-12 shrink-0 text-right tabular-nums">{(s.end - s.start).toFixed(s.end - s.start < 1 ? 2 : 1)} s</span>
            </>
          )}
        </button>
      ))}
    </div>
  );
}

function StepBody({ view }: { view: string }) {
  if (view === "json")
    return (
      <pre className="overflow-x-auto rounded-lg bg-surface p-3 font-mono text-[12px] leading-relaxed text-muted-foreground">
        {`{
  "model": "gpt-x-mini",
  "messages": [ … 4 earlier, see "whole context" … ],
  "output": {
    "summary": "p99 latency of checkout-api rose after release r-1042",
    "verdict": "incident",
    "action": { "title": "checkout-api latency after r-1042" }
  },
  "usage": { "input": 7410, "output": 770, "cost": 0.0081 }
}`}
      </pre>
    );
  return (
    <div className="space-y-3 text-[13px]">
      <div className="flex items-center gap-2 text-[12px] text-faint">
        <span>new messages of this call</span>
        <button className="ml-auto underline-offset-2 hover:underline">whole context</button>
      </div>
      <div className="rounded-lg border px-3 py-2">
        <div className="mb-1 text-[11px] font-medium text-tone-teal">tool · logs.search</div>
        <div className="font-mono text-[12px] text-muted-foreground">12 lines: "upstream timeout payments-api" since 14:21</div>
      </div>
      <div className="rounded-lg bg-surface px-3 py-2">
        <div className="mb-1 flex items-center gap-1.5 text-[11px] font-medium text-tone-violet">
          <Sparkles size={11} /> answer
        </div>
        p99 latency of checkout-api rose after release r-1042: the logs show upstream timeouts to payments-api. Verdict: incident; drafting a ticket.
      </div>
      <div className="flex items-center gap-2 text-[12px] text-faint">
        <CircleAlert size={12} /> stored 18 KB of 18 KB · masked: 1 field
      </div>
    </div>
  );
}

function RunPanel({ run, onClose, onStep }: { run: Run; onClose: () => void; onStep: (d: -1 | 1) => void }) {
  const [step, setStep] = useState("s11");
  const [mode, setMode] = useState("tree");
  const [body, setBody] = useState("chat");
  return (
    <aside className="flex min-h-0 flex-col overflow-hidden border-l bg-card max-lg:fixed max-lg:inset-0 max-lg:z-20 max-lg:border-l-0 lg:rounded-xl lg:border">
      <header className="flex items-center gap-2 border-b px-4 py-3">
        <StatusBadge s={run.status} />
        <span className="font-mono text-[13px] text-muted-foreground">{run.id}</span>
        <div className="ml-auto flex items-center gap-1">
          <button aria-label="Previous run" onClick={() => onStep(-1)} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <ChevronLeft size={16} />
          </button>
          <button aria-label="Next run" onClick={() => onStep(1)} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <ChevronRight size={16} />
          </button>
          <button aria-label="Close" onClick={onClose} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <X size={16} />
          </button>
        </div>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="grid grid-cols-2 gap-x-4 gap-y-2 border-b px-4 py-3 text-[13px] sm:grid-cols-4">
          {[
            ["Agent", `${run.agent} · ${run.scenario}`],
            ["Trigger", run.trigger],
            ["Duration", "16.6 s"],
            ["Tokens · cost", `14.6k · ${money(0.0124)}`],
          ].map(([k, v]) => (
            <div key={k} className="min-w-0">
              <div className="text-[11px] text-faint">{k}</div>
              <div className="truncate">{v}</div>
            </div>
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b px-4 py-2.5 text-[13px]">
          <span className="text-faint">Outcome</span>
          <span className="font-medium text-success">ticket created</span>
          <span className="text-faint">by action</span>
          <span className="ml-auto inline-flex items-center gap-3 text-faint">
            <span className="inline-flex items-center gap-1">
              <ThumbsUp size={13} /> 1
            </span>
            <span className="inline-flex items-center gap-1">
              <ThumbsDown size={13} /> 0
            </span>
            <button className="underline-offset-2 hover:underline">context · 10</button>
          </span>
        </div>
        <div className="px-4 py-3">
          <div className="mb-2 flex items-center gap-2">
            <SegmentedControl
              label="Steps"
              value={mode}
              onValueChange={setMode}
              options={[
                { value: "tree", label: "Tree" },
                { value: "waterfall", label: "Waterfall" },
              ]}
            />
            <span className="ml-auto text-[12px] text-faint">2 attempts of modeling</span>
          </div>
          <StepTree selected={step} onSelect={setStep} waterfall={mode === "waterfall"} />
        </div>
        <div className="border-t px-4 py-3">
          <div className="mb-2 flex items-center gap-2">
            <span className="text-[13px] font-medium">gpt-x-mini · call 2</span>
            <span className="text-[12px] text-faint">5.4 s · 8.2k tokens · {money(0.0081)}</span>
            <div className="ml-auto">
              <SegmentedControl
                label="Body"
                value={body}
                onValueChange={setBody}
                options={[
                  { value: "chat", label: "Chat" },
                  { value: "json", label: "JSON" },
                ]}
              />
            </div>
          </div>
          <StepBody view={body} />
        </div>
      </div>
    </aside>
  );
}

export default function JournalProto() {
  const runs = useMemo(makeRuns, []);
  const [sel, setSel] = useState<string | undefined>(runs[4].id);
  const [filters, setFilters] = useState(false);
  const run = runs.find((r) => r.id === sel);
  const step = (d: -1 | 1) => {
    const i = runs.findIndex((r) => r.id === sel);
    setSel(runs[Math.min(runs.length - 1, Math.max(0, i + d))].id);
  };
  return (
    <div className="flex h-full min-h-screen flex-col bg-background text-foreground">
      <div className="space-y-3 border-b px-4 py-3 sm:px-5">
        <Toolbar onFilters={() => setFilters(!filters)} />
        <NumberStrip />
        <Histogram />
      </div>
      <div
        className={cn(
          "grid min-h-0 flex-1 gap-3 p-3 sm:p-4",
          run ? "lg:grid-cols-[208px_minmax(0,1fr)_minmax(0,560px)]" : "lg:grid-cols-[208px_minmax(0,1fr)]",
        )}
      >
        <div className={cn("lg:block", filters ? "block" : "hidden")}>
          <Facets />
        </div>
        <Feed runs={runs} selected={sel} onSelect={setSel} compact={!!run} />
        {run && <RunPanel run={run} onClose={() => setSel(undefined)} onStep={step} />}
      </div>
    </div>
  );
}
