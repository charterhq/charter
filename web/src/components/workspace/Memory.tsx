import { ChevronDown } from "lucide-react";
import { useId, useState } from "react";
import { Tooltip } from "../arc/tooltip/tooltip";
import { Collapse } from "../blocks/Collapse";
import { useT } from "@/i18n";
import type { Notes } from "@/lib/api";
import { memoryOf, useDraft, type Room } from "@/lib/store";
import { cn } from "@/lib/utils";

// How much of a thread its agent remembers. While there is room nothing is said; near the limit a small meter stands by
// the prompt box; once the oldest messages are folded, a line stands under the last of them and opens the notes.

const TELL = 0.7;

export function MemoryUsed({ used }: { used: number }) {
  const m = useT().ws.memory;
  if (used < TELL) return null;
  const n = Math.round(used * 100);
  return (
    <Tooltip content={`${m.used(n)}. ${m.hint}`} side="top">
      <span tabIndex={0} role="meter" aria-valuenow={n} aria-valuemin={0} aria-valuemax={100} aria-label={m.used(n)} className="flex shrink-0 items-center gap-1.5 rounded-md text-small tabular-nums">
        <span aria-hidden className="h-1 w-8 overflow-hidden rounded-full bg-accent">
          <span className="block h-full rounded-full bg-muted-foreground transition-[width] duration-300" style={{ width: `${n}%` }} />
        </span>
        {m.usedShort(n)}
      </span>
    </Tooltip>
  );
}

const ORDER = ["goal", "constraints", "decided", "facts", "open", "done"] as const;

export function FoldLine({ room }: { room: Room }) {
  const m = useT().ws.memory;
  const object = useDraft().id;
  const id = useId();
  const memory = room.memory!;
  const [open, setOpen] = useState(false);
  const [notes, setNotes] = useState<{ of: string | null; is?: Notes; failed?: boolean }>();
  const has = memory.updated_at !== null; // only a loss: there are no notes to open yet
  // the notes on screen stay until the next ones are here
  const toggle = async () => {
    if (open) return setOpen(false);
    if (notes?.of !== memory.updated_at || notes?.failed) {
      const v = await memoryOf(object, room.id);
      setNotes({ of: v?.updated_at ?? null, is: v?.summary ?? notes?.is, failed: !v?.summary });
    }
    setOpen(true);
  };
  const label = memory.missing ? m.missing : m.above;
  const line = <span aria-hidden className="h-px min-w-4 flex-1 bg-border" />;
  return (
    <div data-memory className="min-w-0">
      <div className="flex items-center gap-3 text-small text-muted-foreground">
        {line}
        {has ? (
          <button type="button" aria-expanded={open} aria-controls={id} onClick={() => void toggle()} className="flex min-w-0 items-center gap-1 text-center transition-colors hover:text-foreground">
            {label}
            <ChevronDown size={14} aria-hidden className={cn("shrink-0 transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
          </button>
        ) : (
          <span className="min-w-0 text-center">{label}</span>
        )}
        {line}
      </div>
      <Collapse id={id} open={open}>
        <div className="mt-3 space-y-3 rounded-xl border bg-card px-4 py-3 text-ui">
          {notes?.failed && <p className="text-muted-foreground">{m.failed}</p>}
          {ORDER.filter((k) => notes?.is?.[k]?.length).map((k) => (
            <section key={k}>
              <h3 className="text-small text-muted-foreground">{m.parts[k]}</h3>
              <ul className="mt-1 list-disc space-y-0.5 pl-4 [overflow-wrap:anywhere]">
                {notes!.is![k]!.map((s, i) => (
                  <li key={i}>{s}</li>
                ))}
              </ul>
            </section>
          ))}
          <p className="text-small text-faint">{m.fix}</p>
        </div>
      </Collapse>
    </div>
  );
}
