import { useT } from "@/i18n";
import type { JournalEvent, Step } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { eventText } from "./RunPanel";
import { money, seconds, stepMs, tokens, when } from "./format";
import { StepBody } from "./StepBody";
import { stepLabel } from "./StepTree";

// The detail of a step: what the journal knows of it, and its body.
export function StepDetail({
  runId,
  step: s,
  events,
  now,
  onOpenStep,
}: {
  runId: string;
  step: Step;
  events: JournalEvent[];
  now: number;
  onOpenStep?: (seq: number) => void;
}) {
  const t = useT();
  const d = t.journal.step;
  const rows: [string, string][] = [
    [d.kind, t.journal.kind[s.kind]],
    [d.status, t.journal.stepStatus[s.status]],
    [d.started, when(s.started_at)],
    [d.duration, seconds(stepMs(s, now))],
  ];
  if (s.kind === "model_call") {
    rows.push([d.model, [s.model, s.provider].filter(Boolean).join(" · ") || "–"]);
    const extra = [s.tokens_cached ? `${tokens(s.tokens_cached)} ${d.cached}` : "", s.tokens_reasoning ? `${tokens(s.tokens_reasoning)} ${d.reasoning}` : ""]
      .filter(Boolean)
      .join(", ");
    rows.push([d.tokens, `${s.tokens_in ?? 0} · ${s.tokens_out ?? 0}${extra ? ` (${extra})` : ""}`]);
    rows.push([d.cost, s.cost === null ? d.unknownCost : money(s.cost)]);
  }
  if (s.kind === "stage" && (s.sum.cost || s.sum.tokens_in)) {
    rows.push([d.subtree, `${tokens(s.sum.tokens_in + s.sum.tokens_out) || 0} · ${money(s.sum.cost, s.sum.cost_unknown)}`]);
  }
  const own = events.filter((e) => e.step_seq === s.seq);
  return (
    <div className="space-y-3 text-[13px]">
      <div className="font-medium">{stepLabel(s, t)}</div>
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1.5">
        {rows.map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-faint">{k}</dt>
            <dd className="min-w-0 truncate tabular-nums">{v}</dd>
          </div>
        ))}
      </dl>
      {s.error && (
        <pre className={cn("whitespace-pre-wrap break-words rounded-lg bg-destructive/10 px-3 py-2 font-mono text-[12px] text-destructive")}>{s.error}</pre>
      )}
      {own.map((e) => (
        <div key={e.id} className="rounded-lg bg-warning/10 px-3 py-2 text-[12px] text-warning">
          {eventText(e, t)}
        </div>
      ))}
      {s.kind !== "stage" && <StepBody runId={runId} step={s} onOpenStep={onOpenStep} />}
    </div>
  );
}
