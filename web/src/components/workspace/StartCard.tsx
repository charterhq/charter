import { useState } from "react";
import { ArrowRight, Check, CircleAlert, LoaderCircle, Play, ScanSearch } from "lucide-react";
import { Button } from "../arc/button/button";
import { Shimmer } from "../blocks/Shimmer";
import { useT } from "@/i18n";
import { startOffered, useDraft } from "@/lib/store";
import { PREPARE, startable, stepNow } from "./next";
import { PrepareRow } from "./Prepare";

// StartCard shows a scenario started from the conversation while it runs and how it ended. onDone goes on with
// its result: the agent reads it with the next message. An offer has its button while it stands in the last answer
// (fresh): the talk that went on made it a line of the past.
export function StartCard({ id, fresh: latest, args, result, error, answer, onDone, went }: { id: string; fresh: boolean; args: unknown; result: unknown; error?: string; answer?: string; onDone?: (label: string) => void; went: (label: string) => boolean }) {
  const u = useT().start;
  const { scenario = "", label = "" } = (args ?? {}) as { scenario?: string; label?: string };
  const run = result as { status?: string; error?: string } | undefined;
  const d = useDraft();
  const live = d.actions.find((a) => a.scenario === scenario);
  const name = live?.label || label || scenario;
  const [pressed, setPressed] = useState(false);
  const step = stepNow(d);
  const main = step.kind === "offer" && step.id === id;
  // while a decision waits or the agent is prepared nothing else starts
  const busy = step.kind === "confirm" || step.kind === "preparing" || step.kind === "answering";
  const canStart = !!answer && latest && !busy;
  // an offer nobody took here may have been taken by the word of the person or on the panel
  const offered = !run && !error && !live?.running && !pressed;
  const fresh = offered && !!live && live.ran > 0 && !live.stale;
  const held = offered && !fresh ? live?.problems?.[0] : undefined;
  if (scenario === PREPARE)
    return <PrepareRow d={d} id={(result as { preparation?: string } | undefined)?.preparation} error={error} label={label} main={main} last={latest} onStart={canStart ? () => startOffered(scenario, answer!) : undefined} />;
  const press = async () => {
    setPressed(true);
    await startOffered(scenario, answer!);
    setPressed(false);
  };
  const done = run?.status === "ok" || fresh;
  const failed = !!error || (!!run?.status && !done);
  const why = error || run?.error;
  return (
    <section aria-label={name} className="my-3 overflow-hidden rounded-xl border bg-card">
      <div className="flex min-h-[58px] items-center gap-3 px-4 py-2.5">
        <ScanSearch size={18} className="shrink-0 text-muted-foreground" aria-hidden />
        <div className="min-w-0 flex-1" role="status">
          <h4 className="truncate text-item font-medium">{name}</h4>
          <p className="flex items-center gap-1.5 text-ui text-muted-foreground">
            {offered && !fresh ? (
              <span className="line-clamp-2 [overflow-wrap:anywhere]">{!latest ? u.past : held ? u.held(held) : u.offered}</span>
            ) : failed ? (
              <>
                <CircleAlert size={13} className="shrink-0 text-destructive" aria-hidden />
                <span className="[overflow-wrap:anywhere]">
                  {error ? u.refused : u.failed}
                  {why ? `: ${why}` : ""}
                </span>
              </>
            ) : done ? (
              <>
                <Check size={13} className="shrink-0 text-success" aria-hidden />
                {u.done}
              </>
            ) : (
              <>
                <LoaderCircle size={13} className="shrink-0 animate-spin motion-reduce:animate-none" aria-hidden />
                <Shimmer active>{u.running}</Shimmer>
              </>
            )}
          </p>
        </div>
        {offered && !fresh && canStart && startable(d, scenario) && (
          <Button size="sm" variant={main ? "primary" : "secondary"} onClick={() => void press()}>
            <Play size={13} aria-hidden /> {u.start}
          </Button>
        )}
        {done && !fresh && onDone && !busy && !went(name) && (
          <Button size="sm" variant={main ? "primary" : "secondary"} onClick={() => onDone(name)}>
            {u.next} <ArrowRight size={14} />
          </Button>
        )}
      </div>
    </section>
  );
}
