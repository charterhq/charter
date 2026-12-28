import { RefreshCw } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { stateOf, SystemDialog, systemActionsOf } from "../agents/Systems";
import { Checkbox } from "../arc/checkbox/checkbox";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { useT } from "@/i18n";
import { agentSystem, ApiError, draftSteps, setDraftStep, type DraftStep, type DraftSteps as Steps, type Of, type SystemItem } from "@/lib/api";
import type { Draft } from "@/lib/store";
import { cn } from "@/lib/utils";

// the list read last, by draft: the panel and the chat open with it and change it in place
const seen = new Map<string, Steps>();

// DraftSteps is what the agent of a draft changes in other systems, in its order. A person sets two things of a step by
// hand: whether it asks, and whether the rest stands on it. The order, the links and the values are the builder's: they
// are said here and changed by words. only – the scenarios to show, without it all.
export function DraftSteps({ d, only, className }: { d: Draft; only?: string[]; className?: string }) {
  const t = useT();
  const u = t.ws.steps;
  const [data, setData] = useState(seen.get(d.id));
  const [failed, setFailed] = useState<string>();
  const [busy, setBusy] = useState<string>();
  const [system, setSystem] = useState<{ it: SystemItem; auto: string }>();
  // steps that cannot go by themselves yet, for no event says what they change
  const [blind, setBlind] = useState<string[]>([]);
  const of: Of = useMemo(() => ({ agent: d.work?.agent ?? "draft", object: d.id }), [d.work?.agent, d.id]);
  const keep = (x: Steps) => {
    seen.set(d.id, x);
    setData(x);
  };
  const read = () => draftSteps(d.id).then(keep, () => undefined); // what stands stays: the next change reads it again
  useEffect(() => {
    let live = true;
    draftSteps(d.id).then(
      (x) => live && keep(x),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [d.id, d.rev]); // eslint-disable-line react-hooks/exhaustive-deps
  const actions = useMemo(() => systemActionsOf(of, () => void read()), [of]); // eslint-disable-line react-hooks/exhaustive-deps
  const scenarios = (data?.scenarios ?? []).filter((s) => !only || only.includes(s.name));
  if (!scenarios.length) return null;
  const set = async (scenario: string, s: DraftStep, change: { asks?: boolean; important?: boolean }) => {
    const key = `${scenario}/${s.id}`;
    setBusy(key);
    setFailed(undefined);
    // the control stands where the person put it, the core has the last word
    setData((v) => v && { ...v, scenarios: v.scenarios.map((x) => (x.name === scenario ? { ...x, steps: x.steps.map((y) => (y.id === s.id ? { ...y, ...change } : y)) } : x)) });
    try {
      keep(await setDraftStep(d.id, { scenario, step: s.id, ...change }));
      // the owner agreed to it with a question: "by itself" is their word in the card of the system
      if (change.asks === false && s.held === "agreement") {
        const it = await agentSystem(of, s.function.split(".")[0]).catch(() => undefined);
        if (it && stateOf(it) === "ok") {
          const auto = s.function.split(".")[1];
          if (it.functions.find((f) => f.name === auto)?.auto_allowed) setSystem({ it, auto });
          else setBlind((v) => [...v, key]);
        }
      }
    } catch (e) {
      setFailed(e instanceof ApiError && e.status === 422 ? e.message : u.failed);
      setData(seen.get(d.id));
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <section aria-label={u.title} className={cn("overflow-hidden rounded-xl border bg-card", className)}>
      <header className="px-4 pt-3 pb-2.5">
        <h4 className="text-item font-medium">{u.title}</h4>
        <p className="mt-0.5 text-small text-faint">{u.hint}</p>
      </header>
      {scenarios.map((sc) => (
        <div key={sc.name} className="border-t">
          {data!.scenarios.length > 1 && <p className="px-4 pt-2.5 text-caption text-faint">{sc.name}</p>}
          {/* before the steps: the model makes these while it works, the list goes after it */}
          {!!sc.midway?.length && (
            <ul className={cn("divide-y", !!sc.steps.length && "border-b")}>
              {sc.midway.map((m) => (
                <li key={m.function} className="flex gap-3 px-4 py-2.5">
                  <RefreshCw size={14} aria-hidden className="mt-[3px] w-4 shrink-0 text-faint" />
                  <span className="min-w-0">
                    <span className="block text-ui font-medium [overflow-wrap:anywhere]">{m.title}</span>
                    <span className="block text-small text-faint">{m.held ? u.midwayHeld : u.midway(m.max)}</span>
                  </span>
                </li>
              ))}
            </ul>
          )}
          <ol className="divide-y">
            {sc.steps.map((s, i) => {
              const always = s.held === "system" || s.held === "created";
              const asks = s.asks || !!s.held;
              const needs = s.needs.map((id) => sc.steps.findIndex((x) => x.id === id) + 1).filter(Boolean);
              const line = [needs.length && u.after(needs), s.held === "agreement" && !s.asks && (blind.includes(`${sc.name}/${s.id}`) ? u.noEvent : u.agreement)].filter(Boolean).join(" · ");
              return (
                <li key={s.id} className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2.5">
                  <span className="flex min-w-0 flex-1 basis-48 gap-3">
                    <span aria-hidden className="w-4 shrink-0 text-right text-ui tabular-nums text-faint">
                      {i + 1}
                    </span>
                    <span className="min-w-0">
                      <span className="block text-ui font-medium [overflow-wrap:anywhere]">{s.title}</span>
                      {line && <span className="block text-small text-faint">{line}</span>}
                    </span>
                  </span>
                  <span className="flex min-h-9 shrink-0 items-center gap-1 max-sm:w-full max-sm:justify-between max-sm:pl-7">
                    {always || data!.closed ? (
                      <span title={s.held === "created" ? u.created : always ? u.always : undefined} className="text-small text-muted-foreground">
                        {asks ? (always ? u.asksAlways : u.asks) : u.auto}
                      </span>
                    ) : (
                      <SegmentedControl
                        label={u.modeOf(s.title)}
                        value={asks ? "ask" : "auto"}
                        onValueChange={(v) => void set(sc.name, s, { asks: v === "ask" })}
                        options={[
                          { value: "ask", label: u.asks },
                          { value: "auto", label: u.auto },
                        ]}
                      />
                    )}
                    <label title={u.importantHint} className={cn("flex items-center text-small", s.important ? "text-foreground" : "text-muted-foreground", !data!.closed && "cursor-pointer")}>
                      {/* the box is 44px to be hit with a finger */}
                      <Checkbox checked={s.important} disabled={data!.closed || busy === `${sc.name}/${s.id}`} onCheckedChange={(v) => void set(sc.name, s, { important: v === true })} className="-mr-2" />
                      {u.important}
                    </label>
                  </span>
                </li>
              );
            })}
          </ol>
        </div>
      ))}
      <p role="status" className={cn("px-4 pb-2.5 text-small text-destructive", !failed && "sr-only")}>
        {failed}
      </p>
      <SystemDialog item={system?.it} auto={system?.auto} onClose={() => setSystem(undefined)} actions={actions} />
    </section>
  );
}
