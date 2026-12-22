import { useT } from "@/i18n";
import type { ObjectViewText } from "@/lib/api";
import { focusField, label, type Draft } from "@/lib/store";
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

export function StateView({ d, view }: { d: Draft; view: ObjectViewText }) {
  const t = useT();
  if (view.error) return <p className="px-3.5 py-3 text-[13px] text-destructive">{t.view.failed(view.error)}</p>;
  return (
    <pre className="whitespace-pre-wrap py-2 font-mono text-[12.5px] leading-[1.7] [overflow-wrap:anywhere]">
      {parse(view.text).map((l, i) => (
        <ViewLine key={i} line={l} name={l.field ? label(d, l.field) : ""} filled={!!l.field && !d.missing.includes(l.field)} />
      ))}
    </pre>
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
