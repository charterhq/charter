import { ChevronRight, PanelLeft, Plus, SquarePen } from "lucide-react";
import { useState } from "react";
import { Cube } from "../agents/Cube";
import type { AgentRow } from "../agents/types";
import { Collapse } from "../blocks/Collapse";
import { Spinner } from "../blocks/status";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The list on the left: agents, and under each its threads. An agent folds; "+" on it opens a new thread.

export type RailThread = { id: string; title: string; running: boolean };
// object: the draft the threads are about; without one the agent is published and has nothing to talk about here
export type RailItem = { key: string; title: string; object?: string; row?: AgentRow; threads: RailThread[] };

export function Rail({ items, open, current, item, creating, canCreate, whyNot, more, onToggle, onThread, onNew, onAgent, onNewAgent, onPoint, onHide }: {
  items: RailItem[];
  open: Set<string>;
  current?: string;
  item?: string;
  creating: boolean;
  canCreate: boolean;
  whyNot?: string;
  // reads the next page of drafts, when there is one
  more?: () => Promise<void>;
  onToggle: (key: string) => void;
  onThread: (object: string, id: string) => void;
  onNew: (object: string) => void;
  onAgent: (name: string) => void;
  onNewAgent: () => void;
  onPoint: (object: string) => void;
  onHide: () => void;
}) {
  const t = useT();
  const [reading, setReading] = useState(false);
  return (
    <div className="flex h-full flex-col px-2.5 py-2">
      <div className="flex items-center gap-1">
        <button type="button" onClick={onNewAgent} disabled={!canCreate} title={whyNot} aria-current={creating ? "page" : undefined} className={cn(line, "flex-1 disabled:opacity-50 disabled:hover:bg-transparent", creating && "bg-accent text-foreground")}>
          <SquarePen size={16} aria-hidden className="shrink-0" />
          <span className="truncate">{t.ws.newAgent}</span>
        </button>
        <button type="button" onClick={onHide} aria-label={t.ws.hideRail} title={t.ws.hideRail} className={small}>
          <PanelLeft size={16} aria-hidden />
        </button>
      </div>
      <p className="mt-4 px-1.5 pb-1 text-[12.5px] text-faint">{t.ws.agents}</p>
      <nav aria-label={t.ws.agents} className="-mx-1 min-h-0 flex-1 overflow-y-auto px-1 pb-3">
        {!items.length && <p className="px-1.5 py-1 text-[13px] text-faint">{t.ws.noAgents}</p>}
        <ul className="space-y-0.5">
          {items.map((a) => {
            const isOpen = open.has(a.key);
            const running = a.threads.some((x) => x.running);
            const state = running ? "working" : (a.row?.state ?? "idle");
            const cube = <Cube name={a.row?.name ?? a.key} color={a.row?.color} state={state} size={20} still={state !== "working"} className={cn(a.object && "transition-opacity group-hover:opacity-0 [@media(hover:none)]:opacity-100")} />;
            if (!a.object)
              return (
                <li key={a.key}>
                  <button type="button" aria-current={item === a.key ? "page" : undefined} onClick={() => onAgent(a.row!.name)} className={cn(line, "w-full", item === a.key && "bg-accent text-foreground")}>
                    <span className="grid size-5 shrink-0 place-items-center">{cube}</span>
                    <span className="min-w-0 flex-1 truncate font-medium">{a.title}</span>
                  </button>
                </li>
              );
            const object = a.object;
            return (
              <li key={a.key}>
                <div className="group relative" onPointerEnter={() => onPoint(object)}>
                  <button type="button" aria-expanded={isOpen} onClick={() => onToggle(a.key)} className={cn(line, "w-full", item === a.key && "text-foreground")}>
                    {/* the cube turns into the arrow under the pointer, so the name keeps the whole row */}
                    <span className="relative grid size-5 shrink-0 place-items-center">
                      {cube}
                      <ChevronRight size={14} aria-hidden className={cn("absolute opacity-0 transition-[opacity,transform] duration-200 ease-[cubic-bezier(.22,1,.36,1)] group-hover:opacity-100 [@media(hover:none)]:opacity-0", isOpen && "rotate-90")} />
                    </span>
                    <span className="min-w-0 flex-1 truncate font-medium">{a.title}</span>
                    {/* the place of the badge and, under the pointer, of "+" */}
                    <span className="flex min-w-7 shrink-0 justify-end transition-opacity group-hover:opacity-0 [@media(hover:none)]:pr-7 [@media(hover:none)]:opacity-100">
                      {!a.row && <span className="rounded-full border px-1.5 text-[11px] leading-4 text-faint">{t.ws.draft}</span>}
                    </span>
                  </button>
                  <button
                    type="button"
                    onClick={() => onNew(object)}
                    aria-label={t.ws.newThreadIn(a.title)}
                    title={t.ws.newThread}
                    className={cn(small, "absolute top-0.5 right-0.5 size-[26px] opacity-0 group-hover:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:opacity-100")}
                  >
                    <Plus size={15} aria-hidden />
                  </button>
                </div>
                <Collapse open={isOpen}>
                  <ul className="space-y-0.5 pt-0.5 pb-1.5">
                    {a.threads.map((x) => (
                      <li key={x.id}>
                        <button type="button" aria-current={current === x.id ? "page" : undefined} onClick={() => onThread(object, x.id)} className={cn(line, "w-full pl-[34px]", current === x.id && "bg-accent text-foreground")}>
                          <span className="min-w-0 flex-1 truncate">{x.title}</span>
                          {x.running && <Spinner size={13} className="shrink-0" />}
                        </button>
                      </li>
                    ))}
                    {!a.threads.length && (
                      <li>
                        <button type="button" onClick={() => onNew(object)} className={cn(line, "w-full pl-[34px] text-faint")}>
                          {t.ws.newThread}
                        </button>
                      </li>
                    )}
                  </ul>
                </Collapse>
              </li>
            );
          })}
        </ul>
        {more && (
          <button
            type="button"
            disabled={reading}
            onClick={() => {
              setReading(true);
              void more().catch(() => undefined).finally(() => setReading(false));
            }}
            className={cn(line, "mt-1 w-full text-faint disabled:opacity-60")}
          >
            {t.ws.more}
          </button>
        )}
      </nav>
    </div>
  );
}

const line = "flex h-[30px] items-center gap-2 rounded-md px-1.5 text-left text-[13px] text-muted-foreground transition-colors hover:bg-accent hover:text-foreground";
export const small = "grid size-[30px] shrink-0 place-items-center rounded-lg text-muted-foreground transition-colors hover:bg-accent hover:text-foreground";
