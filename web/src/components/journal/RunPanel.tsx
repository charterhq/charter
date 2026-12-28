import { gatheredIn } from "./gathered";
import { Check, ChevronLeft, ChevronRight, CircleStop, Copy, MessageSquare, Rows3, ThumbsDown, ThumbsUp, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "../arc/button/button";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import { Skeleton } from "../arc/skeleton/skeleton";
import { Textarea } from "../arc/textarea/textarea";
import { Approval } from "../blocks/Approval";
import { StepsDone } from "../blocks/Steps";
import { api, ApiError, type Wait } from "@/lib/api";
import { useT } from "@/i18n";
import { openAgent, openThread } from "@/lib/nav";
import { answerWait } from "@/lib/store";
import { cn } from "@/lib/utils";
import { cancelRun, STOPPABLE, journalNeighbors, journalRun, mergeEvents, mergeSteps, type JournalEvent, type JournalRun, type Neighbors, type OutcomeView, type RatingView, type RunDetail } from "@/lib/journal";
import { loadViewer } from "./StepBody";
import { StepDetail } from "./StepDetail";
import { StepTree } from "./StepTree";
import { money, runMs, seconds, shown, tokens, when } from "./format";
import { StatusBadge } from "./StatusBadge";

// A running run is polled this often for the steps that changed.
const POLL_MS = 5000;

export function eventText(e: JournalEvent, t: ReturnType<typeof useT>): string {
  const n = Number(e.data.count ?? 0);
  if (e.kind === "step.dropped") return t.journal.event.dropped(n);
  if (e.kind === "steps.truncated") return t.journal.event.truncated(n);
  if (e.kind === "usage.reconciled") return t.journal.event.reconciled;
  if (e.kind === "run.checks") return checksText(e.data, t);
  if (e.kind === "run.cancelled") return t.journal.event.cancelled(String(e.data.by ?? ""), String(e.data.reason ?? ""));
  if (e.kind === "run.failure_notice")
    return e.data.delivered ? t.journal.event.failureNotice : t.journal.event.failureNoticeLost(String(e.data.error ?? ""));
  if (e.kind === "run.gathered")
    return gatheredIn(e)
      .map((s) => t.journal.event.gathered(s.id, s.count, s.total, s.why ?? "", (s.absent ?? []).join(", ")))
      .join("; ");
  if (e.kind === "run.tools_ended") return t.journal.event.toolsEnded[String(e.data.reason)] ?? t.journal.event.toolsEnded.steps;
  if (e.kind === "run.budget") {
    const n = (k: string) => tokens(Number(e.data[k] ?? 0)) || "0";
    return t.journal.event.budget(n("limit"), n("spent"), n("needed"), String(e.data.at ?? ""), e.data.by === "installation");
  }
  if (e.kind === "usage.estimated") return t.journal.event.estimated;
  if (e.kind === "run.handed_over" && e.data.reason === "orphan") return t.journal.event.orphan;
  if (e.kind === "run.handed_over") return e.data.reason === "lost" ? t.journal.event.takenOver : t.journal.event.handedOver;
  if (e.kind === "run.warning" && e.data.reason === "bodies_limit") return t.journal.event.bodiesLimit;
  if (e.kind === "run.warning" && e.data.reason === "thread_truncated") return t.journal.event.threadCut(Number(e.data.parts));
  if (e.kind === "run.warning" && e.data.reason === "outcome_unknown") return t.journal.event.outcomeUnknown(String(e.data.outcome));
  if (e.kind === "run.warning" && e.data.reason === "outcome_not_ok") return t.journal.event.outcomeNotOk(String(e.data.outcome));
  const d = (k: string) => String(e.data[k] ?? "");
  const tl = t.journal.event.tool;
  switch (e.kind) {
    case "tool.denied":
      return tl.denied(d("function"), tl.reason[d("reason")] ?? d("reason"));
    case "tool.change_sent":
      return tl.change(d("function"), d("target") || d("recipient"), d("outcome"), d("approved_by") === "auto" ? "" : d("approved_by"), d("on_behalf"), e.data.unchecked === true);
    case "tool.server_unavailable":
      return tl.serverUnavailable(d("server"), d("reason"));
    case "tool.function_gone":
      return tl.functionGone(d("function"), d("server"));
    case "tool.access_invalid":
      return tl.accessInvalid(d("function"), d("granted_server"), d("server"));
    case "tool.not_connected":
      return tl.notConnected(d("function"));
    case "tool.outcome_unknown":
      return tl.outcomeUnknown(d("function"));
    case "tool.timeout":
      return tl.timeout(d("function"), Number(e.data.timeout_ms ?? 0));
    case "tool.secret_missing":
      return tl.secretMissing(d("server"), d("reason"));
    case "tool.script_call":
      return tl.scriptCall(d("function"), Number(e.data.duration_ms ?? 0), Number(e.data.exit ?? 0), d("digest"));
    case "tool.script_limit":
      return tl.scriptLimit(d("function"), d("limit"));
    case "tool.script_busy":
      return tl.scriptBusy(d("function"), Number(e.data.waited_ms ?? 0));
    case "tool.script_runner_missing":
      return tl.scriptRunnerMissing(d("function"), d("runtime"));
    case "tool.script_aborted":
      return tl.scriptAborted(d("function"), d("reason"));
    case "tool.script_denied":
      if (d("reason") === "more") return tl.scriptDeniedMore(d("function"), Number(e.data.count ?? 0));
      return tl.scriptDenied(d("function"), d("endpoint"), tl.reason[d("reason")] ?? d("reason"));
    case "tool.script_net":
      return tl.scriptNet(d("function"), d("endpoint"), Number(e.data.requests ?? 0), Number(e.data.denied ?? 0), statusList(e.data.statuses));
    case "tool.script_limit_clamped":
      return tl.scriptClamped(d("function"), d("limit"));
  }
  return e.kind;
}

// statusList is the HTTP statuses a system answered a call, each once: "200, 404".
function statusList(v: unknown): string {
  return Array.isArray(v) ? [...new Set(v.map(String))].join(", ") : "";
}

// checksText says what a check of the result found: problems or none, warnings and what it counted.
function checksText(data: Record<string, unknown>, t: ReturnType<typeof useT>): string {
  const c = t.journal.event.checks;
  const list = (k: string) => (Array.isArray(data[k]) ? (data[k] as unknown[]).map(String) : []);
  const attempt = Number(data.attempt ?? 1);
  const problems = list("problems");
  const parts = [problems.length ? c.problems(attempt, problems.join("; ")) : c.clean(attempt)];
  const warnings = list("warnings");
  if (warnings.length) parts.push(c.warnings(warnings.join("; ")));
  const counts = data.counts && typeof data.counts === "object" ? Object.entries(data.counts as Record<string, number>) : [];
  if (counts.length) parts.push(c.counts(counts.map(([k, n]) => `${k || "–"} ${n}`).join(", ")));
  const q = (data.quotes ?? {}) as { checked?: number; by_outcome?: Record<string, number> };
  if (q.checked) parts.push(c.quotes(q.checked, q.checked - Number(q.by_outcome?.found ?? 0)));
  return parts.join(" · ");
}

// Neighbors of runs already asked: stepping back to a run shows them at once.
const neighborCache = new Map<string, Neighbors>();
// the details of finished runs, so opening one again draws it at once; a run still going is asked anew
const detailCache = new Map<string, RunDetail>();
const DETAIL_CACHE = 50;
function rememberNeighbors(id: string, v: Neighbors) {
  neighborCache.set(id, v);
  if (neighborCache.size > 200) neighborCache.delete(neighborCache.keys().next().value!);
}

// NeighborList is the runs before and after a run of the same object or conversation.
function NeighborList({ id, onOpen, now }: { id: string; onOpen: (r: JournalRun) => void; now: number }) {
  const t = useT();
  const p = t.journal.panel;
  // the last answer, possibly of the previous run: it stays, dimmed, until the next one comes, so
  // stepping through runs redraws the block once instead of blinking through a skeleton
  const [n, setN] = useState<{ id: string; v?: Neighbors; failed?: boolean }>(() => {
    const v = neighborCache.get(id);
    return v ? { id, v } : { id: "" };
  });
  useEffect(() => {
    let live = true;
    const hit = neighborCache.get(id);
    if (hit) {
      setN({ id, v: hit });
      return;
    }
    journalNeighbors(id).then(
      (v) => {
        rememberNeighbors(id, v);
        if (live) setN({ id, v });
      },
      () => live && setN({ id, failed: true }),
    );
    return () => {
      live = false;
    };
  }, [id]);
  const by = n.v?.by;
  const head = (
    <>
      <div className="truncate text-ui font-medium">{by ? p.neighborsBy(by.kind, by.key) : p.neighbors}</div>
      <div className="mb-2 text-small text-faint">{p.neighborsHint}</div>
    </>
  );
  if (!n.id)
    return (
      <>
        {head}
        <Skeleton lines={1} label={p.neighbors} />
      </>
    );
  const stale = n.id !== id;
  const wrap = (body: React.ReactNode) => (
    <div className="transition-opacity duration-150" style={{ opacity: stale ? 0.5 : 1 }} aria-busy={stale}>
      {head}
      {body}
    </div>
  );
  if (n.failed) return wrap(<div className="text-ui text-destructive">{p.neighborsFailed}</div>);
  if (!n.v!.before.length && !n.v!.after.length) return wrap(<div className="text-ui text-faint">{p.noNeighbors}</div>);
  const list = (title: string, runs: JournalRun[]) =>
    runs.length > 0 && (
      <div>
        <div className="mb-1 text-caption text-faint">{title}</div>
        <ul>
          {runs.map((r) => (
            <li key={r.id}>
              <button
                type="button"
                onClick={() => onOpen(r)}
                className="grid w-full grid-cols-[minmax(84px,auto)_minmax(0,1fr)_64px] items-center gap-2 rounded-md px-2 py-1 text-left text-ui hover:bg-surface"
              >
                <StatusBadge s={shown(r)} />
                <span className="truncate text-muted-foreground">{when(r.received_at)}</span>
                <span className="text-right tabular-nums">{seconds(runMs(r, now))}</span>
              </button>
            </li>
          ))}
        </ul>
      </div>
    );
  return wrap(
    <div className="space-y-2">
      {list(p.before, n.v!.before)}
      {list(p.after, n.v!.after)}
    </div>,
  );
}

const POLARITY_DOT: Record<string, string> = { positive: "bg-success", negative: "bg-destructive", neutral: "bg-faint" };

// OutcomeBlock is the result of the run, who set it, and every result set, the ones a stronger source
// outweighed among them.
function OutcomeBlock({ outcome, history }: { outcome: OutcomeView | null; history: OutcomeView[] }) {
  const t = useT();
  const p = t.journal.panel;
  const words = (o: OutcomeView) => o.label ?? o.id;
  return (
    <div className="border-b px-4 py-3 text-ui">
      <div className="mb-1 text-caption text-faint">{p.outcome}</div>
      {outcome ? (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
          <span className={cn("size-2 rounded-full", POLARITY_DOT[outcome.polarity])} />
          <span className="font-medium" title={outcome.id}>
            {words(outcome)}
          </span>
          <span className="text-muted-foreground">{t.journal.polarity[outcome.polarity]}</span>
          <span className="text-faint">· {p.outcomeVia(t.journal.source[outcome.source] ?? outcome.source)}</span>
        </div>
      ) : (
        <div className="text-faint">{p.noOutcome}</div>
      )}
      {history.length > 1 && (
        <details className="mt-1.5">
          <summary className="cursor-pointer select-none text-small text-muted-foreground">{p.history}</summary>
          <ul className="mt-1 space-y-0.5">
            {history.map((h, i) => (
              <li key={i} className={cn("flex items-center gap-2 text-small", !h.accepted && "text-faint")}>
                <span className={cn("size-1.5 rounded-full", POLARITY_DOT[h.polarity])} />
                <span className="truncate" title={h.id}>
                  {words(h)}
                </span>
                <span className="text-faint">{t.journal.source[h.source] ?? h.source}</span>
                <span className="ml-auto shrink-0">{h.accepted ? p.accepted : p.rejected}</span>
                <span className="shrink-0 tabular-nums text-faint">{when(h.at)}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

// RatingsBlock is the current rating of every person who rated the answer, and all their ratings.
function RatingsBlock({ ratings }: { ratings: RatingView[] }) {
  const t = useT();
  const p = t.journal.panel;
  const current = new Map<string, RatingView>();
  for (const r of ratings) current.set(r.person, r);
  const thumb = (v: RatingView["value"]) =>
    v === "up" ? (
      <ThumbsUp size={12} className="shrink-0 text-success" aria-label={t.blocks.goodResponse} />
    ) : v === "down" ? (
      <ThumbsDown size={12} className="shrink-0 text-destructive" aria-label={t.blocks.badResponse} />
    ) : null;
  const shown = [...current.values()].filter((r) => r.value);
  return (
    <div className="border-b px-4 py-3 text-ui">
      <div className="mb-1 text-caption text-faint" title={p.ratingsHint}>
        {p.ratings}
      </div>
      {shown.length > 0 ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
          {shown.map((r) => (
            <span key={r.person} className="flex min-w-0 items-center gap-1.5">
              {thumb(r.value)}
              <span className="truncate">{r.person}</span>
            </span>
          ))}
        </div>
      ) : (
        <div className="text-faint">{p.noRatings}</div>
      )}
      {ratings.length > 1 && (
        <details className="mt-1.5">
          <summary className="cursor-pointer select-none text-small text-muted-foreground">{p.ratingsHistory}</summary>
          <ul className="mt-1 space-y-0.5">
            {ratings.map((r, i) => (
              <li key={i} className={cn("flex items-center gap-2 text-small", r.revoked && "text-faint")}>
                {thumb(r.value)}
                <span className="truncate">{r.person}</span>
                {r.revoked && <span className="text-faint">{p.revoked}</span>}
                <span className="ml-auto shrink-0 tabular-nums text-faint">{when(r.at)}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}

// An action that waits for a person and has no object to answer it on is answered here, by whoever may. The poll
// of the run says how it ended.
function OpenWait({ id, own, text }: { id: string; own: boolean; text: string }) {
  const [wait, setWait] = useState<Wait>();
  const [done, setDone] = useState(false);
  useEffect(() => {
    let live = true;
    // a wait over an object is answered there, but for a change with the key of the owner: it is asked in its run
    void api<Wait>("GET", `/waits/${id}`).then((w) => live && (own || w.change || w.steps) && setWait(w)).catch(() => undefined);
    return () => {
      live = false;
    };
  }, [id, own]);
  if (!wait || done) return <div className="border-b px-4 py-2.5 text-ui text-muted-foreground">{text}</div>;
  return (
    <div className="border-b px-4 py-3">
      <Approval wait={wait} onAnswer={(yes, steps) => answerWait(wait, yes, steps).then(() => setDone(true))} className="shadow-none" />
    </div>
  );
}

export function RunPanel({
  run,
  onClose,
  onStep,
  onOpen,
  step: sel,
  onStepSelect: setSel,
  view,
  onView,
}: {
  run: JournalRun;
  onClose: () => void;
  onStep: (d: -1 | 1) => void;
  onOpen: (r: JournalRun) => void;
  step?: number;
  onStepSelect: (seq: number) => void;
  view: "tree" | "waterfall";
  onView: (v: "tree" | "waterfall") => void;
}) {
  const t = useT();
  const p = t.journal.panel;
  // the last loaded detail, possibly of the previous run: it stays, dimmed, until the next one comes,
  // so switching runs redraws once instead of blinking through a skeleton
  const [shownDetail, setDetail] = useState<RunDetail | undefined>(() => detailCache.get(run.id));
  // the run whose answer is late: a flag of the previous run must not dim the next one for a frame
  const [slowFor, setSlowFor] = useState<string>();
  const slow = slowFor === run.id;
  const [failed, setFailed] = useState(false);
  const [neighbors, setNeighbors] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const asOf = useRef<string>(undefined);
  // a stop reloads the run at once instead of waiting for the next poll
  const [reload, setReload] = useState(0);
  const [stopping, setStopping] = useState(false);

  useEffect(() => {
    let live = true;
    let timer = 0;
    // a skeleton only when the next run takes long; a quick answer swaps the runs in one frame
    const slowTimer = window.setTimeout(() => live && setSlowFor(run.id), 400);
    setFailed(false);
    asOf.current = undefined;
    const load = () => {
      journalRun(run.id, asOf.current)
        .then((d) => {
          if (!live) return;
          window.clearTimeout(slowTimer);
          if (d.run.state === "done") {
            detailCache.delete(d.run.id);
            detailCache.set(d.run.id, d);
            if (detailCache.size > DETAIL_CACHE) detailCache.delete(detailCache.keys().next().value!);
          }
          setDetail((old) => (old && asOf.current && old.run.id === d.run.id ? { ...d, steps: mergeSteps(old.steps, d.steps), events: mergeEvents(old.events, d.events) } : d));
          asOf.current = d.as_of;
          setNow(Date.parse(d.as_of));
          // a run still going is asked again; a hidden tab waits until it is shown
          if (d.run.state !== "done") timer = window.setTimeout(load, POLL_MS);
        })
        .catch(() => live && setFailed(true));
    };
    load();
    return () => {
      live = false;
      window.clearTimeout(timer);
      window.clearTimeout(slowTimer);
    };
  }, [run.id, reload]);
  useEffect(() => {
    void loadViewer();
  }, []);
  // the detail on screen: the run's own, its cached copy at once, or the previous run's until the answer –
  // whole, header and all, so a quick answer swaps the runs in one frame; a slow one dims it
  const own = shownDetail?.run.id === run.id ? shownDetail : detailCache.get(run.id);
  const fresh = !!own;
  const detail = own ?? shownDetail;
  const dim = !fresh && slow;

  const r = fresh ? own.run : detail && !slow ? detail.run : run;
  // the step chosen in the run on screen: a new run clears the choice, the previous run keeps its own
  // until the new one lands
  const [selOf, setSelOf] = useState<{ run: string; seq?: number }>();
  if (fresh && (selOf?.run !== run.id || selOf.seq !== sel)) setSelOf({ run: run.id, seq: sel });
  const seq = fresh ? sel : selOf?.run === detail?.run.id ? selOf?.seq : sel;
  const step = detail?.steps.find((s) => s.seq === seq);
  // what became of each change is in the list of them above
  const told = (detail?.events ?? []).filter((e) => e.kind !== "run.action");
  const stages = detail?.steps.filter((s) => s.kind === "stage") ?? [];
  const repeated = [...new Set(stages.filter((s) => s.attempt > 1 || s.status !== "ok").map((s) => s.state))]
    .map((state) => [t.journal.stage[state] ?? state, stages.filter((s) => s.state === state).length] as const)
    .filter(([, n]) => n > 1);
  const noSteps = detail && !detail.legacy && r.state === "done" && shown(r) !== "ok" && !detail.steps.some((s) => s.kind !== "stage");

  return (
    <aside
      aria-label={r.id}
      className="flex min-h-0 flex-col overflow-hidden bg-card max-lg:fixed max-lg:inset-0 max-lg:z-20 lg:min-h-0 lg:rounded-xl lg:border lg:shadow-panel"
    >
      <header className="flex items-center gap-2 border-b px-4 py-3">
        <StatusBadge s={shown(r)} />
        <CopyId id={r.id} />
        <div className="ml-auto flex shrink-0 items-center gap-1">
          {r.id === run.id && STOPPABLE.has(r.state) && (
            <button
              aria-label={p.stop}
              title={p.stopHint}
              onClick={() => setStopping(true)}
              className="rounded-md p-1.5 text-muted-foreground hover:bg-surface hover:text-destructive"
            >
              <CircleStop size={16} />
            </button>
          )}
          <button
            aria-label={p.neighbors}
            title={p.neighborsHint}
            aria-pressed={neighbors}
            onClick={() => setNeighbors(!neighbors)}
            className={cn("rounded-md p-1.5 text-muted-foreground hover:bg-surface", neighbors && "bg-surface text-foreground")}
          >
            <Rows3 size={16} />
          </button>
          <button aria-label={p.prev} onClick={() => onStep(-1)} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <ChevronLeft size={16} />
          </button>
          <button aria-label={p.next} onClick={() => onStep(1)} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <ChevronRight size={16} />
          </button>
          <button aria-label={p.close} onClick={onClose} className="rounded-md p-1.5 text-muted-foreground hover:bg-surface">
            <X size={16} />
          </button>
        </div>
      </header>
      <div className="no-scrollbar relative min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="grid grid-cols-2 gap-x-4 gap-y-2 border-b px-4 py-3 text-ui sm:grid-cols-4">
          {[
            [p.agent, `${r.agent} · ${r.scenario}`],
            [p.trigger, t.journal.trigger[r.trigger] ?? (r.trigger || "–")],
            [p.duration, seconds(runMs(r, now)) + (r.wait_ms ? ` (${p.waited(seconds(r.wait_ms))})` : "")],
            [p.usage, `${tokens(r.tokens_in + r.tokens_out) || 0} · ${money(r.cost, r.cost_unknown)}`],
          ].map(([k, v]) => (
            <div key={k} className="min-w-0">
              <div className="text-caption text-faint">{k}</div>
              <div className="truncate">{v}</div>
            </div>
          ))}
        </div>
        {neighbors && (
          <div className="border-b px-4 py-3">
            <NeighborList id={run.id} onOpen={onOpen} now={now} />
          </div>
        )}
        {/* what the run came to: from the detail on screen, dimmed while it is the previous run's, so the
            steps below do not jump when the next run lands */}
        <div className={cn("transition-opacity duration-150", dim && "pointer-events-none opacity-50")}>
          {detail && (detail.outcome || detail.outcome_history.length > 0) && <OutcomeBlock outcome={detail.outcome} history={detail.outcome_history} />}
          {/* a run nobody sent and whose answer went to nobody: without the word it looks like work done */}
          {detail?.run.shadow && detail.run.state === "done" && detail.run.status === "ok" && !detail.run.talk && !detail.run.object_id && !detail.legacy && !detail.steps_truncated && !detail.steps.some((s) => s.kind === "delivery") && (
            <div className="border-b px-4 py-3 text-ui">
              <div className="mb-1 text-caption text-faint">{p.answer}</div>
              <p>
                {p.answerKept}{" "}
                <button type="button" onClick={() => openAgent(r.agent, "settings")} className="font-medium underline-offset-2 hover:underline">
                  {p.answerPlace}
                </button>
              </p>
            </div>
          )}
          {detail && detail.ratings.length > 0 && <RatingsBlock ratings={detail.ratings} />}
          {detail?.run.error && (
            <div className="border-b px-4 py-3 text-ui">
              <div className="mb-1 text-caption text-faint">{p.error}</div>
              <pre className="whitespace-pre-wrap break-words font-mono text-small text-destructive">{detail.run.error}</pre>
            </div>
          )}
          {detail && (detail.run.skills?.length ?? 0) > 0 && (
            <div className="border-b px-4 py-3 text-ui">
              <div className="mb-1 text-caption text-faint">{p.skills}</div>
              {detail.run.skills!.map((s) => (
                <div key={s.name} className="flex min-w-0 gap-2">
                  <span className="shrink-0">{s.name}</span>
                  {/* a phone wraps the origin instead of cutting the package off */}
                  <span className="min-w-0 break-words text-muted-foreground sm:truncate">
                    {[
                      s.owner_version && p.skillOwner(s.owner_version),
                      s.source ? p.skillFrom(s.source, s.version, s.commit.slice(0, 7)) : p.skillPackage(r.agent, s.version),
                      !s.source && s.digest.slice(0, 8),
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </span>
                </div>
              ))}
            </div>
          )}
          {detail?.run.content_closed && <p className="border-b px-4 py-2.5 text-ui text-muted-foreground">{t.journal.closed}</p>}
          {detail?.run.talk && !detail.run.content_closed && r.conversation_id && (
            <div className="border-b px-4 py-2">
              <Button size="sm" variant="ghost" className="-ml-2" onClick={() => openThread(r.conversation_id!)}>
                <MessageSquare size={14} aria-hidden /> {t.journal.openTalk}
              </Button>
            </div>
          )}
          {/* while a question is open its card shows the steps; after it, and without one, they are here */}
          {!!detail?.changes?.length && detail.wait?.state !== "open" && (
            <div className="border-b px-4 py-3">
              <div className="mb-1.5 text-caption text-faint">{t.blocks.changesOf}</div>
              <StepsDone steps={detail.changes} />
            </div>
          )}
          {detail?.wait && detail.wait.state === "open" && <OpenWait key={detail.wait.id} id={detail.wait.id} own={!detail.run.object_id} text={p.wait(detail.wait.kind, detail.wait.state)} />}
        </div>
        <div
          className={cn("px-4 py-3 transition-opacity duration-150", dim && "pointer-events-none opacity-50")}
          aria-busy={dim}
        >
          <div className="mb-2 flex items-center gap-2">
            <span className="text-ui font-medium">{p.steps}</span>
            {repeated.length > 0 && <span className="ml-auto text-small text-faint">{repeated.map(([s, n]) => p.attempts(s, n)).join(" · ")}</span>}
            <span className={cn("hidden text-caption text-faint lg:inline", repeated.length === 0 && "ml-auto")}>{p.keys}</span>
          </div>
          {failed ? (
            <div className="text-ui text-destructive">{t.journal.failed}</div>
          ) : !detail ? (
            // a quick answer lands in one frame; the skeleton comes only when the wait lasts
            <div className="min-h-[9rem]">{slow && <Skeleton lines={6} label={p.steps} />}</div>
          ) : (
            <>
              {detail.legacy && (
                <div className="mb-2 rounded-lg bg-surface px-3 py-2 text-small text-muted-foreground">
                  <span className="font-medium text-foreground">{p.legacy}.</span> {p.legacyHint}
                </div>
              )}
              {noSteps && <div className="mb-2 rounded-lg bg-surface px-3 py-2 text-small text-muted-foreground">{p.noSteps}</div>}
              {detail.steps_truncated && (
                <div className="mb-2 rounded-lg bg-surface px-3 py-2 text-small text-muted-foreground">{p.shown(detail.steps.length, detail.steps_total)}</div>
              )}
              <StepTree key={detail.run.id} steps={detail.steps} events={detail.events} selected={seq} onSelect={setSel} onRun={onStep} now={now} view={view} onView={onView} />
            </>
          )}
        </div>
        {detail && (
          <div className="border-t px-4 py-3">
            {step ? <StepDetail runId={detail.run.id} step={step} events={detail.events} now={now} onOpenStep={setSel} /> : <div className="text-ui text-faint">{p.select}</div>}
          </div>
        )}
        {told.length > 0 && (
          <div className="border-t px-4 py-3 text-ui">
            <div className="mb-1.5 text-caption text-faint">{p.events}</div>
            <ul className="space-y-1">
              {told.map((e) => (
                <li key={e.id} className="text-muted-foreground">
                  {eventText(e, t)}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
      <StopDialog
        open={stopping}
        runID={run.id}
        onClose={() => setStopping(false)}
        onStopped={() => {
          setStopping(false);
          setReload((n) => n + 1);
        }}
      />
    </aside>
  );
}

// StopDialog asks why before it stops a run: the reason goes to the journal and to the people the run answers.
function StopDialog({ open, runID, onClose, onStopped }: { open: boolean; runID: string; onClose: () => void; onStopped: () => void }) {
  const t = useT();
  const p = t.journal.panel;
  const [reason, setReason] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (open) {
      setReason("");
      setError("");
    }
  }, [open]);
  const stop = () => {
    setBusy(true);
    setError("");
    cancelRun(runID, reason.trim())
      .then(onStopped)
      .catch((e: unknown) => {
        const code = e instanceof ApiError ? e.code : "";
        setError(code === "run_acting" ? p.stopActing : code === "run_finished" ? p.stopFinished : p.stopFailed(e instanceof Error ? e.message : String(e)));
      })
      .finally(() => setBusy(false));
  };
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={p.stopTitle} description={p.stopText} closeLabel={p.close} className="w-[min(460px,calc(100vw-2rem))]">
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (reason.trim()) stop();
          }}
        >
          <Textarea label={p.stopReason} description={p.stopReasonHint} value={reason} maxLength={500} rows={3} onChange={(e) => setReason(e.target.value)} error={error || undefined} autoFocus />
          <div className="flex justify-end gap-2">
            <Button type="button" variant="secondary" size="md" onClick={onClose}>
              {p.stopCancel}
            </Button>
            <Button type="submit" variant="danger" size="md" loading={busy} disabled={!reason.trim() || busy}>
              {p.stopConfirm}
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// CopyId is the id of the run in the header: a click puts it on the clipboard and a check says so for a
// moment – no selecting by hand.
function CopyId({ id }: { id: string }) {
  const t = useT();
  const [done, setDone] = useState(false);
  useEffect(() => {
    if (!done) return;
    const h = window.setTimeout(() => setDone(false), 1500);
    return () => window.clearTimeout(h);
  }, [done]);
  return (
    <button
      type="button"
      title={done ? t.blocks.copied : t.blocks.copy}
      aria-label={`${done ? t.blocks.copied : t.blocks.copy}: ${id}`}
      onClick={() => void navigator.clipboard?.writeText(id).then(() => setDone(true), () => undefined)}
      className="group/id -mx-1 flex min-w-0 items-center gap-1.5 rounded-md px-1 py-0.5 font-mono text-ui text-muted-foreground hover:bg-surface hover:text-foreground"
    >
      <span className="min-w-0 truncate">{id}</span>
      {done ? (
        <Check size={13} className="shrink-0 text-success" aria-hidden />
      ) : (
        <Copy size={13} className="shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100" aria-hidden />
      )}
    </button>
  );
}
