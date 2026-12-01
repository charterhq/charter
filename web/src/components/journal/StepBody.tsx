import { Download } from "lucide-react";
import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { useT } from "@/i18n";
import { journalBody, type Step, type StepBodyDoc } from "@/lib/journal";
import { Skeleton } from "../arc/skeleton/skeleton";

const JsonViewer = lazy(() => import("../arc/json-viewer/json-viewer"));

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
      ) : parsed ? (
        <Suspense fallback={<Skeleton className="h-24 w-full" />}>
          <JsonViewer strings={b.json} data={parsed.json} label={title} rootName={name.endsWith("input") ? "input" : "output"} maxHeight={320} defaultExpandDepth={2} showPath={false} />
        </Suspense>
      ) : (
        <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded-lg border bg-surface px-3 py-2 font-mono text-[12px]">{text}</pre>
      )}
      {clipped && <div className="text-[12px] text-warning">{b.clipped(size(text?.length ?? 0), size(bytes))}</div>}
    </section>
  );
}

// StepBody loads the body of a step when it is shown: what the model got and answered, a tool's
// arguments and result. Each load is a read the core records in its audit.
export function StepBody({ runId, step }: { runId: string; step: Step }) {
  const t = useT();
  const b = t.journal.body;
  const [doc, setDoc] = useState<StepBodyDoc>();
  const [failed, setFailed] = useState(false);
  const load = useCallback(() => {
    setFailed(false);
    journalBody(runId, step.seq).then(setDoc, () => setFailed(true));
  }, [runId, step.seq]);
  // a running step may get its output later: load again when it ends
  useEffect(() => {
    if (step.body === "stored") load();
  }, [load, step.body, step.status]);

  if (step.body === "expired") return <div className="text-[12px] text-faint">{b.expired}</div>;
  if (step.body === "none") return <div className="text-[12px] text-faint">{b.none}</div>;
  if (failed)
    return (
      <div className="flex items-center gap-2 text-[12px] text-destructive">
        {b.failed}
        <button type="button" className="underline" onClick={load}>
          {b.retry}
        </button>
      </div>
    );
  if (!doc) return <Skeleton className="h-24 w-full" aria-label={b.loading} />;
  if (doc.state === "expired") return <div className="text-[12px] text-faint">{b.expired}</div>;
  const [inTitle, outTitle] = b.sides[step.kind] ?? b.sides.stage;
  return (
    <div className="space-y-3">
      <Side title={inTitle} text={doc.input} bytes={doc.input_bytes} clipped={doc.input_truncated} name={`step-${step.seq}-input`} />
      <Side title={outTitle} text={doc.output} bytes={doc.output_bytes} clipped={doc.output_truncated} name={`step-${step.seq}-output`} />
      <div className="text-[11px] text-faint">{b.masked}</div>
    </div>
  );
}
