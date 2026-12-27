import { useState } from "react";
import { ArrowRight, Check, Plus } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { useT } from "@/i18n";
import { agentSystem, ApiError, catalogSystems, openAgentDraft, type CatalogSystem, type Of, type SystemItem } from "@/lib/api";
import { openSettings } from "@/lib/nav";
import { useDraft } from "@/lib/store";
import { FunctionName, SystemDialog, systemActionsOf, stateOf } from "./Systems";

// a longer list is looked through by a word
const MANY = 12;

const Told = ({ f }: { f: CatalogSystem["functions"][number] }) => (
  <>
    <FunctionName f={f} />
    {f.words && <span className="block text-small text-muted-foreground">{f.words}</span>}
  </>
);

// AddSystem connects a system of the installation to an agent without a word to a model (030): the system, what
// the agent does there, then the same dialog as in the conversation. The core writes it into the draft.
export function AddSystem({ agent, onDraft }: { agent: string; onDraft: () => void }) {
  const t = useT();
  const u = t.systems;
  const { admin, person } = useDraft();
  const [open, setOpen] = useState(false);
  const [all, setAll] = useState<CatalogSystem[]>();
  const [system, setSystem] = useState<CatalogSystem>();
  const [scenarios, setScenarios] = useState<string[]>();
  const [scenario, setScenario] = useState<string>();
  const [reads, setReads] = useState<string[]>([]);
  const [change, setChange] = useState<string>();
  const [word, setWord] = useState("");
  const [asked, setAsked] = useState<{ of: Of; item: SystemItem }>();
  const [done, setDone] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const say = (e: unknown) => setError(e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e));
  const start = async () => {
    setBusy(true);
    setError(undefined);
    setDone(undefined);
    try {
      setAll((await catalogSystems()).items.filter((s) => !s.stopped && s.functions.some((f) => f.allowed)));
      setOpen(true);
    } catch (e) {
      say(e);
    } finally {
      setBusy(false);
    }
  };
  const pick = (s?: CatalogSystem) => {
    setSystem(s);
    setReads([]);
    setChange(undefined);
    setWord("");
    setScenarios(undefined);
    setScenario(undefined);
    setError(undefined);
  };
  const close = () => {
    setOpen(false);
    pick(undefined);
  };
  const next = async () => {
    if (!system) return;
    setBusy(true);
    setError(undefined);
    try {
      const of: Of = { agent, object: (await openAgentDraft(agent)).object_id, functions: change ? [...reads, change] : reads, scenario };
      setAsked({ of, item: await agentSystem(of, system.name) });
      close();
    } catch (e) {
      if (e instanceof ApiError && e.code === "scenario_required" && Array.isArray(e.body.scenarios)) setScenarios(e.body.scenarios as string[]);
      else say(e);
    } finally {
      setBusy(false);
    }
  };
  const usable = system?.functions.filter((f) => f.allowed) ?? [];
  const has = (f: (typeof usable)[number]) => {
    const text = `${f.name} ${f.title} ${f.words ?? ""}`.toLowerCase().replace(/_/g, " ");
    return word.toLowerCase().replace(/_/g, " ").split(/\s+/).every((w) => text.includes(w));
  };
  // what is chosen stays in sight, whatever the word
  const allowed = (effect: "read" | "change") => usable.filter((f) => f.effect === effect && (has(f) || f.name === change || reads.includes(f.name)));
  const found = allowed("read").length + allowed("change").length > 0;
  return (
    <div className="flex flex-wrap items-center gap-3">
      <Button size="sm" variant="secondary" disabled={busy} onClick={start}>
        <Plus size={14} /> {u.add}
      </Button>
      {done && (
        <span className="flex flex-wrap items-center gap-2 text-ui text-muted-foreground">
          <Check size={15} className="text-success" aria-hidden /> {u.inDraft(done)}
          <Button size="sm" variant="ghost" onClick={onDraft}>
            {u.openDraft} <ArrowRight size={14} />
          </Button>
        </span>
      )}
      {error && !open && (
        <span role="alert" className="text-ui text-destructive [overflow-wrap:anywhere]">
          {error}
        </span>
      )}
      <Dialog open={open} onOpenChange={(o) => !o && close()}>
        <DialogContent title={system ? u.pickFunctions(system.title) : u.pickSystem} description={system ? u.pickFunctionsText : u.pickSystemText}>
          {!system ? (
            <ul className="divide-y overflow-hidden rounded-[10px] border">
              {all?.map((s) => (
                <li key={s.name}>
                  <button type="button" className="flex w-full items-center justify-between gap-3 px-3 py-2.5 text-left text-item hover:bg-muted/50" onClick={() => pick(s)}>
                    {s.title} <ArrowRight size={14} className="shrink-0 text-muted-foreground" aria-hidden />
                  </button>
                </li>
              ))}
              {all?.length === 0 && (
                <li className="space-y-2.5 px-3 py-2.5 text-ui text-muted-foreground">
                  <p>{admin && person ? t.mcp.noSystemsText : u.noSystems}</p>
                  {admin && person && (
                    <Button size="sm" variant="secondary" onClick={() => openSettings("integrations")}>
                      {t.mcp.toSettings}
                    </Button>
                  )}
                </li>
              )}
            </ul>
          ) : (
            <form
              className="space-y-4"
              onSubmit={(e) => {
                e.preventDefault();
                void next();
              }}
            >
              {usable.length > MANY && <Input label={u.find} value={word} onChange={(e) => setWord(e.target.value)} />}
              {!found && <p className="text-ui text-muted-foreground">{u.noneFound}</p>}
              <div className={usable.length > MANY ? "-mx-1 h-[min(46vh,420px)] space-y-4 overflow-y-auto px-1" : "space-y-4"}>
                {allowed("change").length > 0 && (
                  <fieldset className="space-y-1.5">
                    <legend className="text-ui font-medium">{u.changes}</legend>
                    {[undefined, ...allowed("change")].map((f) => (
                      <label key={f?.name ?? ""} className="flex items-start gap-2 text-ui">
                        <input type="radio" name="change" className="mt-0.5 accent-[var(--primary)]" checked={change === f?.name} onChange={() => setChange(f?.name)} />
                        <span className="min-w-0 [overflow-wrap:anywhere]">{f ? <Told f={f} /> : u.nothing}</span>
                      </label>
                    ))}
                  </fieldset>
                )}
                {allowed("read").length > 0 && (
                  <fieldset className="space-y-1.5">
                    <legend className="text-ui font-medium">{u.reads}</legend>
                    {allowed("read").map((f) => (
                      <label key={f.name} className="flex items-start gap-2 text-ui">
                        <input
                          type="checkbox"
                          className="mt-0.5 accent-[var(--primary)]"
                          checked={reads.includes(f.name)}
                          onChange={(e) => setReads((v) => (e.target.checked ? [...v, f.name] : v.filter((n) => n !== f.name)))}
                        />
                        <span className="min-w-0 [overflow-wrap:anywhere]"><Told f={f} /></span>
                      </label>
                    ))}
                  </fieldset>
                )}
              </div>
              {scenarios && (
                <fieldset className="space-y-1.5">
                  <legend className="text-ui font-medium">{u.pickScenario}</legend>
                  {scenarios.map((s) => (
                    <label key={s} className="flex items-center gap-2 text-ui">
                      <input type="radio" name="scenario" className="accent-[var(--primary)]" checked={scenario === s} onChange={() => setScenario(s)} />
                      {s}
                    </label>
                  ))}
                </fieldset>
              )}
              {error && (
                <p role="alert" className="text-ui text-destructive [overflow-wrap:anywhere]">
                  {error}
                </p>
              )}
              <div className="flex justify-end gap-2 pt-1">
                <DialogClose asChild>
                  <Button type="button" variant="ghost">
                    {u.cancel}
                  </Button>
                </DialogClose>
                <Button type="submit" disabled={busy || (!change && !reads.length) || (!!scenarios && !scenario)}>
                  {u.nextStep} <ArrowRight size={14} />
                </Button>
              </div>
            </form>
          )}
        </DialogContent>
      </Dialog>
      <SystemDialog
        item={asked?.item}
        actions={systemActionsOf(asked?.of ?? { agent }, () => undefined)}
        onClose={() => setAsked(undefined)}
        onDone={(it) => stateOf(it) === "ok" && setDone(it.title)}
      />
    </div>
  );
}
