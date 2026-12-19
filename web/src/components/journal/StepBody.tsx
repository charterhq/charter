import { Download } from "lucide-react";
import { useCallback, useEffect, useState, type ReactNode } from "react";
import { useT } from "@/i18n";
import { journalBody, type Step, type StepBodyDoc } from "@/lib/journal";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Skeleton } from "../arc/skeleton/skeleton";
import { ChatBody, contextFor, WholeContext } from "./ChatBody";

type Viewer = typeof import("../arc/json-viewer/json-viewer").JsonViewer;
let viewer: Viewer | undefined;

// loadViewer loads the JSON tree once; the run panel calls it when it opens, so a body never waits for it.
export function loadViewer(): Promise<Viewer> {
  return import("../arc/json-viewer/json-viewer").then((m) => (viewer = m.JsonViewer));
}

// Bodies of finished steps do not change: a step shown again comes from here, without a request.
const cache = new Map<string, StepBodyDoc>();
function remember(key: string, doc: StepBodyDoc) {
  cache.delete(key);
  cache.set(key, doc);
  if (cache.size > 100) cache.delete(cache.keys().next().value!);
}

// size is a number of bytes for people.
function size(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

// parse reads a side of a body as JSON when it is whole JSON; a clipped side is text.
function parse(text: string, clipped: boolean): { json: unknown } | null {
  if (clipped) return null;
  try {
    return { json: JSON.parse(text) };
  } catch {
    return null;
  }
}

// the way a model call is shown holds from step to step while the page lives
let callView: "chat" | "raw" = "chat";

function download(text: string, name: string) {
  const url = URL.createObjectURL(new Blob([text], { type: "text/plain" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  URL.revokeObjectURL(url);
}

// One side of a body: a JSON tree, or the text as inert text; never rendered as markup.
function Side({ title, text, bytes, clipped, name }: { title: string; text: string | null; bytes: number; clipped: boolean; name: string }) {
  const t = useT();
  const b = t.journal.body;
  const parsed = text ? parse(text, clipped) : null;
  const [V, setV] = useState<Viewer | undefined>(() => viewer);
  useEffect(() => {
    if (!V && parsed) loadViewer().then((v) => setV(() => v));
  }, [V, parsed]);
  return (
    <section className="space-y-1.5">
      <div className="flex items-center justify-between gap-2">
        <h4 className="text-[12px] font-medium text-muted-foreground">{title}</h4>
        {text && (
          <button
            type="button"
            onClick={() => download(text, name)}
            className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[12px] text-faint hover:bg-accent hover:text-foreground"
            aria-label={`${b.download}: ${title}`}
          >
            <Download size={12} aria-hidden="true" />
            <span className="hidden sm:inline">{b.download}</span>
          </button>
        )}
      </div>
      {!text ? (
        <div className="text-[12px] text-faint">{b.empty}</div>
      ) : parsed && V ? (
        <V key={name} className="[&_[role=tree]]:no-scrollbar" strings={b.json} data={parsed.json} label={title} rootName={name.endsWith("input") ? "input" : "output"} maxHeight={320} defaultExpandDepth={2} showPath={false} />
      ) : parsed ? (
        <Skeleton className="h-24 w-full" />
      ) : (
        <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded-lg border bg-surface px-3 py-2 font-mono text-[12px]">{text}</pre>
      )}
      {clipped && <div className="text-[12px] text-warning">{b.clipped(size(text?.length ?? 0), size(bytes))}</div>}
    </section>
  );
}

// StepBody loads the body of a step when it is shown: what the model got and answered, a tool's
// arguments and result. Each load is a read the core records in its audit. While the body of a newly
// selected step loads, the previous one stays, dimmed: the panel keeps its height and does not jump.
export function StepBody({ runId, step, onOpenStep }: { runId: string; step: Step; onOpenStep?: (seq: number) => void }) {
  const t = useT();
  const b = t.journal.body;
  const [view, setView] = useState(callView);
  const key = `${runId}/${step.seq}`;
  // the body on screen with the step it belongs to: while the next one loads it stays, whole and dimmed
  const [loaded, setLoaded] = useState<{ key: string; doc: StepBodyDoc; step: Step }>();
  const [failed, setFailed] = useState<string>();
  const cached = cache.get(key);
  const load = useCallback(() => {
    setFailed(undefined);
    journalBody(runId, step.seq)
      // a call lands with the context its messages refer to, in one frame
      .then((doc) => (step.kind === "model_call" ? contextFor(runId, step.seq, doc, 1200).then(() => doc) : doc))
      .then(
        (doc) => {
          if (step.status !== "running") remember(key, doc);
          setLoaded({ key, doc, step });
        },
        () => setFailed(key),
      );
  }, [runId, step, key]);
  // a running step may get its output later: load again when it ends
  useEffect(() => {
    if (step.body === "stored" && !(cached && step.status !== "running")) load();
  }, [load, step.body, step.status, cached]);

  if (step.body === "expired") return <div className="text-[12px] text-faint">{b.expired}</div>;
  if (step.body === "none") return <div className="text-[12px] text-faint">{b.none}</div>;
  if (failed === key)
    return (
      <div className="flex items-center gap-2 text-[12px] text-destructive">
        {b.failed}
        <button type="button" className="underline" onClick={load}>
          {b.retry}
        </button>
      </div>
    );
  const doc = cached ?? loaded?.doc;
  const stale = !cached && loaded?.key !== key;
  // the step whose body is on screen: the selected one, or the previous one until the next body lands
  const shown = stale && loaded ? loaded.step : step;
  const shownKey = stale && loaded ? loaded.key : key;
  if (!doc)
    return (
      <div className="min-h-24">
        <Later>
          <Skeleton className="h-24 w-full" aria-label={b.loading} />
        </Later>
      </div>
    );
  if (doc.state === "expired") return <div className="text-[12px] text-faint">{b.expired}</div>;
  const [inTitle, outTitle] = b.sides[shown.kind] ?? b.sides.stage;
  const call = shown.kind === "model_call";
  const chat = call && view === "chat" ? <ChatBody runId={runId} step={shown} doc={doc} onOpenStep={onOpenStep} /> : null;
  const pick = (v: string) => {
    callView = v as "chat" | "raw";
    setView(callView);
  };
  return (
    <div className="space-y-3 transition-opacity duration-150" style={{ opacity: stale ? 0.5 : 1 }} aria-busy={stale}>
      {call && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SegmentedControl
            label={b.view}
            value={view}
            onValueChange={pick}
            options={[
              { value: "chat", label: b.chat },
              { value: "raw", label: b.raw },
            ]}
          />
          <button
            type="button"
            onClick={() => download([doc.input, doc.output].filter(Boolean).join("\n\n"), `step-${shown.seq}.txt`)}
            className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[12px] text-faint hover:bg-accent hover:text-foreground"
          >
            <Download size={12} aria-hidden="true" />
            {b.download}
          </button>
        </div>
      )}
      {call && view === "chat" && chat}
      {call && view === "chat" && (doc.input_truncated || doc.output_truncated) && (
        <div className="text-[12px] text-warning">
          {b.clipped(size((doc.input?.length ?? 0) + (doc.output?.length ?? 0)), size(doc.input_bytes + doc.output_bytes))}
        </div>
      )}
      {call && <WholeContext key={shownKey} runId={runId} step={shown} onOpenStep={onOpenStep} />}
      {(!chat || view === "raw") && <>
      <Side title={inTitle} text={doc.input} bytes={doc.input_bytes} clipped={doc.input_truncated} name={`step-${shown.seq}-input`} />
      <Side title={outTitle} text={doc.output} bytes={doc.output_bytes} clipped={doc.output_truncated} name={`step-${shown.seq}-output`} />
      </>}
      <div className="text-[11px] text-faint">{b.masked}</div>
    </div>
  );
}

// Later shows what it holds only when a wait has lasted: a body read in a blink never flashes a skeleton.
function Later({ children }: { children: ReactNode }) {
  const [on, setOn] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setOn(true), 400);
    return () => clearTimeout(t);
  }, []);
  return on ? children : null;
}
