import { useEffect, useMemo, useState } from "react";
import { KeyRound, Plug } from "lucide-react";
import { Button } from "../arc/button/button";
import { usePoll } from "../agents/poll";
import { stateOf, SystemDialog, systemActionsOf } from "../agents/Systems";
import { useT } from "@/i18n";
import { agentSystems, ApiError, type SystemItem } from "@/lib/api";

// OpenSystems are the systems the draft names and nobody connected yet, by the word of the core: the way to connect
// them stands under the talk whether or not the agent thought of a card. shown are those with a card in the last
// answer already; beat changes when the talk moves on.
export function OpenSystems({ object, agent, shown, beat }: { object: string; agent: string; shown: string[]; beat: string }) {
  const u = useT().systems;
  const of = useMemo(() => ({ agent, object }), [agent, object]);
  const { data, refresh } = usePoll(
    () =>
      agentSystems(of).then(
        (r) => r.items,
        // no package yet, a draft of somebody else, systems are off: nothing to connect here
        (e) => {
          if (e instanceof ApiError && e.status < 500) return [] as SystemItem[];
          throw e;
        },
      ),
    [of],
    { interval: 20_000 },
  );
  useEffect(refresh, [beat, refresh]);
  const [open, setOpen] = useState<string>();
  const actions = useMemo(() => systemActionsOf(of, refresh), [of, refresh]);
  const left = (data ?? []).filter((i) => !i.unused && stateOf(i) !== "ok" && stateOf(i) !== "stopped");
  const rows = left.filter((i) => !shown.includes(i.name) || i.name === open);
  return (
    <>
      {rows.length > 0 && (
        <ul aria-label={u.open} className="mx-auto mb-2 w-full max-w-[680px] divide-y rounded-xl border bg-card shadow-panel">
          {rows.map((i) => (
            <li key={i.name} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2.5 text-[13px]">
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
      <SystemDialog item={left.find((i) => i.name === open)} onClose={() => setOpen(undefined)} actions={actions} />
    </>
  );
}
