import { useEffect, useMemo, useState } from "react";
import { Lock } from "lucide-react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Switch } from "../arc/switch/switch";
import { useSay } from "../agents/keys";
import { FunctionName } from "../agents/Systems";
import { SearchField } from "./SearchField";
import { useT } from "@/i18n";
import type { CatalogSystem } from "@/lib/api";
import { functionsOf, switchFunctions, type FunctionItem, type Scope } from "@/lib/switches";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";

// a longer list is looked through by a word and opens by a press
const MANY = 8;
const nobody: FunctionItem["agents"] = [];

// Tools are what agents can do in the system, with a switch for each: the ceiling of every agent of the person, or of
// the organization for an administrator. What an agent may do under it is agreed in its own settings.
export function Tools({ system }: { system: CatalogSystem }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const admin = useDraft().admin;
  const [scope, setScope] = useState<Scope>("own");
  // the last answer for each side: a look at the other one and back draws at once
  const [known, setKnown] = useState<Partial<Record<Scope, FunctionItem[]>>>({});
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [asked, setAsked] = useState<FunctionItem[]>();
  const [word, setWord] = useState("");
  useEffect(() => {
    let live = true;
    setError(undefined);
    functionsOf(scope, system.name).then(
      (items) => live && setKnown((k) => ({ ...k, [scope]: items })),
      (e) => live && setError(say(e)),
    );
    return () => {
      live = false;
    };
  }, [scope, system.name]); // eslint-disable-line react-hooks/exhaustive-deps

  const items = known[scope];
  // until the answer the same rows stand without their switches working, so nothing moves
  const rows = useMemo<FunctionItem[]>(
    () => items ?? system.functions.map((f) => ({ name: f.name, title: f.title, words: f.words, effect: f.effect, listed: f.listed, on: f.allowed, off: f.allowed ? undefined : "installation", why: f.reason, agents: nobody, waits: 0 })),
    [items, system.functions],
  );
  const send = async (fns: FunctionItem[], on: boolean) => {
    setBusy(true);
    setError(undefined);
    try {
      const r = await switchFunctions(scope, system.name, fns, on);
      setKnown({ [scope]: r });
      setAsked(undefined);
    } catch (e) {
      setAsked(undefined);
      setError(say(e));
    } finally {
      setBusy(false);
    }
  };
  // who loses something is told first; nobody does – it is done at once
  const flip = (fns: FunctionItem[], on: boolean) => {
    if (!fns.length) return;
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
        {admin && (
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
      {error && (
        <p role="alert" className="mt-3 text-ui text-destructive [overflow-wrap:anywhere]">
          {error}
        </p>
      )}
      {(["read", "change"] as const).map((effect) => (
        <ToolList
          key={effect}
          title={effect === "read" ? t.systems.reads : t.systems.changes}
          items={found.filter((f) => f.effect === effect)}
          scope={scope}
          whole={needle !== ""}
          // only a change comes switched off
          fresh={effect === "change" && !!system.all_tools}
          disabled={!items || busy}
          onFlip={flip}
        />
      ))}
      {!found.length && <p className="mt-4 text-ui text-muted-foreground">{t.systems.noneFound}</p>}
      <OffDialog scope={scope} items={asked} busy={busy} onClose={() => setAsked(undefined)} onOff={() => asked && void send(asked, false)} />
    </section>
  );
}

// movable is what this side may switch: the installation is above both, an administrator above a person.
const movable = (f: FunctionItem, scope: Scope) => f.off !== "installation" && (scope === "org" || f.off !== "organization");

function ToolList(props: { title: string; items: FunctionItem[]; scope: Scope; whole: boolean; fresh: boolean; disabled: boolean; onFlip: (fns: FunctionItem[], on: boolean) => void }) {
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
          {title} <span className="tabular-nums">{on === items.length ? items.length : u.onOf(on, items.length)}</span>
        </h3>
        {/* a word shows a part of the group: a switch of the whole would do what is not seen */}
        {!props.whole && mine.length > 1 && (
          <label className="flex items-center gap-2.5 text-small text-muted-foreground">
            {u.wholeGroup}
            <Switch aria-label={u.groupOf(title)} checked={every} disabled={props.disabled} onCheckedChange={(v) => props.onFlip(mine.filter((f) => f.on !== v), v)} />
          </label>
        )}
      </div>
      <ul className="divide-y">
        {shown.map((f) => (
          <li key={f.name} className="flex items-center gap-4 px-4 py-2.5 text-ui">
            <span className={cn("min-w-0 flex-1 [overflow-wrap:anywhere]", !f.on && "text-muted-foreground")}>
              <FunctionName f={f} />
              {f.off === "new" && (
                <Badge size="sm" tone="info" className="ml-2 align-middle">
                  {u.isNew}
                </Badge>
              )}
              {f.words && <span className="block text-small text-muted-foreground">{f.words}</span>}
              <Under f={f} scope={scope} />
            </span>
            {movable(f, scope) ? (
              <Switch aria-label={f.title} checked={f.on} disabled={props.disabled} onCheckedChange={(v) => props.onFlip([f], v)} />
            ) : (
              <span className="grid w-[42px] shrink-0 place-items-center text-faint">
                <Lock size={14} aria-hidden />
              </span>
            )}
          </li>
        ))}
      </ul>
      {(shown.length < items.length || (props.fresh && !props.whole && mine.length > 1)) && (
        <div className="flex flex-wrap items-center gap-x-4 border-t px-4 py-2.5 text-small text-muted-foreground">
          {shown.length < items.length && (
            <button type="button" onClick={() => setAll(true)} className="text-ui hover:text-foreground">
              {u.showAll(items.length)}
            </button>
          )}
          {props.fresh && !props.whole && mine.length > 1 && <span>{u.groupNow}</span>}
        </div>
      )}
    </div>
  );
}

const nameOf = (a: FunctionItem["agents"][number], u: ReturnType<typeof useT>["keys"]) => `${a.agent || u.draft(a.title ?? "")}${a.owner ? ` (${a.owner})` : ""}`;

// Under says why a function is off, or who works with it.
function Under({ f, scope }: { f: FunctionItem; scope: Scope }) {
  const t = useT();
  const u = t.keys;
  const why = f.off === "installation" ? u.offInstallation(f.why ? (t.systems.why[f.why] ?? f.why) : "") : f.off === "organization" && scope === "own" ? u.offOrg : f.gone ? u.isGone : "";
  if (why) return <span className="block text-small text-muted-foreground">{why}</span>;
  if (!f.agents.length) return null;
  return <span className="block text-small text-muted-foreground">{u.allowedTo(f.agents.map((a) => nameOf(a, u)).join(", "))}</span>;
}

// OffDialog says who loses the functions before they go off.
function OffDialog({ scope, items, busy, onClose, onOff }: { scope: Scope; items?: FunctionItem[]; busy: boolean; onClose: () => void; onOff: () => void }) {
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
