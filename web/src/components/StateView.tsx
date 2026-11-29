import { FileCode2 } from "lucide-react";
import { useEffect } from "react";
import { useT } from "@/i18n";
import type { ObjectViewText } from "@/lib/api";
import { focusField, label, refreshViews, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";

// A view of the object: text the core renders from a template of the package over the state, shown as
// it is. A line ending in " #@<field>" leads to that field and lights up when the field is filled.
// The UI knows nothing about what the view shows: a package preview, a card, a report.

const MARK = / #@([\w-]+)\s*$/;

type Line = { text: string; field?: string };

const parse = (text: string): Line[] =>
  text.replace(/\n+$/, "").split("\n").map((l) => {
    const m = l.match(MARK);
    return m ? { text: l.slice(0, m.index), field: m[1] } : { text: l };
  });

export function StateView({ d, view, early }: { d: Draft; view: ObjectViewText; early: boolean }) {
  const t = useT();
  useEffect(() => {
    void refreshViews();
  }, [d.rev]);
  const lines = parse(view.text);
  return (
    <article aria-labelledby={`view-${view.id}`} className="mx-auto max-w-2xl">
      <div className="flex items-center gap-2">
        <h2 id={`view-${view.id}`} className="text-lg font-semibold tracking-tight">
          {view.title}
        </h2>
        {early && (
          <span className="rounded-full border border-dashed border-border-strong px-2 py-px text-[12px] text-muted-foreground">{t.view.draft}</span>
        )}
      </div>
      <p className="mb-6 mt-1 text-[14px] text-faint">{early ? t.view.draftIntro : t.view.intro}</p>
      {view.error ? (
        <p className="rounded-lg border border-destructive/40 bg-card px-3 py-2 text-[13px] text-destructive">{t.view.failed(view.error)}</p>
      ) : (
        <figure className="overflow-hidden rounded-xl border bg-surface">
          <figcaption className="flex items-center gap-2 border-b px-3 py-2 font-mono text-[12px] text-muted-foreground">
            <FileCode2 size={13} aria-hidden />
            {view.id}
          </figcaption>
          <pre className="whitespace-pre-wrap py-2 font-mono text-[12.5px] leading-[1.7] [overflow-wrap:anywhere]">
            {lines.map((l, i) => (
              <ViewLine key={i} line={l} name={l.field ? label(d, l.field) : ""} filled={!!l.field && !d.missing.includes(l.field)} />
            ))}
          </pre>
        </figure>
      )}
    </article>
  );
}

function ViewLine({ line, name, filled }: { line: Line; name: string; filled: boolean }) {
  const t = useT();
  // Wrapped lines hang under their own key or list item, like an editor with soft wrap.
  const hang = (line.text.match(/^ */)?.[0].length ?? 0) + (/^ *- /.test(line.text) ? 2 : 0);
  const style = { paddingLeft: `calc(1rem + ${hang}ch)`, textIndent: `-${hang}ch` };
  const comment = /^\s*#/.test(line.text);
  const body = (
    <>
      <span className={cn(comment ? "text-faint" : "text-foreground")}>{line.text}</span>
      {line.field && <span className="ml-3 hidden rounded bg-card px-1.5 font-sans text-[11px] text-muted-foreground group-hover:inline">{name}</span>}
    </>
  );
  if (!line.field) return <div style={style} className="pr-4">{body}</div>;
  return (
    <button
      type="button"
      onClick={() => focusField(line.field!)}
      style={{ ...style, paddingLeft: `calc(1rem - 2px + ${hang}ch)` }}
      title={t.view.toField(name)}
      className={cn("group block w-full border-l-2 pr-4 text-left hover:bg-card", filled && !comment ? "border-success/70" : "border-transparent")}
    >
      {body}
    </button>
  );
}
