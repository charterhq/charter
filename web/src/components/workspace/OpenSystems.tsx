import * as PopoverPrimitive from "@radix-ui/react-popover";
import { useEffect, useMemo, useState } from "react";
import { ChevronRight, KeyRound, Plug } from "lucide-react";
import { Button } from "../arc/button/button";
import { usePoll } from "../agents/poll";
import { stateOf, SystemDialog, systemActionsOf, type SystemActions } from "../agents/Systems";
import { useT } from "@/i18n";
import { agentSystems, ApiError, type SystemItem } from "@/lib/api";
import { cn } from "@/lib/utils";

// The systems of who answers in the thread, by the word of the core: a draft names them, a published agent works with
// them. One reading serves the shelf under the prompt box and the cards of what is not connected yet.

export type TalkSystems = { items: SystemItem[]; actions: SystemActions };

// beat changes when the talk moves on; off – there is nobody to ask about yet.
export function useSystems(object: string, agent: string, beat: string, on: boolean): TalkSystems {
  const of = useMemo(() => ({ agent, object: object || undefined }), [agent, object]);
  const { data, refresh } = usePoll(
    () =>
      agentSystems(of).then(
        (r) => r.items,
        // no package yet, an agent of somebody else, systems are off: nothing to connect here
        (e) => {
          if (e instanceof ApiError && e.status < 500) return [] as SystemItem[];
          throw e;
        },
      ),
    [of, on],
    { interval: 20_000, enabled: on },
  );
  useEffect(refresh, [beat, refresh]);
  const actions = useMemo(() => systemActionsOf(of, refresh), [of, refresh]);
  // what waits for a person comes first: it is not lost behind "+2"
  const items = useMemo(() => (data ?? []).filter((i) => !i.unused).sort((a, b) => Number(isOpen(b)) - Number(isOpen(a))), [data]);
  return { items, actions };
}

const isOpen = (i: SystemItem) => stateOf(i) !== "ok" && stateOf(i) !== "stopped";

// OpenSystems are the ones the draft names and nobody connected yet: the way to connect them stands under the talk
// whether or not the agent thought of a card. shown are those with a card in the last answer already.
export function OpenSystems({ systems, shown }: { systems: TalkSystems; shown: string[] }) {
  const u = useT().systems;
  const [open, setOpen] = useState<string>();
  const left = systems.items.filter(isOpen);
  const rows = left.filter((i) => !shown.includes(i.name) || i.name === open);
  return (
    <>
      {rows.length > 0 && (
        <ul aria-label={u.open} className="mx-auto mb-2 w-full max-w-[680px] divide-y rounded-xl border bg-card shadow-panel">
          {rows.map((i) => (
            <li key={i.name} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2.5 text-ui">
              <Plug size={15} className="shrink-0 text-muted-foreground" aria-hidden />
              <span className="min-w-0 flex-1 basis-40">
                <span className="font-medium">{i.title}</span> <span className="text-muted-foreground">· {u.state[stateOf(i)]}</span>
              </span>
              <Button size="sm" variant="secondary" onClick={() => setOpen(i.name)}>
                <KeyRound size={14} /> {i.state === "ok" ? u.review : i.state === "no_access" ? u.connect : u.reconnect}
              </Button>
            </li>
          ))}
        </ul>
      )}
      <SystemDialog item={left.find((i) => i.name === open)} onClose={() => setOpen(undefined)} actions={systems.actions} />
    </>
  );
}

// The mark of a system: its first letter, with a dot while it waits for a person.
function Mark({ item, ring }: { item: SystemItem; ring?: boolean }) {
  return (
    <span aria-hidden className={cn("relative grid size-5 shrink-0 place-items-center rounded-md border bg-card text-micro font-medium text-foreground", ring && "ring-2 ring-surface dark:ring-background", isOpen(item) && "z-10")}>
      {item.title.slice(0, 1).toUpperCase()}
      {isOpen(item) && <span className="absolute -top-0.5 -right-0.5 size-1.5 rounded-full bg-warning" />}
    </span>
  );
}

const MARKS = 3;

// SystemsMenu stands on the shelf: the marks of the systems, and a list with how each is doing. A row opens its dialog.
export function SystemsMenu({ systems }: { systems: TalkSystems }) {
  const t = useT();
  const u = t.systems;
  const [open, setOpen] = useState(false);
  const [picked, setPicked] = useState<string>();
  const { items } = systems;
  if (!items.length) return null;
  return (
    <>
      <PopoverPrimitive.Root open={open} onOpenChange={setOpen}>
        <PopoverPrimitive.Trigger asChild>
          <button type="button" aria-label={`${t.ws.systemsOf}: ${items.map((i) => i.title).join(", ")}`} className="-mr-1.5 flex h-8 shrink-0 items-center gap-2 rounded-lg px-1.5 transition-colors hover:bg-accent hover:text-foreground data-[state=open]:bg-accent data-[state=open]:text-foreground">
            <span className="hidden sm:inline">{t.ws.systems}</span>
            <span className="flex -space-x-1">
              {items.slice(0, MARKS).map((i) => (
                <Mark key={i.name} item={i} ring />
              ))}
            </span>
            {items.length > MARKS && <span className="text-small tabular-nums">+{items.length - MARKS}</span>}
          </button>
        </PopoverPrimitive.Trigger>
        <PopoverPrimitive.Portal>
          <PopoverPrimitive.Content side="top" align="end" sideOffset={6} collisionPadding={10} aria-label={t.ws.systemsOf} className="ws-menu z-50 w-[min(20rem,calc(100vw-20px))] rounded-xl border bg-popover p-1.5 shadow-floating outline-none">
            <p className="px-2 pt-1 pb-1.5 text-small text-faint">{t.ws.systemsOf}</p>
            <ul className="max-h-72 overflow-y-auto">
              {items.map((i) => (
                <li key={i.name}>
                  <button
                    type="button"
                    onClick={() => {
                      setOpen(false);
                      setPicked(i.name);
                    }}
                    className="flex w-full items-center gap-2.5 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-accent"
                  >
                    <Mark item={i} />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-ui text-foreground">{i.title}</span>
                      <span className="block truncate text-small text-faint">{u.state[stateOf(i)]}</span>
                    </span>
                    <ChevronRight size={14} aria-hidden className="shrink-0 text-faint" />
                  </button>
                </li>
              ))}
            </ul>
          </PopoverPrimitive.Content>
        </PopoverPrimitive.Portal>
      </PopoverPrimitive.Root>
      <SystemDialog item={items.find((i) => i.name === picked)} onClose={() => setPicked(undefined)} actions={systems.actions} />
    </>
  );
}
