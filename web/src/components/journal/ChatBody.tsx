import { useEffect, useState } from "react";
import { Skeleton } from "../arc/skeleton/skeleton";
import { useT } from "@/i18n";
import { journalContext, type CallContext, type Step, type StepBodyDoc } from "@/lib/journal";

// The body of a model call as a conversation: the messages the call added and the answer with its
// tool calls and reasoning. Everything is inert text: no markup, no images, no links are loaded.

type CallTool = { id: string; tool: string; input?: unknown };
type Message = {
  role?: string;
  source?: string;
  text?: string | null;
  reasoning?: string;
  tool_calls?: CallTool[];
  files?: { id: string; name: string; media_type: string }[];
  ref?: "run.input" | "step";
  seq?: number;
};

// Contexts of calls: one read per call while the page lives; each read is in the audit of the core. A
// context that came is also kept as is, so a call shown again draws it in its first frame.
const contexts = new Map<string, Promise<CallContext>>();
const resolved = new Map<string, CallContext>();
function context(runId: string, seq: number): Promise<CallContext> {
  const key = `${runId}/${seq}`;
  let c = contexts.get(key);
  if (!c) {
    c = journalContext(runId, seq);
    c.then(
      (ctx) => resolved.set(key, ctx),
      () => contexts.delete(key),
    );
    contexts.set(key, c);
  }
  return c;
}

// contextFor is read before a body of a call is shown: when its messages refer to the run input or to
// tool results, the body waits for them (up to `ms`) and lands whole instead of with gaps filled later.
export function contextFor(runId: string, seq: number, doc: StepBodyDoc, ms: number): Promise<void> {
  const input = doc.input_truncated ? null : messages(doc.input);
  if (!input?.some((m) => m.ref)) return Promise.resolve();
  return Promise.race([context(runId, seq).then(() => {}, () => {}), new Promise<void>((r) => setTimeout(r, ms))]);
}

function useContext(runId: string, seq: number, on: boolean) {
  const [state, setState] = useState<{ key: string; ctx?: CallContext; failed?: boolean }>();
  const key = `${runId}/${seq}`;
  const ready = on ? resolved.get(key) : undefined;
  useEffect(() => {
    if (!on || resolved.has(key)) return;
    let live = true;
    context(runId, seq).then(
      (ctx) => live && setState({ key, ctx }),
      () => live && setState({ key, failed: true }),
    );
    return () => {
      live = false;
    };
  }, [runId, seq, on, key]);
  if (ready) return { key, ctx: ready };
  return state?.key === key ? state : undefined;
}

// messages reads the input of a call: a JSON list of messages and references; null when it is not one.
export function messages(text: string | null): Message[] | null {
  if (!text) return null;
  try {
    const v = JSON.parse(text);
    return Array.isArray(v) ? v : null;
  } catch {
    return null;
  }
}

function answer(text: string | null): Message | null {
  if (!text) return null;
  try {
    const v = JSON.parse(text);
    return v && typeof v === "object" && !Array.isArray(v) ? v : null;
  } catch {
    return null;
  }
}

// pretty shows JSON indented and any other text as it is.
function pretty(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

function Text({ children, mono }: { children: string; mono?: boolean }) {
  return (
    <div className={mono ? "max-h-64 overflow-auto whitespace-pre-wrap break-words font-mono text-small" : "max-h-64 overflow-auto whitespace-pre-wrap break-words"}>
      {children}
    </div>
  );
}

function Bubble({ label, tone, children }: { label: string; tone?: "model" | "warn"; children: React.ReactNode }) {
  return (
    <div
      className={
        tone === "model"
          ? "space-y-1.5 rounded-lg border bg-card px-3 py-2"
          : tone === "warn"
            ? "space-y-1.5 rounded-lg bg-warning/10 px-3 py-2"
            : "space-y-1.5 rounded-lg bg-surface px-3 py-2"
      }
    >
      <div className="text-caption font-medium text-faint">{label}</div>
      {children}
    </div>
  );
}

function Message({ m, ctx, onOpenStep }: { m: Message; ctx?: CallContext; onOpenStep?: (seq: number) => void }) {
  const t = useT();
  const b = t.journal.body;
  if (m.ref === "run.input") {
    return (
      <Bubble label={b.role.input}>
        {!ctx ? (
          <Skeleton className="h-10 w-full" aria-label={b.loading} />
        ) : ctx.input === null ? (
          <div className="text-faint">{b.inputUnavailable}</div>
        ) : (
          <>
            <Text mono>{pretty(ctx.input)}</Text>
            {ctx.input_truncated && <div className="text-small text-warning">{b.inputClipped}</div>}
          </>
        )}
        {m.files && m.files.length > 0 && <div className="text-small text-faint">{b.files(m.files.length) + m.files.map((f) => f.name).join(", ")}</div>}
      </Bubble>
    );
  }
  if (m.ref === "step" || (m.source === "tool" && m.seq !== undefined)) {
    const seq = m.seq!;
    return (
      <Bubble label={b.toolResult(seq)}>
        {m.ref === "step" ? (
          <Skeleton className="h-6 w-full" aria-label={b.loading} />
        ) : m.text == null ? (
          <div className="text-faint">{b.toolGone}</div>
        ) : (
          <Text mono>{pretty(m.text)}</Text>
        )}
        {onOpenStep && (
          <button type="button" onClick={() => onOpenStep(seq)} className="text-small text-muted-foreground underline underline-offset-2 hover:text-foreground">
            {b.open}
          </button>
        )}
      </Bubble>
    );
  }
  const role = m.source === "feedback" || m.source === "core" ? m.source : m.role === "assistant" || m.source === "model" ? "assistant" : (m.role ?? "user");
  return (
    <Bubble label={b.role[role] ?? role} tone={role === "assistant" ? "model" : role === "feedback" ? "warn" : undefined}>
      {m.reasoning && (
        <details className="text-small text-muted-foreground">
          <summary className="cursor-pointer select-none">{b.reasoning}</summary>
          <Text>{m.reasoning}</Text>
        </details>
      )}
      {m.text && <Text>{m.text}</Text>}
      {m.tool_calls && m.tool_calls.length > 0 && (
        <div className="space-y-1">
          <div className="text-caption text-faint">{b.calls}</div>
          {m.tool_calls.map((c) => (
            <div key={c.id} className="rounded-md border bg-surface px-2 py-1 font-mono text-small">
              <span className="font-medium text-tone-teal">{c.tool}</span>
              {c.input !== undefined && <Text mono>{JSON.stringify(c.input, null, 2)}</Text>}
            </div>
          ))}
        </div>
      )}
      {m.files && m.files.length > 0 && <div className="text-small text-faint">{b.files(m.files.length) + m.files.map((f) => f.name).join(", ")}</div>}
    </Bubble>
  );
}

// ChatBody shows a model call as a conversation; null when its body is not whole JSON (clipped).
export function ChatBody({ runId, step, doc, onOpenStep }: { runId: string; step: Step; doc: StepBodyDoc; onOpenStep?: (seq: number) => void }) {
  const input = doc.input_truncated ? null : messages(doc.input);
  const out = doc.output_truncated ? null : answer(doc.output);
  // references – the run input, tool results – come back filled from the context of the call
  const refs = !!input?.some((m) => m.ref);
  const c = useContext(runId, step.seq, refs);
  if (!input && !out) return null;
  const filled = c?.ctx ? (messages(c.ctx.calls.find((x) => x.seq === step.seq)?.input ?? null) ?? input) : input;
  return (
    <div className="space-y-2 text-ui">
      {filled?.map((m, i) => <Message key={i} m={m} ctx={c?.ctx} onOpenStep={onOpenStep} />)}
      {out && <Message m={out} onOpenStep={onOpenStep} />}
      {c?.failed && <ContextFailed />}
    </div>
  );
}

function ContextFailed() {
  const t = useT();
  return <div className="text-small text-destructive">{t.journal.body.contextFailed}</div>;
}

// WholeContext is what the call saw, as far as the journal keeps it, with what it cannot show.
export function WholeContext({ runId, step, onOpenStep }: { runId: string; step: Step; onOpenStep?: (seq: number) => void }) {
  const t = useT();
  const b = t.journal.body;
  const [open, setOpen] = useState(false);
  const c = useContext(runId, step.seq, open);
  return (
    <section className="space-y-2">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="rounded-md border px-2 py-1 text-small text-muted-foreground hover:bg-surface hover:text-foreground"
      >
        {open ? b.contextHide : b.context}
      </button>
      {open &&
        (c?.failed ? (
          <ContextFailed />
        ) : !c?.ctx ? (
          <Skeleton lines={4} label={b.loading} />
        ) : (
          <div className="space-y-2 text-ui">
            <div className="rounded-lg bg-info/10 px-3 py-2 text-small text-muted-foreground">{b.partial}</div>
            <Bubble label={b.instructions}>
              {c.ctx.instructions === null ? <div className="text-faint">{b.instructionsGone}</div> : <Text>{c.ctx.instructions}</Text>}
            </Bubble>
            {c.ctx.dropped > 0 && <div className="text-small text-warning">{b.dropped(c.ctx.dropped)}</div>}
            {c.ctx.calls.map((call) => (
              <div key={call.seq} className="space-y-2 border-l-2 pl-2">
                <div className="text-caption font-medium text-faint">{b.call(call.seq)}</div>
                {call.truncated && <div className="text-small text-warning">{b.cut}</div>}
                {(messages(call.input) ?? (call.input ? [{ role: "user", text: call.input }] : [])).map((m, i) => (
                  <Message key={i} m={m} ctx={c.ctx} onOpenStep={onOpenStep} />
                ))}
                {answer(call.output) && <Message m={answer(call.output)!} />}
              </div>
            ))}
          </div>
        ))}
    </section>
  );
}
