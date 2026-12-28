import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ChevronDown, ChevronLeft, Ellipsis, KeyRound, Pencil, Plus, RefreshCw, RotateCw, Trash2 } from "lucide-react";
import { Button } from "../arc/button/button";
import { DropdownMenu } from "../arc/dropdown-menu/dropdown-menu";
import EmptyState from "../arc/empty-state/empty-state";
import { Select } from "../arc/select/select";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { useToastStack } from "../arc/toast-stack/toast-stack";
import { AddKeyDialog, agentTitle, DeleteKeyDialog, endsWord, keyWord, RenameKeyDialog, ReplaceKeyDialog, useSay } from "../agents/keys";
import { LinkKeyDialog } from "../agents/LinkKey";
import { SystemDialog, systemActionsOf } from "../agents/Systems";
import { Collapse } from "../blocks/Collapse";
import { AddMcpDialog, EditMcpDialog, RemoveMcpDialog, WhoseKeys } from "./OwnMcp";
import { SearchField } from "./SearchField";
import { AppDialog, useAppWord } from "./SignInApp";
import { Tools } from "./Tools";
import { Whole } from "./Whole";
import { formatDateTime, useLang, useT } from "@/i18n";
import { agentSystem, catalogSystems, mySystems, putMySystem, type CatalogSystem, type LinkItem, type LinkReads, type Of, type SystemItem } from "@/lib/api";
import { checkKey, loadKeys, needsLook, useKeys, works, type Key, type KeyAgent } from "@/lib/keys";
import { addedSystem, catalogEntries, orgPeople, type Entry, type OrgPeople, type SignInAppNow } from "@/lib/org-systems";
import { openAgent, openDraft, openSettings } from "@/lib/nav";
import { useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";
import { cn } from "@/lib/utils";

// what was shown last: a return draws it at once, the core replaces it quietly
let shownSystems: CatalogSystem[] | undefined;
const readSystems = () => catalogSystems().then((r) => (shownSystems = r.items));
// what reads links (028), a session of a token has no keys for it
let shownLinks: LinkItem[] | undefined;
let askedLinks = 0;
const readLinks = () => {
  const n = ++askedLinks;
  // an answer to an older question does not take the place of a newer one
  return mySystems().then(
    (r) => (n === askedLinks || !shownLinks ? (shownLinks = r) : shownLinks),
    () => (shownLinks ??= []),
  );
};

// who is in the organization: without an answer nobody is spoken of
let shownPeople: OrgPeople | undefined;
const readPeople = () => orgPeople().then(
  (r) => (shownPeople = r),
  () => (shownPeople ??= { administrators: [], alone: true }),
);

// the servers of the catalogue, asked for once by who may add one: without an answer a server is added by its address
let shownEntries: Entry[] | undefined;
const readEntries = () => catalogEntries().then(
  (r) => (shownEntries = r),
  () => shownEntries ?? [],
);

// Row is a system as the person has it: from the catalogue, or left of it by a key.
type Row = { name: string; title: string; system?: CatalogSystem; keys: Key[]; link?: LinkItem };
const broken = (r: Row) => r.keys.some((k) => !works(k));
const mine = (r: Row) => r.keys.length > 0;
const rank = (r: Row) => (broken(r) ? 0 : r.keys.some(needsLook) ? 1 : 2);

// Integrations are the systems agents work in (037): a list to find one in, and a page for each with the keys of the
// person and what agents can do there.
export default function Integrations() {
  const t = useT();
  const u = t.keys;
  const keys = useKeys();
  const open = useSearch().get("system");
  const [systems, setSystems] = useState(shownSystems);
  const [links, setLinks] = useState(shownLinks);
  const [people, setPeople] = useState(shownPeople);
  const [entries, setEntries] = useState(shownEntries);
  // a server of the catalogue, or one by its address
  const [adding, setAdding] = useState<Entry | "own">();
  const { admin, person } = useDraft();
  const { toast } = useToastStack();
  const [failed, setFailed] = useState(false);
  const load = useCallback(async () => {
    setFailed(false);
    try {
      const [s, l, p] = await Promise.all([readSystems(), readLinks(), readPeople(), loadKeys()]);
      setSystems(s);
      setLinks(l);
      setPeople(p);
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => void load(), [load]);
  // a server is added with a key, and only a person has one
  const adds = !!admin && !!person;
  useEffect(() => {
    if (adds) void readEntries().then(setEntries);
  }, [adds]);
  // the keyboard and a reader follow the page: to the title of a system, and back to the card it was opened from
  const main = useRef<HTMLElement>(null);
  const before = useRef(open);
  const ready = !!systems && !!keys && !!links && !!people && (!adds || !!entries);
  useEffect(() => {
    if (!ready || before.current === open) return;
    const from = before.current;
    before.current = open;
    const to = open ? main.current?.querySelector<HTMLElement>("h1") : main.current?.querySelector<HTMLElement>(`[data-system="${CSS.escape(from ?? "")}"]`);
    to?.focus({ preventScroll: !!open });
  }, [open, ready]);
  if (!systems || !keys || !links || !people || (adds && !entries)) return <Whole failed={failed} onRetry={load} />;

  const linkOf = (name: string) => links.find((l) => l.name === name);
  const rows: Row[] = systems.map((s) => ({ name: s.name, title: s.title, system: s, keys: keys.items.filter((k) => k.system === s.name), link: linkOf(s.name) }));
  // a key of a system that is gone stays seen
  for (const k of keys.items) {
    if (systems.some((s) => s.name === k.system)) continue;
    const row = rows.find((r) => r.name === k.system);
    if (row) row.keys.push(k);
    else rows.push({ name: k.system, title: k.title, keys: [k] });
  }
  const row = rows.find((r) => r.name === open);
  const offered = adds ? (entries ?? []).filter((e) => e.path || e.several || !systems.some((s) => [e.url, ...(e.regions ?? []).map((r) => r.url)].includes(s.server ?? ""))) : [];
  return (
    // each page starts at its top
    <main ref={main} key={row?.name ?? ""} className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-5xl px-4 py-5 md:px-6 md:py-8">
        {row ? (
          <SystemPage row={row} all={keys.items} alone={people.alone} onChange={load} />
        ) : (
          <>
            <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
              <div className="min-w-0 flex-1 basis-80">
                <h1 className="text-title font-semibold tracking-tight">{u.title}</h1>
                <p className="mt-1 max-w-3xl text-item text-muted-foreground">{u.intro}</p>
                {person && !admin && !people.alone && <p className="mt-1 text-ui text-muted-foreground">{t.mcp.onlyAdmin(people.administrators.join(", "))}</p>}
              </div>
              {adds && (
                <Button onClick={() => setAdding("own")}>
                  <Plus size={15} aria-hidden /> {t.mcp.add}
                </Button>
              )}
            </div>
            {rows.length + offered.length === 0 ? (
              <div className="mt-5 rounded-xl border bg-card py-10 shadow-panel">
                <EmptyState title={u.noSystems} description={adds ? t.mcp.noSystemsText : u.noSystemsText} />
              </div>
            ) : (
              <Catalogue rows={rows} offered={offered} adds={adds} onAdd={setAdding} />
            )}
            {keys.own.length > 0 && (
              <section className="mt-8">
                <h2 className="text-body font-semibold">{u.ownTitle}</h2>
                <p className="mt-0.5 text-ui text-muted-foreground">{u.ownText}</p>
                <ul className="mt-3 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
                  {keys.own.map((k) => (
                    <li key={`${k.system} ${k.agent ?? k.object}`} className="flex min-h-12 flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5 text-ui">
                      <span className="text-item font-medium">{k.system}</span>
                      <AgentLink a={k} />
                      <span className={cn("ml-auto", k.state === "ok" ? "text-muted-foreground" : "text-destructive")}>{u.state[k.state]}</span>
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </>
        )}
      </div>
      {adds && (
        <AddMcpDialog
          open={!!adding}
          entry={adding === "own" ? undefined : adding}
          alone={people.alone}
          onClose={() => setAdding(undefined)}
          onAdded={(s, here) =>
            // its page opens once the lists know it, unless the person closed the dialog meanwhile
            load().then(() => {
              toast({ type: "success", title: s.keyless ? t.mcp.addedKeyless(s.title) : t.mcp.added(s.title) });
              if (!here()) return;
              setAdding(undefined);
              openSettings("integrations", s.name);
            })
          }
        />
      )}
    </main>
  );
}

type Show = "all" | "used" | "free";
// what is looked for stays while the person opens a system and comes back
const looked: { word: string; show: Show; category?: string } = { word: "", show: "all" };

function Catalogue({ rows, offered, adds, onAdd }: { rows: Row[]; offered: Entry[]; adds: boolean; onAdd: (e: Entry) => void }) {
  const t = useT();
  const u = t.keys;
  const lang = useLang();
  const [, redraw] = useState(0);
  const look = (next: Partial<typeof looked>) => {
    Object.assign(looked, next);
    redraw((n) => n + 1);
  };
  const word = looked.word.trim().toLowerCase();
  const kind = (c: string) => u.categories[c] ?? c;
  const says = (...of: string[]) => word.split(/\s+/).every((w) => of.join(" ").toLowerCase().includes(w));
  const found = rows.filter((r) => {
    return says(r.name, r.title, r.system?.about ?? "", r.system?.category ? kind(r.system.category) : "") && (looked.show === "all" || mine(r) === (looked.show === "used"));
  });
  const more = looked.show === "used" ? [] : offered.filter((e) => says(e.name, e.title, e.about[lang], kind(e.category)));
  const categories = [...new Set([...rows.flatMap((r) => r.system?.category ?? []), ...offered.map((e) => e.category)])].sort((a, b) => kind(a).localeCompare(kind(b)));
  const category = categories.includes(looked.category ?? "") ? looked.category : undefined;
  const list = found.filter((r) => !category || r.system?.category === category).sort((a, b) => rank(a) - rank(b));
  const adding = more.filter((e) => !category || e.category === category).sort((a, b) => a.title.localeCompare(b.title));
  const groups: [string, Row[]][] = [
    [u.used, list.filter(mine)],
    [u.free, list.filter((r) => !mine(r))],
  ];
  return (
    <>
      <div className="mt-5 flex flex-wrap items-center gap-3">
        <SearchField label={u.find} value={looked.word} onValue={(word) => look({ word })} className="min-w-0 flex-1 basis-60" />
        <SegmentedControl
          label={u.filter}
          value={looked.show}
          onValueChange={(v) => look({ show: v as Show })}
          options={[
            { value: "all", label: u.all },
            { value: "used", label: u.used },
            { value: "free", label: u.free },
          ]}
        />
      </div>
      {categories.length > 1 && (
        <div className="mt-3 flex flex-wrap gap-1.5">
          {[undefined, ...categories].map((c) => (
            <button
              key={c ?? ""}
              type="button"
              aria-pressed={category === c}
              onClick={() => look({ category: c })}
              className={cn(
                "rounded-full border px-3 py-1 text-ui transition-colors",
                category === c ? "border-primary bg-primary text-primary-foreground" : "bg-card text-muted-foreground hover:border-border-strong hover:text-foreground",
              )}
            >
              {c ? kind(c) : u.anyCategory} <span className="tabular-nums opacity-70">{found.filter((r) => !c || r.system?.category === c).length + more.filter((e) => !c || e.category === c).length}</span>
            </button>
          ))}
        </div>
      )}
      {!list.length && !adding.length && (
        <div className="mt-5 rounded-xl border bg-card py-10 shadow-panel">
          <EmptyState title={u.noneFound} description={adds ? t.mcp.noneFoundText : u.noneFoundText} />
        </div>
      )}
      {groups.map(
        ([title, own]) =>
          own.length > 0 && (
            <section key={title} className="mt-6">
              <h2 className="text-body font-semibold">{title}</h2>
              <ul className="mt-3 grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
                {own.map((r) => (
                  <Card key={r.name} r={r} />
                ))}
              </ul>
            </section>
          ),
      )}
      {adding.length > 0 && (
        <section className="mt-6">
          <h2 className="text-body font-semibold">{t.mcp.canAdd}</h2>
          <p className="mt-0.5 text-ui text-muted-foreground">{t.mcp.canAddText}</p>
          <ul className="mt-3 grid gap-3 sm:grid-cols-2 xl:grid-cols-3">
            {adding.map((e) => (
              <Tiled key={e.name} name={e.name} title={e.title} about={e.about[lang]} entry onOpen={() => onAdd(e)}>
                <span className="text-muted-foreground">{e.sign_in ? (e.sign_in.as === "app" ? t.signInApp.wants : t.mcp.signsIn) : e.key === "none" ? u.noKeyNeeded : e.key === "optional" ? t.mcp.keyOptional : u.needsKey}</span>
              </Tiled>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

const Card = ({ r }: { r: Row }) => (
  <Tiled name={r.name} title={r.title} about={r.system?.about} onOpen={() => openSettings("integrations", r.name)}>
    <State r={r} u={useT().keys} />
  </Tiled>
);

// Tiled is one card of the list: a system that is here, or a server of the catalogue that is not yet.
function Tiled({ name, title, about, entry, onOpen, children }: { name: string; title: string; about?: string; entry?: boolean; onOpen: () => void; children: ReactNode }) {
  return (
    <li className="min-w-0">
      <button
        type="button"
        {...(entry ? { "data-entry": name } : { "data-system": name })}
        onClick={onOpen}
        className="flex h-full w-full flex-col rounded-xl border bg-card px-4 py-3.5 text-left shadow-panel transition-colors hover:border-border-strong"
      >
        <span className="flex w-full items-center gap-3">
          <Tile name={name} title={title} />
          <span className="min-w-0 flex-1 truncate text-item font-medium">{title}</span>
        </span>
        {about && <span className="mt-2.5 line-clamp-2 text-ui text-muted-foreground">{about}</span>}
        <span className="mt-auto pt-2.5 text-small">{children}</span>
      </button>
    </li>
  );
}

function State({ r, u }: { r: Row; u: ReturnType<typeof useT>["keys"] }) {
  const agents = new Set(r.keys.flatMap((k) => k.agents.map((a) => a.agent ?? a.object))).size;
  if (r.system?.stopped) return <span className="text-warning">{u.stopped(r.system.stopped_reason ?? "")}</span>;
  const bad = r.keys.find((k) => !works(k));
  if (bad) return <span className="text-destructive">{keyWord(bad, u)}</span>;
  if (r.keys.some(needsLook)) return <span className="text-warning">{u.waits}</span>;
  if (r.keys.length) return <span className={r.keys.every((k) => k.unproved) ? "text-muted-foreground" : "text-success"}>{`${keyWord(r.keys[0], u)} · ${agents ? u.agentsN(agents) : r.keys.some((k) => k.links) ? u.readsLinks : u.unused}`}</span>;
  if (r.system?.taken) return <span className="text-muted-foreground">{u.taken}</span>;
  return <span className="text-muted-foreground">{r.system?.keyless ? u.noKeyNeeded : u.needsKey}</span>;
}

// Tile stands for the system until it has a picture: its letter in a tone that stays with its name.
const TONES = ["bg-tone-sky", "bg-tone-violet", "bg-tone-teal", "bg-tone-amber", "bg-tone-rose", "bg-tone-orchid"];
const Tile = ({ name, title }: { name: string; title: string }) => (
  <span aria-hidden className={cn("grid size-9 shrink-0 place-items-center rounded-lg text-item font-semibold text-background", TONES[[...name].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 9973, 7) % TONES.length])}>
    {title.slice(0, 1).toUpperCase()}
  </span>
);

// SystemPage is one system: the keys of the person with their agents, and what agents can do there.
function SystemPage({ row, all, alone, onChange }: { row: Row; all: Key[]; alone: boolean; onChange: () => Promise<void> }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const { toast } = useToastStack();
  const { system, keys, link } = row;
  const [adding, setAdding] = useState(false);
  const [replacing, setReplacing] = useState<Key>();
  const [renaming, setRenaming] = useState<Key>();
  const [deleting, setDeleting] = useState<Key>();
  const [checking, setChecking] = useState<string>();
  const [asked, setAsked] = useState<{ of: Of; item: SystemItem }>();
  // a key or a word given here changes who uses each tool, and the first key shows tools nobody saw
  const [version, setVersion] = useState(0);
  const refresh = useCallback(() => {
    setVersion((n) => n + 1);
    return onChange();
  }, [onChange]);
  // a session of a token has no keys and no agents of its own
  const { person, admin, me } = useDraft();
  const own = system?.source === "organization" ? system : undefined;
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  // the application people sign in by, when the service wants one: administrators see whether it works
  const [app, setApp] = useState<SignInAppNow>();
  const [entering, setEntering] = useState(false);
  const appWord = useAppWord();
  const ownName = own && admin && own.sign_in ? own.name : undefined;
  useEffect(() => {
    if (!ownName) return;
    let live = true;
    addedSystem(ownName).then(
      (r) => live && setApp(r.app),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [ownName, version]);
  const actions = useMemo(() => systemActionsOf(asked?.of ?? { agent: "" }, refresh), [asked?.of, refresh]);
  // a stopped system takes no key and answers no check
  const takes = !!person && !!system && !system.stopped && !system.taken && !system.keyless;
  const check = async (k: Key) => {
    setChecking(k.id);
    try {
      const r = await checkKey(k.id);
      toast(works(r) ? (r.unproved ? { type: "info", title: t.mcp.checkedUnproved } : { type: "success", title: u.checkedOk }) : { type: "error", title: keyWord(r, u) });
    } catch (e) {
      toast({ type: "error", title: say(e) });
    } finally {
      setChecking(undefined);
      refresh();
    }
  };
  const confirm = async (k: Key, a: KeyAgent) => {
    const of: Of = a.agent ? { agent: a.agent } : { agent: "draft", object: a.object };
    try {
      setAsked({ of, item: await agentSystem(of, k.system) });
    } catch (e) {
      toast({ type: "error", title: say(e) });
    }
  };
  const note = !system ? u.gone : system.stopped ? u.stopped(system.stopped_reason ?? "") : system.taken ? u.taken : undefined;
  return (
    <>
      <button type="button" onClick={() => setParams({ system: null }, true)} className="-ml-1 mb-4 flex items-center gap-1 rounded-md text-ui text-muted-foreground hover:text-foreground">
        <ChevronLeft size={15} aria-hidden /> {u.back}
      </button>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
        <Tile name={row.name} title={row.title} />
        <div className="min-w-0 flex-1 basis-60">
          <h1 tabIndex={-1} className="text-title font-semibold tracking-tight outline-none">{row.title}</h1>
          <p className="text-ui text-muted-foreground">{[system?.category && (u.categories[system.category] ?? system.category), system?.about].filter(Boolean).join(" · ")}</p>
          {own && (
            <p className="mt-0.5 text-small text-muted-foreground [overflow-wrap:anywhere]">
              {t.mcp.server}: {own.server}
              {own.added_by && own.added_by !== me && ` · ${t.mcp.addedBy(own.added_by)}`}
            </p>
          )}
        </div>
        {own && admin && (
          <DropdownMenu
            label={t.mcp.actions}
            trigger={
              <Button size="sm" variant="ghost" aria-label={t.mcp.actions}>
                <Ellipsis size={16} aria-hidden />
              </Button>
            }
            items={[
              ...(person ? [{ label: t.mcp.edit, icon: <Pencil size={14} />, onSelect: () => setEditing(true) }] : []),
              ...(person && app ? [{ label: t.signInApp.title, icon: <KeyRound size={14} />, onSelect: () => setEntering(true) }] : []),
              { label: t.mcp.remove, icon: <Trash2 size={14} />, destructive: true, separatorBefore: !!person, onSelect: () => setRemoving(true) },
            ]}
          />
        )}
      </div>
      {note && <p className="mt-4 text-ui text-warning [overflow-wrap:anywhere]">{note}</p>}
      {appWord(app) && (
        <div className="mt-4 flex flex-wrap items-center gap-x-4 gap-y-3 rounded-xl border bg-card px-4 py-3 shadow-panel">
          <p className="min-w-0 flex-1 basis-72 text-ui text-warning">{appWord(app)}</p>
          {person && (
            <Button size="sm" onClick={() => setEntering(true)}>
              {t.signInApp.mend}
            </Button>
          )}
        </div>
      )}

      {system?.keyless && (
        <section className="mt-6">
          <h2 className="text-body font-semibold">{u.noKeyNeeded}</h2>
          <p className="mt-0.5 max-w-3xl text-ui text-muted-foreground">
            {t.systems.sharedAccount} {u.noKeyHow}
          </p>
        </section>
      )}

      {/* a key of before stays seen until it is deleted */}
      {person && (!system?.keyless || keys.length > 0) && <section className="mt-6">
        <div className="flex min-h-9 items-center gap-3">
          <h2 className="flex-1 text-body font-semibold">{u.myKeys}</h2>
          {takes && (
            <Button size="sm" variant={keys.length ? "secondary" : "primary"} onClick={() => setAdding(true)}>
              <Plus size={14} aria-hidden /> {u.add}
            </Button>
          )}
        </div>
        <ul className="mt-2 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
          {keys.map((k) => (
            <KeyRow
              key={k.id}
              k={k}
              busy={checking === k.id}
              onReplace={takes ? () => setReplacing(k) : undefined}
              onCheck={system && !system.stopped && k.state !== "revoked" && !k.address_gone ? () => void check(k) : undefined}
              onRename={system ? () => setRenaming(k) : undefined}
              onDelete={() => setDeleting(k)}
              onConfirm={(a) => void confirm(k, a)}
            />
          ))}
          {!keys.length && <li className="px-4 py-4 text-ui text-muted-foreground">{u.noKey}</li>}
        </ul>
      </section>}

      {link && (
        <section className="mt-8">
          <h2 className="text-body font-semibold">{t.links.title}</h2>
          <p className="mt-0.5 text-ui text-muted-foreground">{t.links.intro}</p>
          <ul className="mt-3 divide-y rounded-xl border bg-card shadow-panel">
            {link.reads.map((r) => (
              <LinkRow key={r.address} item={link} r={r} keys={keys.filter((k) => k.address === r.address && k.state !== "revoked")} many={link.reads.length > 1} onChange={refresh} />
            ))}
          </ul>
        </section>
      )}

      {own && !own.keyless && admin && person && !alone && <WhoseKeys system={own} onChange={refresh} />}

      {system && <Tools system={system} version={version} alone={alone} />}

      <AddKeyDialog system={adding ? row.name : undefined} form={system} keys={all} onClose={() => setAdding(false)} onDone={() => (setAdding(false), refresh())} />
      <ReplaceKeyDialog k={replacing} form={system} onClose={() => setReplacing(undefined)} onDone={() => (setReplacing(undefined), refresh())} />
      <RenameKeyDialog k={renaming} onClose={() => setRenaming(undefined)} onDone={() => (setRenaming(undefined), refresh())} />
      <DeleteKeyDialog k={deleting} keys={all} onClose={() => setDeleting(undefined)} onDone={() => (setDeleting(undefined), refresh())} />
      <EditMcpDialog system={editing ? own : undefined} onClose={() => setEditing(false)} onDone={() => (setEditing(false), void refresh())} />
      <AppDialog
        system={entering ? own : undefined}
        onClose={() => setEntering(false)}
        onDone={() => {
          setEntering(false);
          toast({ type: "success", title: t.signInApp.done(row.title) });
          void refresh();
        }}
      />
      <RemoveMcpDialog
        system={removing ? own : undefined}
        onClose={() => setRemoving(false)}
        onDone={() => {
          toast({ type: "success", title: t.mcp.removed(row.title) });
          setParams({ system: null }, true);
          void onChange();
        }}
      />
      <SystemDialog item={asked?.item} actions={actions} onClose={() => setAsked(undefined)} />
    </>
  );
}

// LinkRow is what reads the links to one address: a word with one key, a choice with several.
function LinkRow({ item, r, keys, many, onChange }: { item: LinkItem; r: LinkReads; keys: Key[]; many: boolean; onChange: () => Promise<void> }) {
  const t = useT();
  const u = t.links;
  const say = useSay();
  const { toast } = useToastStack();
  const [asked, setAsked] = useState(false);
  // what is chosen stands at once, until the core has answered
  const [chosen, setChosen] = useState<string>();
  const choose = async (id: string) => {
    setChosen(id);
    try {
      await putMySystem(item.name, id);
    } catch (e) {
      toast({ type: "error", title: say(e) });
    }
    await onChange();
    setChosen(undefined);
  };
  const bad = r.state === "refused" || r.state === "choose";
  return (
    <li className="flex min-h-14 flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 text-ui">
      <span className="min-w-0 flex-1 basis-52 [overflow-wrap:anywhere]">
        {many && <span className="block text-item font-medium">{r.address.replace(/^https?:\/\//, "")}</span>}
        <span className={cn(bad ? "text-warning" : "text-muted-foreground")}>{item.stopped !== undefined ? u.stopped(item.stopped) : r.state === "ok" ? (keys.length > 1 ? u.readsOne : u.readsWith(r.key!.name)) : u.needs[r.state]}</span>
      </span>
      {item.stopped === undefined && keys.length > 1 && (
        <div className="w-full sm:w-64">
          <Select disabled={!!chosen} label={u.key} placeholder={u.chooseKey} value={chosen ?? r.key?.id ?? ""} onValueChange={(v) => void choose(v)} options={keys.map((k) => ({ value: k.id, label: k.name, disabled: !works(k) }))} />
        </div>
      )}
      {item.stopped === undefined && !keys.length && (
        <Button size="sm" variant="secondary" onClick={() => setAsked(true)}>
          {t.systems.reconnect}
        </Button>
      )}
      <LinkKeyDialog item={asked ? item : undefined} address={r.address} onClose={() => setAsked(false)} onDone={() => (setAsked(false), void onChange())} />
    </li>
  );
}

function AgentLink({ a }: { a: { agent?: string; object?: string; title?: string } }) {
  const u = useT().keys;
  return (
    <button
      type="button"
      onClick={() => (a.agent ? openAgent(a.agent, "settings") : a.object && openDraft(a.object))}
      className="min-w-0 max-w-full truncate rounded-full border bg-card px-2.5 py-0.5 text-small text-muted-foreground transition-colors hover:border-border-strong hover:text-foreground"
    >
      {agentTitle(a as KeyAgent, u.draft)}
    </button>
  );
}

// KeyRow is a key: its name, whose account it is and the agents with it. What is broken has its way out in sight, the
// rest is in the menu; what each agent may do opens under the row.
function KeyRow(props: { k: Key; busy: boolean; onReplace?: () => void; onCheck?: () => void; onRename?: () => void; onDelete: () => void; onConfirm: (a: KeyAgent) => void }) {
  const { k } = props;
  const t = useT();
  const u = t.keys;
  const ok = works(k);
  const held = k.agents.filter((a) => a.held_reason);
  // what waits for the person is open until they close it
  const [asked, setOpen] = useState<boolean>();
  const open = asked ?? held.length > 0;
  const facts = [k.acts_as, k.address?.replace(/^https?:\/\//, ""), k.checked_at && u.checked(formatDateTime(k.checked_at)), endsWord(k, t.signIn)].filter(Boolean).join(" · ");
  return (
    <li>
      <div className="flex items-center gap-2 py-2.5 pl-4 pr-3 sm:pl-4">
        <div className="min-w-0 flex-1 sm:flex sm:items-center sm:gap-4">
          <div className="min-w-0 sm:w-56 sm:shrink-0">
            <p className="truncate text-item font-medium">{k.name}</p>
            <p className={cn("text-small", ok ? (held.length ? "text-warning" : "text-muted-foreground") : "text-destructive")}>{ok && held.length ? u.waits : keyWord(k, u)}{k.revoked_at && ` · ${formatDateTime(k.revoked_at)}`}</p>
          </div>
          <div className="mt-1.5 flex min-w-0 flex-1 flex-wrap items-center gap-1.5 sm:mt-0">
            {k.agents.map((a) => (
              <AgentLink key={a.agent ?? a.object} a={a} />
            ))}
            {k.links && <span className="text-small text-muted-foreground">{u.readsLinks}</span>}
            {!k.agents.length && !k.links && <span className="text-small text-faint">{u.unused}</span>}
          </div>
        </div>
        {!ok && props.onReplace && (
          <Button size="sm" onClick={props.onReplace}>
            {u.replace}
          </Button>
        )}
        <DropdownMenu
          label={u.more(k.name)}
          trigger={
            <Button id={`key-menu-${k.id}`} size="sm" variant="ghost" aria-label={u.more(k.name)} disabled={props.busy}>
              <Ellipsis size={16} aria-hidden />
            </Button>
          }
          items={[
            ...(props.onCheck ? [{ label: u.check, icon: <RefreshCw size={14} />, onSelect: props.onCheck }] : []),
            ...(props.onReplace ? [{ label: u.replace, icon: <RotateCw size={14} />, onSelect: props.onReplace }] : []),
            ...(props.onRename ? [{ label: u.rename, icon: <Pencil size={14} />, onSelect: props.onRename }] : []),
            { label: u.delete, icon: <Trash2 size={14} />, destructive: true, separatorBefore: true, onSelect: props.onDelete },
          ]}
        />
        <button type="button" aria-expanded={open} aria-label={k.name} onClick={() => setOpen(!open)} className="shrink-0 rounded-md p-1.5 text-faint hover:text-foreground">
          <ChevronDown size={15} aria-hidden className={cn("transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
      </div>
      <Collapse open={open}>
        <div className="space-y-2 pb-3 pl-4 pr-4 text-ui sm:pl-4">
          <p className="text-small text-muted-foreground [overflow-wrap:anywhere]">{facts}</p>
          {k.agents.length > 0 && (
            <ul className="space-y-1.5">
              {k.agents.map((a) => (
                <li key={a.agent ?? a.object} className="flex flex-wrap items-center gap-x-3 gap-y-1">
                  <span className="min-w-0 [overflow-wrap:anywhere]">
                    {agentTitle(a, u.draft)} <span className="text-muted-foreground">· {a.held_reason ? u.waits : u.rights(a.reads, a.asks, a.auto)}</span>
                  </span>
                  {ok && a.held_reason && (
                    <Button size="sm" variant="secondary" onClick={() => props.onConfirm(a)}>
                      {u.confirm}
                    </Button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      </Collapse>
    </li>
  );
}
