import { ChevronDown, Quote as Mark, Wrench, X } from "lucide-react";
import { useId, useState, type ReactNode } from "react";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";
import { Collapse } from "./Collapse";
import { ToolCall } from "./ToolCall";

// An answer of an agent shown to whoever changes it: what was asked, what it said and what it called. Before
// it goes, each piece can be taken away and the card says who will see the rest; once sent, it folds.

export type QuoteCall = { id: string; tool: string; input?: unknown; output?: unknown; error?: string };

export type QuoteProps = {
  title: string;
  question?: string;
  answer?: string;
  calls?: QuoteCall[];
  // Takes a piece away: "question", "answer" or the id of a call. Without it the card is folded and only read.
  onOmit?: (piece: string) => void;
  onRemove?: () => void;
  // Who will see it.
  note?: ReactNode;
};

const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));

export function Quote({ title, question, answer, calls = [], onOmit, onRemove, note }: QuoteProps) {
  const t = useT();
  const edited = !!onOmit;
  const [open, setOpen] = useState(edited);
  const id = useId();
  const piece = (key: string, label: string, body: ReactNode) => (
    <div key={key} className="flex min-w-0 items-start gap-1 px-3 py-1.5">
      <div className="min-w-0 flex-1">
        <div className="text-[12px] text-faint">{label}</div>
        {body}
      </div>
      {onOmit && <Away label={t.blocks.quote.omit(label)} onClick={() => onOmit(key)} />}
    </div>
  );
  const text = (v: string) => <div className="text-[13px] leading-[1.5] whitespace-pre-wrap [overflow-wrap:anywhere]">{v}</div>;
  return (
    <section aria-label={title} className="w-full min-w-0 overflow-hidden rounded-xl border bg-surface/60 text-left">
      <div className="flex h-9 items-center gap-2 pr-1.5 pl-3 text-[13px]">
        <Mark size={13} aria-hidden className="shrink-0 text-muted-foreground" />
        {edited ? (
          <span className="min-w-0 flex-1 truncate font-medium">{title}</span>
        ) : (
          <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex h-full min-w-0 flex-1 items-center gap-2 text-left">
            <span className="min-w-0 truncate font-medium">{title}</span>
            <ChevronDown size={14} aria-hidden className={cn("mr-1.5 ml-auto shrink-0 text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
          </button>
        )}
        {onRemove && <Away label={t.blocks.quote.remove} onClick={onRemove} />}
      </div>
      <Collapse id={id} open={open}>
        <div tabIndex={edited ? 0 : undefined} role={edited ? "group" : undefined} aria-label={edited ? title : undefined} className={cn("border-t py-1", edited && "max-h-60 overflow-y-auto")}>
          {question && piece("question", t.blocks.quote.question, text(question))}
          {answer && piece("answer", t.blocks.quote.answer, text(answer))}
          {calls.map((c) => (
            <div key={c.id} className="flex min-w-0 items-start gap-1 pr-3">
              <ul className="min-w-0 flex-1">
                <ToolCall
                  icon={<Wrench size={13} />}
                  title={c.tool}
                  status={c.error ? "error" : "done"}
                  message={c.error}
                  input={c.input && typeof c.input === "object" ? Object.fromEntries(Object.entries(c.input).map(([k, v]) => [k, show(v)])) : undefined}
                  output={c.output !== undefined ? <pre className="whitespace-pre-wrap [overflow-wrap:anywhere]">{show(c.output)}</pre> : undefined}
                />
              </ul>
              {onOmit && (
                <span className="pt-2">
                  <Away label={t.blocks.quote.omit(c.tool)} onClick={() => onOmit(c.id)} />
                </span>
              )}
            </div>
          ))}
        </div>
      </Collapse>
      {note && <p className="border-t px-3 py-2 text-[12.5px] text-muted-foreground">{note}</p>}
    </section>
  );
}

function Away({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button type="button" onClick={onClick} aria-label={label} title={label} className="grid size-7 shrink-0 place-items-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground">
      <X size={14} aria-hidden />
    </button>
  );
}
