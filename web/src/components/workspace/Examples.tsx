import { ChevronDown, FlaskConical, Play } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { usePoll } from "../agents/poll";
import { Button } from "../arc/button/button";
import { Collapse } from "../blocks/Collapse";
import { StatusIcon, type StepStatus } from "../blocks/status";
import { useT } from "@/i18n";
import { ApiError, agentExamples, draftExamples, tryAgent, tryDraft, type Example } from "@/lib/api";
import { draft } from "@/lib/store";
import { cn } from "@/lib/utils";

// The cases of the evaluation set of an agent, or of its draft, tried one at a time: what came in, what is
// expected, and what the agent would answer and do. Nothing leaves Charter, and the tab says so first.

const running = (x: Example) => x.last?.state === "queued" || x.last?.state === "running";
const keyOf = (x: Example) => `${x.scenario}/${x.case}`;
const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));

// The words of a person when the input is a message, else the whole of it.
function words(input: unknown): string {
  const text = (input as { message?: { text?: unknown } } | null)?.message?.text;
  return typeof text === "string" ? text : show(input);
}

function statusOf(x: Example): StepStatus {
  if (!x.last) return "todo";
  if (running(x)) return "running";
  return x.last.state === "failed" || x.last.result?.problem || x.expects.some((e) => e.pass === false) ? "error" : "done";
}

// of names what is tried: the agent as it works, or the draft of an object; rev is the revision of the draft.
export function Examples({ of, rev, wide }: { of: { agent: string } | { object: string }; rev?: number; wide: boolean }) {
  const t = useT();
  const e = t.ws.examples;
  const isDraft = "object" in of;
  const id = isDraft ? of.object : of.agent;
  const { data, error, refresh } = usePoll(() => (isDraft ? draftExamples(id) : agentExamples(id)), [id, isDraft], { interval: 20_000 });
  const [open, setOpen] = useState<string>();
  const [asked, setAsked] = useState<string[]>([]);
  // a change of the draft makes its results old
  useEffect(() => refresh(), [rev, refresh]);
  const busy = data?.items.some(running);
  useEffect(() => {
    if (!busy) return;
    const beat = window.setInterval(refresh, 1500);
    return () => window.clearInterval(beat);
  }, [busy, refresh]);

  if (!data) {
    if (!error) return null;
    const code = error instanceof ApiError ? error.code : "";
    return <Empty title={e.none} text={e.why[code] ?? e.why.invalid} />;
  }
  if (!data.items.length) return <Empty title={e.none} text={e.noneHint} />;
  const run = async (x: Example) => {
    const key = keyOf(x);
    setAsked((had) => [...had, key]);
    setOpen(key);
    try {
      await (isDraft ? tryDraft(id, x) : tryAgent(id, x));
    } catch (err) {
      draft.set({ notice: err instanceof Error ? err.message : String(err) });
    }
    refresh();
    // the button waits until the list says the trial goes on
    window.setTimeout(() => setAsked((had) => had.filter((k) => k !== key)), 600);
  };
  return (
    <div className={cn(wide && "mx-auto max-w-[820px]")}>
      <p className="mb-3 flex items-start gap-2 text-[12.5px] leading-snug text-muted-foreground">
        <FlaskConical size={14} aria-hidden className="mt-px shrink-0" />
        <span>{data.can_try ? (isDraft ? e.safeDraft : e.safe) : e.notYours}</span>
      </p>
      <ul className="space-y-2">
        {data.items.map((x) => (
          <Item key={keyOf(x)} x={x} open={open === keyOf(x)} onToggle={() => setOpen(open === keyOf(x) ? undefined : keyOf(x))} onRun={data.can_try && !x.unfit ? () => void run(x) : undefined} busy={running(x) || asked.includes(keyOf(x))} />
        ))}
      </ul>
    </div>
  );
}

function Item({ x, open, onToggle, onRun, busy }: { x: Example; open: boolean; onToggle: () => void; onRun?: () => void; busy: boolean }) {
  const t = useT();
  const e = t.ws.examples;
  const last = x.last;
  const over = last && !running(x);
  const problem = last?.result?.problem;
  return (
    <li className="overflow-hidden rounded-xl border">
      <div className="flex items-center gap-1 pr-2 transition-colors hover:bg-surface/60">
        <button type="button" aria-expanded={open} onClick={onToggle} className="flex min-w-0 flex-1 items-center gap-2.5 py-2.5 pl-3.5 text-left">
          <span className="grid size-4 shrink-0 place-items-center">
            <StatusIcon status={busy ? "running" : statusOf(x)} />
          </span>
          <span className="min-w-0 flex-1">
            <span className="flex items-baseline gap-2">
              <span className="truncate text-[13.5px] font-medium">{x.case}</span>
              {last?.stale && <span className="shrink-0 text-[11.5px] text-faint">{e.stale}</span>}
            </span>
            <span className="block truncate text-[12px] text-faint">{x.title || x.scenario}</span>
          </span>
          <ChevronDown size={15} aria-hidden className={cn("shrink-0 text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
        {onRun && (
          <Button size="sm" variant="secondary" disabled={busy} onClick={onRun} aria-label={e.runCase(x.case)}>
            <Play size={12} aria-hidden /> {last ? e.again : e.run}
          </Button>
        )}
      </div>
      <Collapse open={open}>
        <div className="space-y-3.5 border-t bg-surface/40 px-3.5 py-3">
          {x.unfit && <p className="text-[12.5px] text-muted-foreground">{e.unfit}</p>}
          <Block label={e.input}>
            <Text v={words(x.input)} />
          </Block>
          {last && (
            <Block label={e.result}>
              {!over ? (
                <p role="status" className="text-[13px] text-muted-foreground">{last.state === "queued" ? e.queued : e.running}</p>
              ) : last.state === "failed" ? (
                <p className="text-[13px] text-destructive [overflow-wrap:anywhere]">{[e.failed[last.reason ?? ""] ?? e.failed.model, last.detail].filter(Boolean).join(": ")}</p>
              ) : problem ? (
                <p className="text-[13px] text-destructive [overflow-wrap:anywhere]">{e.problem}: {problem}</p>
              ) : (
                <>
                  <Text v={last.answer || show(last.result?.output)} />
                  {last.tool && (
                    <div className="mt-2 rounded-lg border bg-card px-3 py-2">
                      <p className="text-[12.5px] text-muted-foreground">{e.would(last.tool)}</p>
                      {last.result?.action_args !== undefined && <pre className="mt-1 max-h-48 overflow-auto font-mono text-[12px] whitespace-pre-wrap [overflow-wrap:anywhere]">{show(last.result.action_args)}</pre>}
                    </div>
                  )}
                </>
              )}
            </Block>
          )}
          {x.expects.length > 0 && (
            <Block label={e.expects}>
              <ul className="space-y-1.5">
                {x.expects.map((c, i) => (
                  <li key={i} className="flex items-start gap-2 text-[13px] leading-snug">
                    <span className="mt-px grid size-4 shrink-0 place-items-center">
                      <StatusIcon status={c.pass === undefined ? "todo" : c.pass ? "done" : "error"} />
                    </span>
                    <span className="min-w-0 [overflow-wrap:anywhere]">
                      {c.check}
                      {c.pass === false && c.detail && <span className="block text-[12px] text-muted-foreground">{c.detail}</span>}
                    </span>
                  </li>
                ))}
              </ul>
              {over && !problem && last.state === "done" && x.expects.some((c) => c.pass === undefined) && <p className="mt-2 text-[12px] text-faint">{e.judge}</p>}
            </Block>
          )}
        </div>
      </Collapse>
    </li>
  );
}

function Block({ label, children }: { label: string; children: ReactNode }) {
  return (
    <section>
      <h3 className="mb-1 text-[12px] text-faint">{label}</h3>
      {children}
    </section>
  );
}

const Text = ({ v }: { v: string }) => <div className="max-h-72 overflow-y-auto text-[13px] leading-[1.5] whitespace-pre-wrap [overflow-wrap:anywhere]">{v}</div>;

function Empty({ title, text }: { title: string; text: string }) {
  return (
    <div className="px-4 py-10 text-center text-[13px]">
      <p className="font-medium text-muted-foreground">{title}</p>
      <p className="mt-1 text-faint">{text}</p>
    </div>
  );
}
