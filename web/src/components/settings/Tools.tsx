import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Lock } from "lucide-react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Select } from "../arc/select/select";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Switch } from "../arc/switch/switch";
import { useToastStack } from "../arc/toast-stack/toast-stack";
import { Failed, useSay } from "../agents/keys";
import { FunctionName } from "../agents/Systems";
import { SearchField } from "./SearchField";
import { useT } from "@/i18n";
import type { CatalogSystem } from "@/lib/api";
import { editSystem } from "@/lib/org-systems";
import { functionsOf, switchFunctions, type FunctionItem, type Scope } from "@/lib/switches";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";

// a longer list is looked through by a word and opens by a press
const MANY = 8;
const nobody: FunctionItem["agents"] = [];

// Tools are what agents can do in the system, with a switch for each: the ceiling of every agent of the person, or of
// the organization for an administrator. What an agent may do under it is agreed in its own settings.
export function Tools({ system, version, alone }: { system: CatalogSystem; version: number; alone: boolean }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const { toast } = useToastStack();
  const { admin, person } = useDraft();
  // a session of a token has no agents of its own
  const [scope, setScope] = useState<Scope>(person ? "own" : "org");
  // the last answer for each side: a look at the other one and back draws at once
  const [known, setKnown] = useState<Partial<Record<Scope, FunctionItem[]>>>({});
  const [failed, setFailed] = useState<Partial<Record<Scope, string>>>({});
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [asked, setAsked] = useState<FunctionItem[]>();
  const [letting, setLetting] = useState<FunctionItem>();
  const [word, setWord] = useState("");
  // each question to the core has its number: an answer asked for before a change does not undo it on the screen
  const last = useRef<Record<Scope, number>>({ own: 0, org: 0 });
  const load = useCallback(
    (of: Scope) => {
      const n = ++last.current[of];
      setFailed((f) => ({ ...f, [of]: undefined }));
      functionsOf(of, system.name).then(
        (items) => n === last.current[of] && setKnown((k) => ({ ...k, [of]: items })),
        (e) => n === last.current[of] && setFailed((f) => ({ ...f, [of]: say(e) })),
      );
    },
    [system.name], // eslint-disable-line react-hooks/exhaustive-deps
  );
  useEffect(() => load(scope), [load, scope, version]);

  const items = known[scope];
  // one person is the whole organization and has nobody else to close for; what was closed for it before they open there
  const both = useRef(!alone);
  if (!alone || items?.some((f) => f.off === "organization")) both.current = true;
  // until the answer the same rows stand with no switch at all: nothing moves, and nothing is said that is not known
  const rows = useMemo<FunctionItem[]>(
    () => items ?? system.functions.map((f) => ({ name: f.name, title: f.title, words: f.words, effect: f.effect, listed: f.listed, on: f.allowed, off: f.allowed ? undefined : "installation", why: f.reason, agents: nobody, waits: 0 })),
    [items, system.functions],
  );
  const send = async (fns: FunctionItem[], on: boolean) => {
    const of = scope;
    last.current[of]++;
    setBusy(true);
    setError(undefined);
    try {
      const r = await switchFunctions(of, system.name, fns, on);
      last.current[of]++;
      setKnown((k) => ({ ...k, [of]: r }));
      setAsked(undefined);
      // what an administrator closes is seen on the side of the person too
      if (of === "org" && person) load("own");
    } catch (e) {
      if (on || !asked) toast({ type: "error", title: say(e) });
      setError(say(e));
      load(of);
    } finally {
      setBusy(false);
    }
  };
  // who loses something is told first; nobody does – it is done at once
  const flip = (fns: FunctionItem[], on: boolean) => {
    if (!fns.length) return;
    setError(undefined);
    if (!on && fns.some((f) => f.agents.length || f.waits || (scope === "org" && f.links))) setAsked(fns);
    else void send(fns, on);
  };
  const needle = word.trim().toLowerCase().replace(/_/g, " ");
  const found = rows.filter((f) => {
    const text = `${f.name} ${f.title} ${f.words ?? ""}`.toLowerCase().replace(/_/g, " ");
    return needle.split(/\s+/).every((w) => text.includes(w));
  });
  return (
    <section className="mt-8">
      <div className="flex flex-wrap items-end gap-3">
        <div className="min-w-0 flex-1 basis-72">
          <h2 className="text-body font-semibold">{u.can}</h2>
          <p className="mt-0.5 text-ui text-muted-foreground">
            {scope === "org" ? u.canOrg(system.title) : u.canText}
            {system.all_tools && !system.functions.some((f) => f.listed) && ` ${u.canLearn}`}
          </p>
        </div>
        {admin && person && both.current && (
          <SegmentedControl
            label={u.forWhom}
            value={scope}
            onValueChange={(v) => setScope(v as Scope)}
            options={[
              { value: "own", label: u.forMe },
              { value: "org", label: u.forOrg },
            ]}
          />
        )}
      </div>
      {rows.length > MANY && <SearchField label={u.findTool} value={word} onValue={setWord} className="mt-3" />}
      {!items && failed[scope] && (
        <div className="mt-3 flex flex-wrap items-center gap-3 text-ui">
          <p role="alert" className="min-w-0 text-destructive [overflow-wrap:anywhere]">
            {failed[scope]}
          </p>
          <Button size="sm" variant="secondary" onClick={() => load(scope)}>
            {u.retry}
          </Button>
        </div>
      )}
      {(["read", "change"] as const).map((effect) => (
        <ToolList
          key={effect}
          title={effect === "read" ? t.systems.reads : t.systems.changes}
          items={found.filter((f) => f.effect === effect)}
          scope={scope}
          whole={needle !== ""}
          alone={alone}
          note={system.all_tools ? (effect === "read" ? u.groupReads : scope === "org" ? u.groupOrg : u.groupChanges) : undefined}
          loaded={!!items}
          disabled={busy}
          onFlip={flip}
          onByItself={admin && person ? setLetting : undefined}
        />
      ))}
      {!found.length && <p className="mt-4 text-ui text-muted-foreground">{t.systems.noneFound}</p>}
      <ByItselfDialog system={system.name} f={letting} onClose={() => setLetting(undefined)} onDone={() => (setLetting(undefined), load(scope))} />
      <OffDialog scope={scope} items={asked} busy={busy} error={error} onClose={() => setAsked(undefined)} onOff={() => asked && void send(asked, false)} />
    </section>
  );
}

// Unknown holds the place of a switch until the core says how it stands.
const Unknown = () => <span aria-hidden className="block h-6 w-[42px] shrink-0 rounded-full bg-surface" />;

// movable is what this side may switch: the installation is above both, an administrator above a person.
const movable = (f: FunctionItem, scope: Scope) => f.off !== "installation" && (scope === "org" || f.off !== "organization");

function ToolList(props: { title: string; items: FunctionItem[]; scope: Scope; whole: boolean; alone: boolean; note?: string; loaded: boolean; disabled: boolean; onFlip: (fns: FunctionItem[], on: boolean) => void; onByItself?: (f: FunctionItem) => void }) {
  const { title, items, scope } = props;
  const u = useT().keys;
  const [all, setAll] = useState(false);
  if (!items.length) return null;
  const shown = all || props.whole ? items : items.slice(0, MANY);
  const mine = items.filter((f) => movable(f, scope));
  const on = mine.filter((f) => f.on).length;
  // some on and some off: a press turns the rest on, the next one everything off
  const every = mine.length > 0 && on === mine.length;
  return (
    <div className="mt-4 overflow-hidden rounded-xl border bg-card shadow-panel">
      <div className="flex min-h-11 items-center gap-3 border-b px-4 py-2">
        <h3 className="flex-1 text-small text-faint">
          {title} <span className="tabular-nums">{!props.loaded || on === items.length ? items.length : u.onOf(on, items.length)}</span>
        </h3>
        {/* a word shows a part of the group: a switch of the whole would do what is not seen */}
        {!props.whole && mine.length > 1 && (
          <label className="flex items-center gap-2.5 text-small text-muted-foreground">
            {u.wholeGroup}
            {props.loaded ? <Switch aria-label={u.groupOf(title)} checked={every} disabled={props.disabled} onCheckedChange={(v) => props.onFlip(mine.filter((f) => f.on !== v), v)} /> : <Unknown />}
          </label>
        )}
      </div>
      <ul className="divide-y">
        {shown.map((f) => (
          <li key={f.name} className="flex items-center gap-4 px-4 py-2.5 text-ui">
            <span className={cn("min-w-0 flex-1 [overflow-wrap:anywhere]", props.loaded && !f.on && "text-muted-foreground")}>
              <FunctionName f={f} />
              {f.off === "new" && (
                <Badge size="sm" tone="info" className="ml-2 align-middle">
                  {u.isNew}
                </Badge>
              )}
              {f.words && <span className="block text-small text-muted-foreground">{f.words}</span>}
              <Under f={f} scope={scope} alone={props.alone} />
              {props.onByItself && f.by_itself && (f.by_itself.args.length > 0 || f.by_itself.stale) && !f.gone && (
                <span className="block text-small text-muted-foreground">
                  {f.by_itself.target ? u.byItself(f.by_itself.target) : f.by_itself.stale ? u.byItselfStale : u.byItselfNever}{" "}
                  <button type="button" onClick={() => props.onByItself!(f)} className="underline underline-offset-2 hover:text-foreground">
                    {f.by_itself.target ? u.byItselfChange : u.byItselfLet}
                  </button>
                </span>
              )}
            </span>
            {!props.loaded ? (
              <Unknown />
            ) : movable(f, scope) ? (
              <Switch aria-label={f.title} checked={f.on} disabled={props.disabled} onCheckedChange={(v) => props.onFlip([f], v)} />
            ) : (
              <span className="grid w-[42px] shrink-0 place-items-center text-faint">
                <Lock size={14} aria-hidden />
              </span>
            )}
          </li>
        ))}
      </ul>
      {(shown.length < items.length || (props.note && !props.whole && mine.length > 1)) && (
        <div className="flex flex-wrap items-center gap-x-4 border-t px-4 py-2.5 text-small text-muted-foreground">
          {shown.length < items.length && (
            <button type="button" onClick={() => setAll(true)} className="text-ui hover:text-foreground">
              {u.showAll(items.length)}
            </button>
          )}
          {props.note && !props.whole && mine.length > 1 && <span>{props.note}</span>}
        </div>
      )}
    </div>
  );
}

const nameOf = (a: FunctionItem["agents"][number], u: ReturnType<typeof useT>["keys"]) => `${a.agent || u.draft(a.title ?? "")}${a.owner ? ` (${a.owner})` : ""}`;

// Under says why a function is off, or who works with it.
function Under({ f, scope, alone }: { f: FunctionItem; scope: Scope; alone: boolean }) {
  const t = useT();
  const u = t.keys;
  const why = f.off === "installation" ? u.offInstallation(f.why ? (t.systems.why[f.why] ?? f.why) : "") : f.off === "organization" && scope === "own" ? (alone ? u.offOrgAlone : u.offOrg) : f.gone ? u.isGone : "";
  if (why) return <span className="block text-small text-muted-foreground">{why}</span>;
  if (!f.agents.length) return null;
  return <span className="block text-small text-muted-foreground">{u.allowedTo(f.agents.map((a) => nameOf(a, u)).join(", "))}</span>;
}

// ByItselfDialog is where an administrator says that a change of a system added here is easily put back, and what names the
// thing it changes: only then may owners let their agents make it without a question.
function ByItselfDialog({ system, f, onClose, onDone }: { system: string; f?: FunctionItem; onClose: () => void; onDone: () => void }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const args = f?.by_itself?.args ?? [];
  const [picked, setPicked] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  useEffect(() => {
    setPicked(f?.by_itself?.target ?? (args.length === 1 ? args[0] : undefined));
    setError(undefined);
  }, [f]); // eslint-disable-line react-hooks/exhaustive-deps
  const save = async (target: string) => {
    setBusy(true);
    setError(undefined);
    try {
      await editSystem(system, { by_itself: { [f!.name]: target } });
      onDone();
    } catch (e) {
      setError(say(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog open={!!f} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={f ? u.byItselfTitle(f.title) : ""} description={u.byItselfText}>
        {f && (
          <div className="space-y-4">
            {args.length > 0 ? (
              <div className="space-y-1.5">
                <Select label={u.byItselfArg} placeholder={u.byItselfPick} value={picked ?? ""} onValueChange={setPicked} options={args.map((a) => ({ value: a, label: a }))} />
                <p className="text-small text-muted-foreground">{u.byItselfHint}</p>
              </div>
            ) : (
              <p className="text-ui text-muted-foreground">{u.byItselfNone}</p>
            )}
            <Failed text={error} />
            <div className="flex flex-wrap justify-end gap-2 pt-1">
              {(f.by_itself?.target || f.by_itself?.stale) && (
                <Button type="button" variant="ghost" disabled={busy} onClick={() => void save("")}>
                  {u.byItselfOff}
                </Button>
              )}
              <Button disabled={busy || !picked} loading={busy} onClick={() => void save(picked!)}>
                {u.byItselfSave}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

// OffDialog says who loses the functions before they go off.
function OffDialog({ scope, items, busy, error, onClose, onOff }: { scope: Scope; items?: FunctionItem[]; busy: boolean; error?: string; onClose: () => void; onOff: () => void }) {
  const t = useT();
  const u = t.keys;
  const names = [...new Set((items ?? []).flatMap((f) => f.agents.map((a) => nameOf(a, u))))];
  const waits = (items ?? []).reduce((n, f) => n + f.waits, 0);
  return (
    <Dialog open={!!items} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={items ? (scope === "org" ? u.closeTitle : u.offTitle)(items.length === 1 ? `"${items[0].title}"` : u.toolsN(items.length)) : ""} description={scope === "org" ? u.offTextOrg : u.offText}>
        {items && (
          <div className="space-y-4">
            <div className="space-y-1.5 text-ui">
              {names.length > 0 && <p className="[overflow-wrap:anywhere]">{u.offStops(names.join(", "))}</p>}
              {waits > 0 && <p className="text-muted-foreground">{u.closes(waits)}</p>}
              {scope === "org" && items.some((f) => f.links) && <p className="text-muted-foreground">{u.offLinks}</p>}
            </div>
            <Failed text={error} />
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {t.systems.cancel}
                </Button>
              </DialogClose>
              <Button disabled={busy} onClick={onOff}>
                {scope === "org" ? u.closeIt : u.offIt}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}
