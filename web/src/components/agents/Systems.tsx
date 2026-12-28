import { useEffect, useRef, useState } from "react";
import { BookOpenText, CircleAlert, CircleCheck, CircleDashed, KeyRound, Lock, PencilLine, Plug } from "lucide-react";
import { Badge, type BadgeTone } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Switch } from "../arc/switch/switch";
import { formatDateTime, useT } from "@/i18n";
import { agentSystem, agentSystems, agreeSystem, checkSystem, deleteSystem, putSystem, startFix, trySystem, type KeyGiven, type Of, type SystemCall, type SystemChoice, type SystemFix, type SystemFunction, type SystemItem, type SystemTried } from "@/lib/api";
import { keysOf, loadKeys, useKeys, type Key } from "@/lib/keys";
import { switchFunctions } from "@/lib/switches";
import { cn } from "@/lib/utils";
import { AccountQuestion, DeleteKeyDialog, endsWord, Failed, KeyChoice, KeyFields, NEW, nextName, ReplaceForm, SignInWord, sure, useAccount, useKeyFields, useSay } from "./keys";

// What the section does with the core: each answers with the connection as it is after; a refusal comes back
// by its code.
export type SystemActions = {
  // object is the draft the connections are of
  object?: string;
  enter: (name: string, given: KeyGiven) => Promise<SystemItem>;
  // turnOn switches functions on for every agent of the person; what this one may do is agreed to apart
  turnOn?: (name: string, fns: SystemFunction[]) => Promise<unknown>;
  // look reads the connection anew: its key was changed beside it
  look?: (name: string) => Promise<SystemItem>;
  agree: (it: SystemItem, choices: Record<string, SystemChoice>) => Promise<SystemItem>;
  recheck: (name: string) => Promise<SystemItem>;
  disconnect: (name: string) => Promise<void>;
  // tryOut reads a system the draft describes itself, at once after the word of its owner; fix starts what mends the
  // description
  tryOut?: (name: string) => Promise<SystemTried>;
  fix?: (f: SystemFix) => Promise<unknown>;
};

export function systemActionsOf(of: Of, after: () => void): SystemActions {
  const again = <T,>(p: Promise<T>) => p.finally(after);
  return {
    object: of.object,
    // the list of the keys knows the agents of each
    enter: (name, given) => again(putSystem(of, name, given).finally(() => void loadKeys().catch(() => undefined))),
    turnOn: (name, fns) => switchFunctions("own", name, fns, true),
    look: (name) => again(agentSystem(of, name)),
    agree: (it, choices) =>
      again(agreeSystem(of, it.name, { digest: it.digest ?? "", functions: Object.fromEntries(it.functions.filter((f) => f.state !== "forbidden").map((f) => [f.name, choices[f.name] ?? {}])) })),
    recheck: (name) => again(checkSystem(of, name)),
    disconnect: (name) => again(deleteSystem(of, name)),
    ...(of.object && { tryOut: (name: string) => trySystem(of, name), fix: (f: SystemFix) => again(startFix(of.object!, f)) }),
  };
}

export const systemsOf = (of: Of) => agentSystems(of).then((r) => r.items);

export type SystemState = "ok" | "stopped" | "no_access" | "revoked" | "refused" | "needs_consent" | "changed";

// stateOf is one word for the whole connection: a key alone is not enough, the functions are agreed to as well.
export function stateOf(it: SystemItem): SystemState {
  if (it.stopped !== undefined) return "stopped";
  if (it.state !== "ok") return it.state;
  if (it.functions.some((f) => f.state === "changed")) return "changed";
  // agreed to before, and not in the draft: the word of the owner writes it there
  return it.functions.some((f) => f.state === "needs_consent") || it.placement?.files.length ? "needs_consent" : "ok";
}

const tone: Record<SystemState, BadgeTone> = { ok: "success", stopped: "danger", no_access: "neutral", revoked: "neutral", refused: "danger", needs_consent: "warning", changed: "warning" };
// wordOf is the state in words: without a key it is not the key that does not work
export const wordOf = (it: SystemItem, u: ReturnType<typeof useT>["systems"]) => (it.keyless && stateOf(it) === "refused" ? u.asksKeyNow : u.state[stateOf(it)]);
// connectWord is the button that opens the dialog
export const connectWord = (it: SystemItem, u: ReturnType<typeof useT>["systems"]) => {
  const s = stateOf(it);
  return !unconnected(s) ? u.review : s === "no_access" || it.keyless ? u.connect : u.reconnect;
};
const unconnected = (s: SystemState) => s === "no_access" || s === "revoked" || s === "refused";

// Systems are the systems of the installation an agent works in with the key of its owner (027): what it reads
// and what it changes there, and the way to connect, agree or take it back. bare – no title of the section;
// inside – a row of another list opened: its name, state and the way to connect stand there.
export function Systems({ items, actions, bare, when }: { items: SystemItem[]; actions?: SystemActions; bare?: boolean | "inside"; when?: Record<string, string> }) {
  const t = useT();
  const u = t.systems;
  const [open, setOpen] = useState<string>();
  // the open dialog gives the agent another key instead of asking about what it may do
  const [another, setAnother] = useState(false);
  const show = (name: string, pick = false) => {
    setAnother(pick);
    setOpen(name);
  };
  // a key the last agent has let go: it is still kept, and may hold the system for its owner
  const [idle, setIdle] = useState<Key>();
  const [deleting, setDeleting] = useState(false);
  const [busy, setBusy] = useState<string>();
  const [note, setNote] = useState<Record<string, { text: string; good?: boolean }>>({});
  const say = useSay();
  if (!items.length && !idle) return null;
  const disconnect = async (it: SystemItem) => {
    await actions?.disconnect(it.name);
    if (!it.key) return;
    const k = (await keysOf(it.name).catch(() => [])).find((x) => x.id === it.key?.id);
    if (k && !k.agents.some((a) => a.state !== "revoked")) setIdle(k);
    void loadKeys().catch(() => undefined);
  };
  const act = ({ name, keyless }: SystemItem, f: () => Promise<SystemItem | void>, good?: string) => async () => {
    setBusy(name);
    try {
      const r = await f();
      setNote((n) => ({ ...n, [name]: r && r.state === "refused" ? { text: keyless ? u.error.key_needed : u.error.not_accepted } : { text: good ?? "", good: true } }));
    } catch (e) {
      setNote((n) => ({ ...n, [name]: { text: say(e) } }));
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <section className="space-y-3">
      {!bare && (
        <div>
          <h3 className="text-body font-semibold">{u.title}</h3>
          <p className="mt-0.5 text-ui text-muted-foreground">{u.intro}</p>
        </div>
      )}
      <ul className={cn("divide-y overflow-hidden", !bare && "rounded-xl border bg-card shadow-panel")}>
        {items.map((it) => {
          const state = stateOf(it);
          const said = note[it.name];
          return (
            <li key={it.name} className="space-y-2.5 px-4 py-3.5">
              {bare !== "inside" && <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
                <Plug size={16} className="shrink-0 text-muted-foreground" aria-hidden />
                <span className="text-item font-medium">{it.title}</span>
                {it.address && <span className="min-w-0 truncate text-ui text-muted-foreground">{it.address.replace(/^https?:\/\//, "")}</span>}
                <Badge tone={tone[state]} size="sm" className="sm:ml-auto">
                  {wordOf(it, u)}
                </Badge>
              </div>}
              {it.stopped !== undefined && <p className="text-ui">{u.stopped(it.stopped)}</p>}
              {it.held_reason && <p className="text-ui">{t.keys.held}</p>}
              {it.taken && unconnected(state) && <p className="text-ui">{u.error.one_owner}</p>}
              {it.owner_left && <p className="text-ui">{u.ownerLeft}</p>}
              {it.waits && <p className="text-ui text-muted-foreground">{u.waits}</p>}
              {it.unused && <p className="text-ui text-muted-foreground">{u.unused}</p>}
              {it.functions.length > 0 && <Functions items={it.functions} own={it.own} />}
              {!unconnected(state) && (
                <p className="text-small text-muted-foreground">
                  {it.keyless ? u.actsShared : it.acts_as ? u.actsAs(it.acts_as) : u.actsUnknown}
                  {it.key && <span> · {t.keys.named(it.key.name)}</span>}
                  {it.checked_at && <span> · {u.checked(formatDateTime(it.checked_at))}</span>}
                </p>
              )}
              {said?.text && <p className={cn("text-small", said.good ? "text-success" : "text-destructive")}>{said.text}</p>}
              {actions && (
                <div className="flex flex-wrap gap-2 pt-0.5">
                  {state === "ok" && it.functions.some((f) => (f.effect === "change" && f.state === "ok") || f.off === "owner" || f.off === "new") && (
                    <Button size="sm" variant="secondary" onClick={() => show(it.name)}>
                      {u.modes}
                    </Button>
                  )}
                  {bare !== "inside" && state !== "ok" && state !== "stopped" && !it.unused && !(it.taken && unconnected(state)) && (
                    <Button size="sm" onClick={() => show(it.name)}>
                      {it.keyless ? <Plug size={14} /> : <KeyRound size={14} />} {connectWord(it, u)}
                    </Button>
                  )}
                  {!unconnected(state) && state !== "stopped" && !it.unused && (
                    <Button size="sm" variant="secondary" disabled={busy === it.name} onClick={act(it, () => actions.recheck(it.name), it.keyless ? u.answers : it.unproved ? u.unproved : u.works)}>
                      {it.keyless ? u.recheckServer : u.recheck}
                    </Button>
                  )}
                  {it.key && !unconnected(state) && state !== "stopped" && !it.unused && (
                    <Button size="sm" variant="secondary" onClick={() => show(it.name, true)}>
                      {t.keys.another}
                    </Button>
                  )}
                  {state !== "no_access" && state !== "revoked" && (
                    <Button size="sm" variant="ghost" disabled={busy === it.name} onClick={act(it, () => disconnect(it))}>
                      {u.disconnect}
                    </Button>
                  )}
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {idle && (
        <div role="status" className={cn("flex flex-wrap items-center gap-x-3 gap-y-2 text-ui", bare && "border-t px-4 py-3")}>
          <span className="min-w-0 flex-1 basis-60 text-muted-foreground [overflow-wrap:anywhere]">{t.keys.leftIdle(idle.name)}</span>
          <Button size="sm" variant="ghost" onClick={() => setIdle(undefined)}>
            {t.keys.keep}
          </Button>
          <Button size="sm" variant="secondary" onClick={() => setDeleting(true)}>
            {t.keys.delete}
          </Button>
        </div>
      )}
      <DeleteKeyDialog
        k={deleting ? idle : undefined}
        keys={[]}
        onClose={() => setDeleting(false)}
        onDone={() => {
          setDeleting(false);
          setIdle(undefined);
          void loadKeys().catch(() => undefined);
        }}
      />
      {actions && <SystemDialog item={items.find((i) => i.name === open)} another={another} onClose={() => setOpen(undefined)} actions={actions} when={when} />}
    </section>
  );
}

// Functions are what the agent does in the system in two lists, by the words of the installation: reading is
// apart from changing, and what is closed says why. told: the place says already whose the words are. own: the package
// describes the system, so beside the words of whoever wrote it stands what the core sends and what the agent gets.
export function Functions({ items, told, own }: { items: SystemFunction[]; told?: boolean; own?: boolean }) {
  const u = useT().systems;
  const lists: [string, typeof BookOpenText, SystemFunction[]][] = [
    [u.reads, BookOpenText, items.filter((f) => f.effect === "read" && f.state !== "forbidden")],
    [u.changes, PencilLine, items.filter((f) => f.effect === "change" && f.state !== "forbidden")],
    [u.closed, Lock, items.filter((f) => f.state === "forbidden")],
  ];
  return (
    <dl className="space-y-1.5 text-ui">
      {lists.map(
        ([label, Icon, fns]) =>
          fns.length > 0 && (
            <div key={label} className="flex gap-2">
              <dt className="flex w-[84px] shrink-0 items-start gap-1.5 text-muted-foreground">
                <Icon size={14} className="mt-[3px] shrink-0" aria-hidden /> {label}
              </dt>
              <dd className="min-w-0 flex-1">
                <ul>
                  {fns.map((f) => (
                    <li key={f.name} className="[overflow-wrap:anywhere]">
                      <FunctionName f={f} />
                      {f.effect === "change" && f.state === "ok" && f.mode && (
                        <span className="text-muted-foreground"> · {f.mode === "auto" ? (f.recipient ? u.autoTo(f.recipient.title) : u.auto) : u.asks}</span>
                      )}
                      {f.state === "needs_consent" && <Mark text={u.isNew} />}
                      {f.state === "changed" && <Mark text={f.reason === "not_listed" ? u.isGone : u.isChanged} />}
                      {f.state === "forbidden" && f.reason && <span className="text-muted-foreground">: {u.why[f.reason] ?? f.reason}</span>}
                      {f.off && <span className="block text-small text-warning">{u.off[f.off]}</span>}
                      {f.words && <span className="block text-small text-muted-foreground">{told ? f.words : u.serverSays(f.words)}</span>}
                      {own && f.request && <code className="block font-mono text-small text-muted-foreground">{f.request}</code>}
                      {own && !!f.answer?.length && <span className="block text-small text-muted-foreground">{u.gets(f.answer.join(", "))}</span>}
                    </li>
                  ))}
                </ul>
              </dd>
            </div>
          ),
      )}
    </dl>
  );
}

// FunctionName is a function by the words of the installation; one only the server names comes by its name there.
export function FunctionName({ f }: { f: { name: string; title: string; listed?: boolean } }) {
  if (!f.listed) return <>{f.title}</>;
  return (
    <>
      {f.title !== f.name && `${f.title} `}
      <code className="font-mono text-small">{f.name}</code>
    </>
  );
}

const Mark = ({ text }: { text: string }) => <span className="ml-1.5 text-caption font-medium uppercase text-warning">{text}</span>;

// SystemDialog connects a system in two steps in one place: the key, checked at once, then the word of the owner
// to what the agent will do. The key goes to the core alone. when is what the agent proposes for its changes.
export function SystemDialog({
  item,
  onClose,
  onDone,
  actions,
  when,
  another,
  auto,
}: {
  item?: SystemItem;
  // the function the person has just said goes by itself: the window opens with that chosen
  auto?: string | string[];
  // the agent has a key and gets another one
  another?: boolean;
  onClose: () => void;
  onDone?: (it: SystemItem) => void;
  actions: SystemActions;
  when?: Record<string, string>;
}) {
  const t = useT();
  const u = t.systems;
  const say = useSay();
  const k = t.keys;
  const account = useAccount();
  // the keys of the person for this system; undefined – not known yet, the dialog waits for them to open whole
  const [keys, setKeys] = useState<Key[]>();
  const [unread, setUnread] = useState(false);
  const [again, setAgain] = useState(0);
  // each opening has its number: an answer to one that was closed does nothing in the next
  const opening = useRef(0);
  const [picked, setPicked] = useState<string>();
  const [name, setName] = useState<string>();
  const [replacing, setReplacing] = useState<Key>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  // the answer of the core after a step: the list behind the dialog may lag
  const [now, setNow] = useState<SystemItem>();
  // the system a draft describes is tried once the owner agreed: "going", then what came of it
  const [tried, setTried] = useState<SystemTried | "going">();
  const it = now && now.name === item?.name ? now : item;
  // how each change goes: what is chosen here, else what was agreed; a new one is asked about
  const [chosen, setChosen] = useState<Record<string, SystemChoice>>({});
  const fields = useKeyFields(it, it?.address, account.clear);
  // what is off for all the agents of the person, and they may turn on here
  const offs = (it?.functions ?? []).filter((f) => f.off === "owner" || f.off === "new");
  const [turned, setTurned] = useState<string[]>([]);
  const changes = (it?.functions ?? []).filter((f) => f.effect === "change" && f.state !== "forbidden");
  const choiceOf = (f: SystemFunction): SystemChoice => ({ mode: chosen[f.name]?.mode ?? (f.auto_allowed ? ((Array.isArray(auto) ? auto.includes(f.name) : f.name === auto) ? "auto" : f.mode) : undefined) ?? "approval", recipient: chosen[f.name]?.recipient ?? f.recipient?.value });
  const whenOf = (f: SystemFunction) => chosen[f.name]?.when ?? when?.[f.name] ?? "";
  const choices: Record<string, SystemChoice> = Object.fromEntries(
    changes.map((f) => {
      const c = choiceOf(f);
      const time = it?.placement ? { when: whenOf(f).trim() } : {};
      return [f.name, c.mode === "auto" && f.needs_recipient ? { ...time, mode: c.mode, recipient: c.recipient?.trim() } : { ...time, mode: c.mode }];
    }),
  );
  const timed = !it?.placement || changes.every((f) => whenOf(f).trim() !== "");
  const named = timed && changes.every((f) => choices[f.name].mode !== "auto" || !f.needs_recipient || !!choices[f.name].recipient);
  const close = () => {
    opening.current++;
    setBusy(false);
    setUnread(false);
    setChosen({});
    fields.clear();
    account.clear();
    setKeys(undefined);
    setPicked(undefined);
    setName(undefined);
    setReplacing(undefined);
    setTurned([]);
    setError(undefined);
    setNow(undefined);
    setTried(undefined);
    onClose();
  };
  const step = async (f: () => Promise<SystemItem>) => {
    const mine = opening.current;
    setBusy(true);
    setError(undefined);
    try {
      const r = await f();
      if (mine !== opening.current) return;
      fields.clear();
      account.clear();
      // the answer still tells of the files as they were before the word
      if (stateOf(r.placement && !unconnected(r.state as SystemState) && r.functions.every((f) => f.state === "ok" || f.state === "forbidden") && !asksKey ? { ...r, placement: undefined } : r) === "ok") {
        const done = { ...r, placement: undefined };
        if (r.own && actions.tryOut) {
          setNow(done);
          setTried("going");
          // the connection stands whatever comes of the trial: without an answer there is nothing to tell
          const t = await actions.tryOut(r.name).catch(() => undefined);
          if (mine !== opening.current) return;
          if (t?.state === "ok" && t.calls.length) return setTried(t);
        }
        close();
        onDone?.(done);
      } else setNow(r);
    } catch (e) {
      if (mine === opening.current && !account.hear(e)) setError(say(e));
      if (mine === opening.current && asksKey) fields.lost(e);
    } finally {
      if (mine === opening.current) setBusy(false);
    }
  };
  const asksKey = !!it && (unconnected(stateOf(it)) || (!!another && !now));
  // a key for a system of a package is of no list
  const lists = !!item && !item.own && !item.keyless && asksKey;
  const system = item?.name;
  useEffect(() => {
    if (!lists || !system) return;
    let live = true;
    setUnread(false);
    keysOf(system).then(
      (r) => live && setKeys(r),
      // "no keys" would ask for one the person has
      () => live && setUnread(true),
    );
    return () => {
      live = false;
    };
  }, [lists, system, again]);
  // before the agent is let do anything: how long it will last
  const kept = useKeys()?.items.find((x) => x.id === it?.key?.id);
  const ends = kept && endsWord(kept, t.signIn);
  const others = (keys ?? []).filter((x) => !another || x.id !== it?.key?.id);
  const typing = !others.length || picked === NEW;
  const calls = name ?? (it ? nextName(it.title, keys ?? []) : "");
  const filled = !it?.taken && !account.due && (typing ? fields.filled : !!picked);
  // the person is to go to the page of the service first
  const byPage = asksKey && !it?.keyless && typing && fields.needsPage;
  const give = (): KeyGiven => {
    const word = account.given && { account: account.given };
    if (!typing && picked) return { key: picked, ...word };
    return { ...(lists && { name: calls.trim() }), ...fields.body(), ...word };
  };
  const agreeWith = async () => {
    const on = offs.filter((f) => turned.includes(f.name));
    if (on.length) await actions.turnOn?.(it!.name, on);
    return actions.agree(it!, choices);
  };
  // the key is good again for every agent with it; this one goes on by it, or its owner chooses it here
  const replaced = async (r: Key) => {
    setReplacing(undefined);
    setKeys((v) => v?.map((x) => (x.id === r.id ? r : x)));
    void loadKeys().catch(() => undefined);
    if (it?.key?.id === r.id && actions.look) await step(() => actions.look!(it.name));
    else setPicked(r.id);
  };
  return (
    <Dialog open={!!item && (!lists || !!keys || unread)} onOpenChange={(o) => !o && close()}>
      <DialogContent title={tried ? it!.title : replacing ? k.replaceTitle(replacing.name) : it ? (asksKey ? u.dialogTitle(it.title) : u.agreeTitle) : ""} description={tried ? u.triedText : replacing ? k.replaceText : asksKey ? u.dialogText : u.agreeText}>
        {it && tried && (
          <Tried
            it={it}
            tried={tried}
            busy={busy && tried !== "going"}
            error={error}
            onClose={() => {
              close();
              onDone?.(it);
            }}
            onFix={
              actions.fix &&
              (async (f) => {
                const mine = opening.current;
                setBusy(true);
                setError(undefined);
                try {
                  await actions.fix!(f);
                  if (mine === opening.current) close();
                } catch (e) {
                  if (mine === opening.current) setError(say(e));
                } finally {
                  if (mine === opening.current) setBusy(false);
                }
              })
            }
          />
        )}
        {it && !tried && replacing && <ReplaceForm k={replacing} form={it} object={actions.object} onCancel={() => setReplacing(undefined)} onDone={(r) => void replaced(r)} />}
        {it && !tried && lists && !keys && (
          <div className="flex flex-wrap items-center gap-3 text-ui">
            <p role="alert" className="min-w-0 flex-1">
              {k.failed}
            </p>
            <Button variant="secondary" size="sm" onClick={() => setAgain((n) => n + 1)}>
              {k.retry}
            </Button>
          </div>
        )}
        {it && !tried && !replacing && (!lists || !!keys) && (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              if (busy || (asksKey ? !filled : !named)) return;
              if (byPage) return void fields.signIn.go();
              void step(() => (asksKey ? actions.enter(it.name, give()) : agreeWith()));
            }}
          >
            {!asksKey && (
              <p className="flex items-start gap-2 text-ui">
                <CircleCheck size={15} className="mt-0.5 shrink-0 text-success" aria-hidden />
                {it.acts_as ? u.worksAs(it.acts_as) : it.keyless ? u.answers : it.unproved ? u.unproved : u.works}
              </p>
            )}
            {!asksKey && ends && (
              <p className="flex items-start gap-2 text-ui">
                <CircleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
                {ends}
              </p>
            )}
            {!asksKey && it.held_reason && (
              <p className="flex items-start gap-2 text-ui">
                <CircleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
                {k.held}
              </p>
            )}
            {it.functions.length > 0 && !(asksKey && another) && (
              <div className="rounded-[10px] border bg-muted/40 px-3 py-2.5">
                <Functions items={it.functions} own={it.own} />
              </div>
            )}
            {!asksKey && actions.turnOn && offs.length > 0 && (
              <div className="divide-y rounded-[10px] border">
                {offs.map((f) => (
                  <label key={f.name} className="flex items-center gap-3 px-3 py-2.5 text-ui">
                    <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                      {u.turnOn(f.title)}
                      <span className="block text-small text-muted-foreground">{u.turnOnHint}</span>
                    </span>
                    <Switch aria-label={u.turnOn(f.title)} checked={turned.includes(f.name)} onCheckedChange={(on) => setTurned((v) => (on ? [...v, f.name] : v.filter((n) => n !== f.name)))} />
                  </label>
                ))}
              </div>
            )}
            {!asksKey &&
              changes.map((f) => {
                const c = choiceOf(f);
                return (
                  <div key={f.name} className="space-y-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="min-w-0 text-ui font-medium [overflow-wrap:anywhere]">{f.title}</span>
                      {f.auto_allowed ? (
                        <SegmentedControl
                          label={u.modeOf(f.title)}
                          value={c.mode ?? "approval"}
                          onValueChange={(mode) => setChosen((v) => ({ ...v, [f.name]: { ...v[f.name], mode: mode as "approval" | "auto" } }))}
                          options={[
                            { value: "approval", label: u.modeAsk },
                            { value: "auto", label: u.modeAuto },
                          ]}
                        />
                      ) : (
                        <span className="text-ui text-muted-foreground">{u.alwaysAsks}</span>
                      )}
                    </div>
                    {c.mode === "auto" && f.needs_recipient && (
                      <Input
                        label={u.recipient}
                        description={u.recipientHint}
                        value={c.recipient ?? ""}
                        onChange={(e) => setChosen((v) => ({ ...v, [f.name]: { ...v[f.name], mode: "auto", recipient: e.target.value } }))}
                      />
                    )}
                    {it.placement && (
                      <Input
                        label={u.when}
                        description={u.whenHint}
                        maxLength={300}
                        value={whenOf(f)}
                        onChange={(e) => setChosen((v) => ({ ...v, [f.name]: { ...v[f.name], when: e.target.value } }))}
                      />
                    )}
                    <p className="text-small text-muted-foreground">{f.auto_reason === "no_target" ? u.noTarget : c.mode !== "auto" ? u.askNote : f.needs_recipient ? u.autoNoteTo : u.autoNote}</p>
                  </div>
                );
              })}
            {asksKey && it.taken && <Failed text={u.error.one_owner} />}
            {asksKey && !it.taken && (
              <>
                {others.length > 0 && (
                  <KeyChoice
                    keys={others}
                    value={picked}
                    onReplace={setReplacing}
                    onValue={(v) => {
                      setPicked(v);
                      account.clear();
                      setError(undefined);
                    }}
                  />
                )}
                {typing && <KeyFields form={it} state={fields} />}
                {typing && lists && !fields.signIn.waiting && <Input label={k.name} description={k.nameHint} maxLength={80} value={calls} onChange={(e) => setName(e.target.value)} />}
                {account.asked && <AccountQuestion asked={account.asked} word={account.word} onWord={account.setWord} />}
                <p className="flex items-start gap-2 text-small text-muted-foreground">
                  <CircleAlert size={14} className="mt-0.5 shrink-0" aria-hidden />
                  <span>{it.keyless ? u.sharedAccount : `${typing && fields.byPage ? t.signIn.personal : u.personal}${it.shared_with_live ? ` ${u.shared}` : ""}`}</span>
                </p>
              </>
            )}
            <Failed text={error} />
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {u.cancel}
                </Button>
              </DialogClose>
              <Button type="submit" disabled={busy || fields.signIn.opening || (asksKey ? !filled : !named)}>
                {byPage && !busy ? (
                  <SignInWord title={it.title} signIn={fields.signIn} />
                ) : asksKey && it.keyless ? (
                  <>
                    <Plug size={14} /> {busy ? u.checking : u.connect}
                  </>
                ) : asksKey ? (
                  <>
                    <KeyRound size={14} /> {busy ? u.checking : account.asked && sure(account.asked) ? k.useAnyway : typing ? u.check : k.use}
                  </>
                ) : (
                  u.agree
                )}
              </Button>
            </div>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}

// Tried is what the core found when it read the system by the requests of the draft: each function with a word, then the
// way to mend the description. Names of fields only, the records are shown before the publication.
function Tried({ it, tried, busy, error, onClose, onFix }: { it: SystemItem; tried: SystemTried | "going"; busy: boolean; error?: string; onClose: () => void; onFix?: (f: SystemFix) => void }) {
  const u = useT().systems;
  const going = tried === "going";
  const calls = going ? [] : tried.calls;
  // the same rows while it is read: the window does not jump when the answer comes
  const rows: SystemCall[] = going ? it.functions.filter((f) => f.effect === "read" && f.state !== "forbidden").map((f) => ({ function: f.name, outcome: "going", statuses: [] })) : calls;
  const wrong = calls.some((c) => c.outcome !== "untried" && (c.outcome !== "ok" || !!c.missing?.length));
  const titleOf = (name: string) => it.functions.find((f) => f.name === name)?.title ?? name;
  const wordsOf = (c: SystemCall) =>
    c.outcome === "untried"
      ? u.triedUntried(titleOf(c.of ?? ""))
      : c.outcome !== "ok"
        ? (u.triedOutcome[c.outcome] ?? (c.outcome.startsWith("denied_") ? u.triedDenied : u.triedOther))
        : c.missing?.length
          ? u.triedMissing(c.missing.join(", "))
          : c.records === 0
            ? u.triedEmpty
            : u.triedOk;
  const fix = !going && wrong && onFix ? tried.fix : undefined;
  return (
    <div className="space-y-4">
      <div role="status" className="rounded-[10px] border bg-muted/40 px-3 py-2.5 text-ui">
        <ul className="space-y-2">
          {rows.map((c) => {
            const bad = c.outcome !== "going" && c.outcome !== "untried" && (c.outcome !== "ok" || !!c.missing?.length);
            const Icon = c.outcome === "going" ? CircleDashed : bad ? CircleAlert : CircleCheck;
            return (
              <li key={c.function} className="flex items-start gap-2">
                <Icon size={15} className={cn("mt-0.5 shrink-0", bad ? "text-warning" : c.outcome === "ok" ? "text-success" : "text-muted-foreground")} aria-hidden />
                <span className="min-w-0 [overflow-wrap:anywhere]">
                  {titleOf(c.function)}
                  <span className="block text-small text-muted-foreground">{c.outcome === "going" ? u.reading : wordsOf(c)}</span>
                </span>
              </li>
            );
          })}
        </ul>
      </div>
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <Button type="button" variant={fix ? "ghost" : "primary"} disabled={going} onClick={onClose}>
          {fix ? u.triedLater : u.triedDone}
        </Button>
        {fix && (
          <Button type="button" disabled={busy} onClick={() => onFix!(fix)}>
            {u.triedFix}
          </Button>
        )}
      </div>
    </div>
  );
}
