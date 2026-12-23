import { useState } from "react";
import { ArrowRight, Check, CircleAlert, LoaderCircle, Play, ScanSearch } from "lucide-react";
import { Button } from "../arc/button/button";
import { Shimmer } from "../blocks/Shimmer";
import { useT } from "@/i18n";
import { startOffered, useDraft } from "@/lib/store";
import { PREPARE, PrepareRow } from "./Prepare";

// START_TOOL is the part of an answer that started a scenario over the object, on the word of the person: the
// core writes it with the run it made, or with why it made none, and adds the status when that run ends.
// Without either the answer only offers it: the button starts it.
export const START_TOOL = "charter.start_action";

// StartCard shows a scenario started from the conversation while it runs and how it ended. onDone goes on with
// its result: the agent reads it with the next message.
export function StartCard({ args, result, error, answer, onDone, went }: { args: unknown; result: unknown; error?: string; answer?: string; onDone?: (label: string) => void; went: (label: string) => boolean }) {
  const u = useT().start;
  const { scenario = "", label = "" } = (args ?? {}) as { scenario?: string; label?: string };
  const run = result as { status?: string; error?: string } | undefined;
  const d = useDraft();
  const live = d.actions.find((a) => a.scenario === scenario);
  const name = live?.label || label || scenario;
  const [pressed, setPressed] = useState(false);
  // an offer nobody took here may have been taken by the word of the person or on the panel
  const offered = !run && !error && !live?.running && !pressed;
  const fresh = offered && !!live && live.ran > 0 && !live.stale;
  const held = offered && !fresh ? live?.problems?.[0] : undefined;
  if (scenario === PREPARE)
    return <PrepareRow d={d} id={(result as { preparation?: string } | undefined)?.preparation} error={error} label={label} onStart={answer ? () => startOffered(scenario, answer) : undefined} />;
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
          <h4 className="truncate text-[14px] font-medium">{name}</h4>
          <p className="flex items-center gap-1.5 text-[13px] text-muted-foreground">
            {offered && !fresh ? (
              <span className="line-clamp-2 [overflow-wrap:anywhere]">{held ? u.held(held) : u.offered}</span>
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
        {offered && !fresh && answer && (
          <Button size="sm" disabled={!!held} onClick={() => void press()}>
            <Play size={13} aria-hidden /> {u.start}
          </Button>
        )}
        {done && !fresh && onDone && !went(name) && (
          <Button size="sm" onClick={() => onDone(name)}>
            {u.next} <ArrowRight size={14} />
          </Button>
        )}
      </div>
    </section>
  );
}
