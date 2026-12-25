import { useCallback, useEffect, useMemo, useState } from "react";
import { ChevronDown, Ellipsis, Pencil, Plus, RefreshCw, RotateCw, Trash2 } from "lucide-react";
import { Button } from "./arc/button/button";
import { Dialog, DialogClose, DialogContent } from "./arc/dialog/dialog";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import EmptyState from "./arc/empty-state/empty-state";
import { useToastStack } from "./arc/toast-stack/toast-stack";
import { AddKeyDialog, agentTitle, DeleteKeyDialog, Failed, keyWord, RenameKeyDialog, ReplaceKeyDialog, useSay } from "./agents/keys";
import { SystemDialog, systemActionsOf } from "./agents/Systems";
import { Collapse } from "./blocks/Collapse";
import { Boat } from "./Mascot";
import MyKeys from "./MyKeys";
import { Sections } from "./Sections";
import { formatDateTime, useT } from "@/i18n";
import { agentSystem, catalogSystems, type CatalogSystem, type Of, type SystemItem } from "@/lib/api";
import { checkKey, loadKeys, needsLook, orgKeys, revokeOrgKey, useKeys, works, type Key, type KeyAgent, type OrgKey } from "@/lib/keys";
import { openAgent, openDraft } from "@/lib/nav";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";

// The systems agents work in and the keys of the person for them (037), and for an administrator whose keys the
// organization works with.
export default function IntegrationsScreen() {
  const t = useT();
  const admin = useDraft().admin;
  return (
    <Sections
      width="max-w-4xl"
      parts={[{ key: "mine", label: t.keys.mine, screen: () => <Mine /> }, ...(admin ? [{ key: "org", label: t.keys.org, screen: () => <OfOrganization /> }] : [])]}
    />
  );
}

// what was shown last: a return draws it at once, the core replaces it quietly
let shownSystems: CatalogSystem[] | undefined;
const readSystems = () => catalogSystems().then((r) => (shownSystems = r.items));

type Row = { name: string; title: string; system?: CatalogSystem; keys: Key[] };

function Mine() {
  const t = useT();
  const u = t.keys;
  const keys = useKeys();
  const say = useSay();
  const { toast } = useToastStack();
  const [systems, setSystems] = useState(shownSystems);
  const [failed, setFailed] = useState(false);
  const [adding, setAdding] = useState<string>();
  const [replacing, setReplacing] = useState<Key>();
  const [renaming, setRenaming] = useState<Key>();
  const [deleting, setDeleting] = useState<Key>();
  const [checking, setChecking] = useState<string>();
  const [asked, setAsked] = useState<{ of: Of; item: SystemItem }>();

  const load = useCallback(async () => {
    setFailed(false);
    try {
      const [s] = await Promise.all([readSystems(), loadKeys()]);
      setSystems(s);
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => void load(), [load]);
  const refresh = useCallback(() => void loadKeys().catch(() => undefined), []);
  const actions = useMemo(() => systemActionsOf(asked?.of ?? { agent: "" }, refresh), [asked?.of, refresh]);

  if (!systems || !keys) return <Whole failed={failed} onRetry={load} />;

  // a system with a key that needs its person comes first, then those with keys; a key of a system that is gone stays seen
  const rows: Row[] = systems.map((s) => ({ name: s.name, title: s.title, system: s, keys: keys.items.filter((k) => k.system === s.name) }));
  for (const k of keys.items) {
    if (systems.some((s) => s.name === k.system)) continue;
    const row = rows.find((r) => r.name === k.system);
    if (row) row.keys.push(k);
    else rows.push({ name: k.system, title: k.title, keys: [k] });
  }
  const rank = (r: Row) => (r.keys.some((k) => !works(k)) ? 0 : r.keys.some(needsLook) ? 1 : r.keys.length ? 2 : 3);
  rows.sort((a, b) => rank(a) - rank(b));
  const formOf = (name?: string) => systems.find((s) => s.name === name);

  const check = async (k: Key) => {
    setChecking(k.id);
    try {
      const r = await checkKey(k.id);
      toast(works(r) ? { type: "success", title: u.checkedOk } : { type: "error", title: keyWord(r, u) });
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
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-4xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{u.title}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{u.intro}</p>
        {rows.length === 0 && keys.own.length === 0 ? (
          <div className="mt-5 rounded-xl border bg-card py-10 shadow-panel">
            <EmptyState title={u.noSystems} description={u.noSystemsText} />
          </div>
        ) : (
          <ul className="mt-5 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
            {rows.map((r) => (
              <li key={r.name}>
                <div className="flex min-h-[62px] items-center gap-3 px-4 py-2.5">
                  <Tile text={r.title} />
                  <div className="min-w-0 flex-1">
                    <h2 className="truncate text-item font-medium">{r.title}</h2>
                    {r.system?.stopped ? (
                      <p className="text-small text-warning [overflow-wrap:anywhere]">{u.stopped(r.system.stopped_reason ?? "")}</p>
                    ) : r.system?.taken ? (
                      <p className="text-small text-muted-foreground">{u.taken}</p>
                    ) : (
                      !r.keys.length && <p className="text-small text-muted-foreground">{u.noKey}</p>
                    )}
                  </div>
                  {r.system && !r.system.stopped && !r.system.taken && (
                    <Button size="sm" variant="secondary" aria-label={`${u.add}: ${r.title}`} onClick={() => setAdding(r.name)}>
                      <Plus size={14} aria-hidden /> {u.add}
                    </Button>
                  )}
                </div>
                {r.keys.length > 0 && (
                  <ul className="divide-y border-t bg-surface/40">
                    {r.keys.map((k) => (
                      <KeyRow
                        key={k.id}
                        k={k}
                        busy={checking === k.id}
                        // a stopped system takes no key and answers no check
                        onReplace={r.system && !r.system.stopped && !r.system.taken ? () => setReplacing(k) : undefined}
                        onCheck={r.system && !r.system.stopped && k.state !== "revoked" && !k.address_gone ? () => void check(k) : undefined}
                        onRename={() => setRenaming(k)}
                        onDelete={() => setDeleting(k)}
                        onConfirm={(a) => void confirm(k, a)}
                      />
                    ))}
                  </ul>
                )}
              </li>
            ))}
          </ul>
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
        <div className="mt-8">
          <MyKeys />
        </div>
      </div>
      <AddKeyDialog system={adding} form={formOf(adding)} keys={keys.items} onClose={() => setAdding(undefined)} onDone={() => (setAdding(undefined), refresh())} />
      <ReplaceKeyDialog k={replacing} form={formOf(replacing?.system)} onClose={() => setReplacing(undefined)} onDone={() => (setReplacing(undefined), refresh())} />
      <RenameKeyDialog k={renaming} onClose={() => setRenaming(undefined)} onDone={() => (setRenaming(undefined), refresh())} />
      <DeleteKeyDialog k={deleting} keys={keys.items} onClose={() => setDeleting(undefined)} onDone={() => (setDeleting(undefined), refresh())} />
      <SystemDialog item={asked?.item} actions={actions} onClose={() => setAsked(undefined)} />
    </main>
  );
}

const Tile = ({ text }: { text: string }) => (
  <span aria-hidden className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface text-ui font-semibold text-muted-foreground">
    {text.slice(0, 1).toUpperCase()}
  </span>
);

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
function KeyRow(props: { k: Key; busy: boolean; onReplace?: () => void; onCheck?: () => void; onRename: () => void; onDelete: () => void; onConfirm: (a: KeyAgent) => void }) {
  const { k } = props;
  const u = useT().keys;
  const ok = works(k);
  const held = k.agents.filter((a) => a.held_reason);
  // what waits for the person is open until they close it
  const [asked, setOpen] = useState<boolean>();
  const open = asked ?? held.length > 0;
  const facts = [k.acts_as, k.address?.replace(/^https?:\/\//, ""), k.checked_at && u.checked(formatDateTime(k.checked_at))].filter(Boolean).join(" · ");
  return (
    <li>
      <div className="flex items-center gap-2 py-2.5 pl-4 pr-3 sm:pl-[60px]">
        <div className="min-w-0 flex-1 sm:flex sm:items-center sm:gap-4">
          <div className="min-w-0 sm:w-56 sm:shrink-0">
            <p className="truncate text-item font-medium">{k.name}</p>
            <p className={cn("text-small", ok ? (held.length ? "text-warning" : "text-muted-foreground") : "text-destructive")}>{ok && held.length ? u.waits : keyWord(k, u)}</p>
          </div>
          <div className="mt-1.5 flex min-w-0 flex-1 flex-wrap items-center gap-1.5 sm:mt-0">
            {k.agents.map((a) => (
              <AgentLink key={a.agent ?? a.object} a={a} />
            ))}
            {!k.agents.length && <span className="text-small text-faint">{u.unused}</span>}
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
            <Button size="sm" variant="ghost" aria-label={u.more(k.name)} disabled={props.busy}>
              <Ellipsis size={16} aria-hidden />
            </Button>
          }
          items={[
            ...(props.onCheck ? [{ label: u.check, icon: <RefreshCw size={14} />, onSelect: props.onCheck }] : []),
            ...(props.onReplace ? [{ label: u.replace, icon: <RotateCw size={14} />, onSelect: props.onReplace }] : []),
            { label: u.rename, icon: <Pencil size={14} />, onSelect: props.onRename },
            { label: u.delete, icon: <Trash2 size={14} />, destructive: true, separatorBefore: true, onSelect: props.onDelete },
          ]}
        />
        <button type="button" aria-expanded={open} aria-label={k.name} onClick={() => setOpen(!open)} className="shrink-0 rounded-md p-1.5 text-faint hover:text-foreground">
          <ChevronDown size={15} aria-hidden className={cn("transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
      </div>
      <Collapse open={open}>
        <div className="space-y-2 pb-3 pl-4 pr-4 text-ui sm:pl-[60px]">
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

function Whole({ failed, onRetry }: { failed: boolean; onRetry: () => void }) {
  const u = useT().keys;
  return (
    <main className="grid flex-1 place-items-center p-4 text-center">
      {failed ? (
        <div className="flex flex-col items-center gap-3 text-body text-faint">
          {u.failed}
          <Button variant="secondary" size="sm" onClick={onRetry}>
            {u.retry}
          </Button>
        </div>
      ) : (
        <Boat size={48} bob />
      )}
    </main>
  );
}

let shownOrg: OrgKey[] | undefined;
const columns = { gridTemplateColumns: "minmax(0,1fr) minmax(0,1.1fr) minmax(0,1.4fr) auto" };

// OfOrganization is for the administrators: whose keys agents work with here, and the way to take one back.
function OfOrganization() {
  const u = useT().keys;
  const [rows, setRows] = useState(shownOrg);
  const [failed, setFailed] = useState(false);
  const [revoking, setRevoking] = useState<OrgKey>();
  const load = useCallback(async () => {
    setFailed(false);
    try {
      setRows((shownOrg = await orgKeys()));
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => void load(), [load]);
  if (!rows) return <Whole failed={failed} onRetry={load} />;
  const state = (k: OrgKey) => <span className={cn("text-small", k.state === "ok" ? "text-muted-foreground" : "text-destructive")}>{u.state[k.state]}</span>;
  const agents = (k: OrgKey) => {
    const drafts = k.agents.filter((a) => !a.agent).length;
    return [...k.agents.flatMap((a) => (a.agent ? [a.agent] : [])), ...(drafts ? [u.drafts(drafts)] : [])].join(", ") || u.unused;
  };
  const revoke = (k: OrgKey) =>
    k.state !== "revoked" && (
      <Button size="sm" variant="ghost" onClick={() => setRevoking(k)}>
        {u.revoke}
      </Button>
    );
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-4xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{u.org}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{u.orgIntro}</p>
        {rows.length === 0 ? (
          <div className="mt-5 rounded-xl border bg-card py-10 shadow-panel">
            <EmptyState title={u.orgEmpty} description={u.orgEmptyText} />
          </div>
        ) : (
          <ul className="mt-5 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
            {rows.map((k) => (
              <li key={k.id} className="gap-x-4 gap-y-1 px-4 py-3 text-ui max-md:space-y-1 md:grid md:min-h-[62px] md:items-center" style={columns}>
                <div className="min-w-0">
                  <p className="truncate text-item font-medium">{k.owner}</p>
                  {state(k)}
                </div>
                <div className="min-w-0">
                  <p className="truncate">{k.title}</p>
                  <p className="truncate text-small text-muted-foreground">{[k.acts_as, u.since(formatDateTime(k.set_at))].filter(Boolean).join(" · ")}</p>
                </div>
                <p className="min-w-0 text-muted-foreground [overflow-wrap:anywhere]">{agents(k)}</p>
                <div className="flex min-w-[92px] max-md:-ml-3 md:justify-end">{revoke(k)}</div>
              </li>
            ))}
          </ul>
        )}
      </div>
      <RevokeDialog k={revoking} agents={revoking ? agents(revoking) : ""} onClose={() => setRevoking(undefined)} onDone={() => (setRevoking(undefined), void load(), void loadKeys().catch(() => undefined))} />
    </main>
  );
}

function RevokeDialog({ k, agents, onClose, onDone }: { k?: OrgKey; agents: string; onClose: () => void; onDone: () => void }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  return (
    <Dialog open={!!k} onOpenChange={(o) => !o && (setError(undefined), onClose())}>
      <DialogContent title={k ? u.revokeTitle(k.owner, k.title) : ""} description={u.revokeText}>
        {k && (
          <div className="space-y-4">
            {k.agents.length > 0 && <p className="text-ui [overflow-wrap:anywhere]">{u.stops(agents)}</p>}
            <Failed text={error} />
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {t.systems.cancel}
                </Button>
              </DialogClose>
              <Button
                variant="danger"
                disabled={busy}
                onClick={async () => {
                  setBusy(true);
                  setError(undefined);
                  try {
                    await revokeOrgKey(k.id);
                    onDone();
                  } catch (e) {
                    setError(say(e));
                  } finally {
                    setBusy(false);
                  }
                }}
              >
                {u.revoke}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}
