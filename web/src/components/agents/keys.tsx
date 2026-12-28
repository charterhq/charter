import { useEffect, useRef, useState } from "react";
import { CircleAlert, LogIn } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { Select } from "../arc/select/select";
import { useToastStack } from "../arc/toast-stack/toast-stack";
import { formatDateTime, formatDay, useT } from "@/i18n";
import { ApiError, type SystemItem } from "@/lib/api";
import { accountAsked, addKey, deleteKey, loadKeys, renameKey, replaceKey, works, type AccountAsked, type Key, type KeyAgent } from "@/lib/keys";
import { beginSignIn, useSignIn, type SignIn } from "@/lib/sign-in";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";

// The parts of a key of a person (037), the same in the card of a connection and on the screen of integrations.

// useSay is a refusal of the core in the words of the interface.
// first are the words of the place itself, where a code means something else there.
export function useSay(first?: Record<string, string>) {
  const u = useT().systems;
  return (e: unknown) => {
    if (!(e instanceof ApiError)) return String(e);
    const text = first?.[e.code] ?? u.error[e.code] ?? e.message;
    return typeof e.body.detail === "string" && e.body.detail ? `${text} ${u.said(e.body.detail)}` : text;
  };
}

// what a person enters to get into a system
export type KeyForm = Pick<SystemItem, "name" | "title" | "addresses" | "own_address" | "hint" | "fields" | "server" | "added_by" | "keyless" | "sign_in">;

// useKeyFields holds what is typed; clear drops it as soon as the core has it.
// onEdit: another value is typed, what was asked about the one before does not hold.
export function useKeyFields(form?: KeyForm, kept?: string, onEdit?: () => void) {
  const [typed, setAddress] = useState<string>();
  const [values, setValues] = useState<Record<string, string>>({});
  // signing in comes first where the service has a page for it; the person may still paste a key
  const [pasting, setPasting] = useState(false);
  const signIn = useSignIn(() => beginSignIn(form!.name));
  const byPage = !!form?.sign_in && !pasting;
  const known = kept && (form?.own_address || form?.addresses.includes(kept)) ? kept : undefined;
  const address = typed ?? known ?? form?.addresses[0] ?? "";
  return {
    signIn,
    byPage,
    setByPage: (on: boolean) => {
      onEdit?.();
      signIn.clear();
      setPasting(!on);
    },
    // the main button of the form takes the person to the page of the service first
    needsPage: byPage && !signIn.came,
    // a sign-in the core did not take is of no more use, the person signs in again
    lost: (e: unknown) => {
      if (byPage && !(e instanceof ApiError && (e.code === "account_changed" || e.code === "name_taken" || e.status >= 500))) signIn.clear();
    },
    address,
    setAddress: (a: string) => {
      onEdit?.();
      setAddress(a);
    },
    values,
    setValue: (name: string, value: string) => {
      onEdit?.();
      setValues((v) => ({ ...v, [name]: value }));
    },
    filled: byPage || ((form?.fields ?? []).every((f) => (values[f.name] ?? "").trim() !== "") && (!form?.own_address || address.trim() !== "")),
    body: () => (byPage ? { sign_in: signIn.came! } : { address: address.trim(), fields: Object.fromEntries(Object.entries(values).map(([k, v]) => [k, v.trim()])) }),
    clear: () => {
      setAddress(undefined);
      setValues({});
      signIn.clear();
      setPasting(false);
    },
  };
}

export function KeyFields({ form, state }: { form: KeyForm; state: ReturnType<typeof useKeyFields> }) {
  const t = useT();
  const u = t.systems;
  const { address, setAddress, values, setValue } = state;
  const { me } = useDraft();
  if (state.byPage) return <SignInFields form={form} state={state} />;
  return (
    <>
      {form.sign_in && (
        <button type="button" className="text-ui text-muted-foreground underline underline-offset-2 hover:text-foreground" onClick={() => state.setByPage(true)}>
          {t.signIn.insteadOfKey(form.title)}
        </button>
      )}
      {form.server && !form.keyless && <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">{form.added_by && form.added_by !== me ? u.goesToOf(form.server, form.added_by) : u.goesTo(form.server)}</p>}
      {form.hint?.trim() && (
        <div>
          <div className="text-ui font-medium">{u.howKey}</div>
          <p className="mt-1 whitespace-pre-line text-ui text-muted-foreground">{form.hint.trim()}</p>
        </div>
      )}
      {form.own_address ? (
        <Input label={u.address} description={u.addressHint} placeholder="https://" inputMode="url" value={address} onChange={(e) => setAddress(e.target.value)} />
      ) : form.addresses.length > 1 ? (
        <fieldset className="space-y-1.5">
          <legend className="text-ui font-medium">{u.address}</legend>
          {form.addresses.map((a) => (
            <label key={a} className="flex items-center gap-2 text-ui">
              <input type="radio" name="address" className="accent-[var(--primary)]" checked={address === a} onChange={() => setAddress(a)} />
              <span className="[overflow-wrap:anywhere]">{a}</span>
            </label>
          ))}
        </fieldset>
      ) : (
        address && !form.keyless && <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">{u.goesTo(address)}</p>
      )}
      {form.fields.map((f) => (
        <Input
          key={f.name}
          label={f.label || u.field(f.name)}
          type={f.secret ? "password" : "text"}
          autoComplete="off"
          value={values[f.name] ?? ""}
          onChange={(e) => setValue(f.name, e.target.value)}
        />
      ))}
    </>
  );
}

// SignInWait is what goes on while the person is at the page of the service, and why they came back without anything.
export function SignInWait({ title, signIn }: { title: string; signIn: SignIn }) {
  const u = useT().signIn;
  const say = useSay(u.error);
  const [address, setAddress] = useState("");
  const failed = signIn.error ? say(signIn.error) : signIn.ended ? u.error[signIn.ended === "expired" ? "sign_in_expired" : signIn.ended] : undefined;
  return (
    <>
      {signIn.waiting && (
        <div role="status" className="space-y-2.5 rounded-[10px] border bg-muted/40 px-3 py-2.5 text-ui">
          <p className="font-medium">{u.waiting(title)}</p>
          {signIn.link && (
            <a className="block text-info underline underline-offset-2" href={signIn.link} target="_blank" rel="noopener noreferrer">
              {u.openPage}
            </a>
          )}
          {signIn.needsAddress && (
            <>
              <p className="text-muted-foreground">{u.pasteText}</p>
              <div className="flex items-end gap-2">
                <div className="min-w-0 flex-1">
                  <Input
                    label={u.pasteLabel}
                    placeholder="localhost:47813/…"
                    autoComplete="off"
                    value={address}
                    onChange={(e) => setAddress(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key !== "Enter") return;
                      e.preventDefault(); // the button of the form would begin it anew
                      if (address.trim()) void signIn.paste(address);
                    }}
                  />
                </div>
                <Button type="button" variant="secondary" disabled={!address.trim()} onClick={() => void signIn.paste(address)}>
                  {u.pasteDone}
                </Button>
              </div>
            </>
          )}
        </div>
      )}
      <Failed text={failed} />
    </>
  );
}

// SignInFields stands where the key is entered: the main button of the form opens the page of the service. The form goes on
// by itself once the person is back.
function SignInFields({ form, state }: { form: KeyForm; state: ReturnType<typeof useKeyFields> }) {
  const u = useT().signIn;
  const { me } = useDraft();
  const { signIn } = state;
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (signIn.came) root.current?.closest("form")?.requestSubmit();
  }, [signIn.came]);
  return (
    <div ref={root} className="space-y-3">
      <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">
        {form.added_by && form.added_by !== me ? u.opensOf(form.sign_in!.host, form.added_by) : u.opens(form.sign_in!.host)}
      </p>
      <SignInWait title={form.title} signIn={signIn} />
      {!form.sign_in!.only && (
        <button type="button" className="text-ui text-muted-foreground underline underline-offset-2 hover:text-foreground" onClick={() => state.setByPage(false)}>
          {u.pasteKey}
        </button>
      )}
    </div>
  );
}

export const agentTitle = (a: KeyAgent, draft: (title: string) => string) => a.agent || draft(a.title ?? "");

// nextName is a name nobody took yet: the title of the system, then with a number.
export function nextName(title: string, keys: Key[]) {
  const taken = new Set(keys.map((k) => k.name.toLowerCase()));
  let name = title;
  for (let n = 2; taken.has(name.toLowerCase()); n++) name = `${title} ${n}`;
  return name;
}

export type Word = "same" | "other";
// sure says that the core knows the account is another one: there is nothing to ask, only to confirm
export const sure = (a: AccountAsked) => a.address_changed || (a.was !== "" && a.now !== "");

// AccountQuestion stands where the key may be of another account: then what was allowed to the agents does not hold
// until their owner allows it anew.
export function AccountQuestion({ asked, word, onWord }: { asked: AccountAsked; word?: Word; onWord: (w: Word) => void }) {
  const u = useT().keys;
  const known = sure(asked);
  return (
    <div role="group" aria-label={u.account} className="space-y-2 rounded-[10px] border bg-muted/40 px-3 py-2.5 text-ui">
      {known ? (
        <p className="flex items-start gap-2">
          <CircleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
          <span className="min-w-0 [overflow-wrap:anywhere]">{asked.address_changed ? u.otherAddress : u.otherAccount(asked.was, asked.now)}</span>
        </p>
      ) : (
        <fieldset className="space-y-1.5">
          <legend className="font-medium">{u.whose}</legend>
          {(["same", "other"] as const).map((w) => (
            <label key={w} className="flex items-start gap-2">
              <input type="radio" name="account" className="mt-0.5 accent-[var(--primary)]" checked={word === w} onChange={() => onWord(w)} />
              <span>{w === "same" ? u.same : u.other}</span>
            </label>
          ))}
        </fieldset>
      )}
      {(known || word === "other") && <p className="text-muted-foreground">{u.allowAgain}</p>}
    </div>
  );
}

const usersOf = (k: Key) => k.agents.filter((a) => a.state !== "revoked");
const agreed = (k: Key) => k.agents.some((a) => a.reads + a.asks + a.auto > 0);

// Touched are the agents a change of the key is about, and the questions it closes.
function Touched({ agents, text }: { agents: KeyAgent[]; text: (names: string) => string }) {
  const u = useT().keys;
  const waits = agents.reduce((n, a) => n + a.waits, 0);
  if (!agents.length) return null;
  return (
    <div className="space-y-1 text-ui">
      <p className="[overflow-wrap:anywhere]">{text(agents.map((a) => agentTitle(a, u.draft)).join(", "))}</p>
      {waits > 0 && <p className="text-muted-foreground">{u.closes(waits)}</p>}
    </div>
  );
}

// useHere says whether the form still stands: an answer that comes after it closed goes to the list and to no other form.
function useHere() {
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  return (then: () => void) => (here.current ? then() : void loadKeys().catch(() => undefined));
}

// useBack gives the focus back to the menu of the key a dialog was opened from: the item pressed is gone by then.
function useBack(id?: string) {
  const last = useRef(id);
  if (id) last.current = id;
  return (e: Event) => {
    const menu = document.getElementById(`key-menu-${last.current}`);
    if (!menu) return;
    e.preventDefault();
    menu.focus();
  };
}

// useAccount carries the question of the core between two tries of one change.
export function useAccount() {
  const [asked, setAsked] = useState<AccountAsked>();
  const [word, setWord] = useState<Word>();
  return {
    asked,
    word,
    setWord,
    // what goes with the next try
    given: asked && sure(asked) ? ("other" as const) : word,
    // the answer is still due
    due: !!asked && !sure(asked) && !word,
    hear: (e: unknown) => {
      const a = accountAsked(e);
      if (a) {
        setAsked(a);
        setWord(undefined);
      }
      return !!a;
    },
    clear: () => {
      setAsked(undefined);
      setWord(undefined);
    },
  };
}

// ReplaceForm puts another value into a key, for all its agents at once. It lives in a dialog of its own and inside
// that of a connection.
export function ReplaceForm({ k, form, object, onDone, onCancel }: { k: Key; form: KeyForm; object?: string; onDone: (k: Key) => void; onCancel: () => void }) {
  const t = useT();
  const here = useHere();
  const u = t.keys;
  const say = useSay();
  const account = useAccount();
  const fields = useKeyFields(form, k.address, account.clear);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  // the system does not say whose the key is: the question stands in the form at once
  const [word, setWord] = useState<Word>();
  const early = !k.acts_as && agreed(k) && !account.asked;
  const ready = fields.filled && !account.due && (!early || !!word);
  const users = usersOf(k);
  return (
    <form
      className="space-y-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy || !ready) return;
        if (fields.needsPage) return void fields.signIn.go();
        setBusy(true);
        setError(undefined);
        try {
          const r = await replaceKey(k.id, { ...fields.body(), account: early ? word : account.given }, object);
          fields.clear();
          here(() => onDone(r));
        } catch (x) {
          if (!account.hear(x)) setError(say(x));
          fields.lost(x);
        } finally {
          setBusy(false);
        }
      }}
    >
      <Touched agents={users} text={u.replaces} />
      {k.links && <p className="text-ui">{u.linksGo}</p>}
      {k.state === "revoked" && <p className="text-ui text-muted-foreground">{u.revives}</p>}
      <KeyFields form={form} state={fields} />
      {early && <AccountQuestion asked={{ was: "", now: "", address_changed: false, agents: [], waits: 0 }} word={word} onWord={setWord} />}
      {account.asked && <AccountQuestion asked={account.asked} word={account.word} onWord={account.setWord} />}
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <Button type="button" variant="ghost" onClick={onCancel}>
          {t.systems.cancel}
        </Button>
        <Button type="submit" disabled={busy || !ready || fields.signIn.opening}>
          {busy ? t.systems.checking : fields.needsPage ? <SignInWord title={form.title} signIn={fields.signIn} /> : account.asked && sure(account.asked) ? u.replaceAnyway : u.replace}
        </Button>
      </div>
    </form>
  );
}

export const Failed = ({ text }: { text?: string }) =>
  text ? (
    <p role="alert" className="text-ui text-destructive [overflow-wrap:anywhere]">
      {text}
    </p>
  ) : null;

export function ReplaceKeyDialog({ k, form, onClose, onDone }: { k?: Key; form?: KeyForm; onClose: () => void; onDone: (k: Key) => void }) {
  const u = useT().keys;
  const back = useBack(k?.id);
  return (
    <Dialog open={!!k && !!form} onOpenChange={(o) => !o && onClose()}>
      <DialogContent onCloseAutoFocus={back} title={k ? u.replaceTitle(k.name) : ""} description={u.replaceText}>
        {k && form && <ReplaceForm key={k.id} k={k} form={form} onCancel={onClose} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

// DeleteKeyDialog says who stops, and lets them go on with another key of the person.
export function DeleteKeyDialog({ k, keys, onClose, onDone }: { k?: Key; keys: Key[]; onClose: () => void; onDone: () => void }) {
  const u = useT().keys;
  const back = useBack(k?.id);
  return (
    <Dialog open={!!k} onOpenChange={(o) => !o && onClose()}>
      <DialogContent onCloseAutoFocus={back} title={k ? u.deleteTitle(k.name) : ""} description={k?.sign_in ? u.deleteSignIn : u.deleteText}>
        {k && <DeleteForm key={k.id} k={k} others={keys.filter((x) => x.id !== k.id && x.system === k.system && works(x))} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

const STOP = "stop";

function DeleteForm({ k, others, onDone }: { k: Key; others: Key[]; onDone: () => void }) {
  const t = useT();
  const here = useHere();
  const u = t.keys;
  const say = useSay();
  const account = useAccount();
  const { toast } = useToastStack();
  const [to, setTo] = useState(STOP);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const users = usersOf(k);
  const moves = to !== STOP;
  return (
    <form
      className="space-y-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy || account.due) return;
        setBusy(true);
        setError(undefined);
        try {
          const said = await deleteKey(k.id, moves ? to : undefined, account.given);
          if (said) {
            const host = said.host || k.system;
            const { disconnect } = said;
            toast({
              type: said.service === "ended" ? "success" : "info",
              title: u.deletedHere,
              description: u.atService[said.service](host),
              // what the person has to do themselves is not to be missed
              ...(said.service !== "ended" && { duration: 15000 }),
              ...(said.service === "unknown" && disconnect && { action: { label: u.openService, onClick: () => window.open(disconnect, "_blank", "noopener") } }),
            });
          }
          here(onDone);
        } catch (x) {
          if (!account.hear(x)) setError(say(x));
        } finally {
          setBusy(false);
        }
      }}
    >
      <Touched agents={users} text={moves ? u.moves : u.stops} />
      {k.links && <p className="text-ui">{u.linksLose}</p>}
      {users.length > 0 && others.length > 0 && (
        <Select
          label={u.after}
          value={to}
          onValueChange={(v) => {
            setTo(v);
            account.clear();
            setError(undefined);
          }}
          options={[{ value: STOP, label: u.stopThem }, ...others.map((o) => ({ value: o.id, label: u.moveTo(o.name) }))]}
        />
      )}
      {account.asked && <AccountQuestion asked={account.asked} word={account.word} onWord={account.setWord} />}
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" variant="danger" disabled={busy || account.due}>
          {moves ? u.moveAndDelete : u.delete}
        </Button>
      </div>
    </form>
  );
}

export function RenameKeyDialog({ k, onClose, onDone }: { k?: Key; onClose: () => void; onDone: () => void }) {
  const u = useT().keys;
  const back = useBack(k?.id);
  return (
    <Dialog open={!!k} onOpenChange={(o) => !o && onClose()}>
      <DialogContent onCloseAutoFocus={back} title={u.renameTitle} description={u.nameHint}>
        {k && <NameForm key={k.id} start={k.name} onDone={onDone} save={(name) => renameKey(k.id, name)} />}
      </DialogContent>
    </Dialog>
  );
}

function NameForm({ start, save, onDone }: { start: string; save: (name: string) => Promise<unknown>; onDone: () => void }) {
  const t = useT();
  const here = useHere();
  const u = t.keys;
  const say = useSay();
  const [name, setName] = useState(start);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  return (
    <form
      className="space-y-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy || !name.trim()) return;
        setBusy(true);
        setError(undefined);
        try {
          await save(name.trim());
          here(onDone);
        } catch (x) {
          setError(say(x));
        } finally {
          setBusy(false);
        }
      }}
    >
      <Input label={u.name} maxLength={80} value={name} onChange={(e) => setName(e.target.value)} />
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" disabled={busy || !name.trim()}>
          {u.save}
        </Button>
      </div>
    </form>
  );
}

// AddKeyDialog keeps a new key without an agent: it is checked at once and waits in the list.
export function AddKeyDialog({ system, form, keys, onClose, onDone }: { system?: string; form?: KeyForm; keys: Key[]; onClose: () => void; onDone: () => void }) {
  const u = useT().keys;
  return (
    <Dialog open={!!system && !!form} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={form ? u.addTitle(form.title) : ""} description={u.addText}>
        {system && form && <AddForm key={system} system={system} form={form} name={nextName(form.title, keys.filter((k) => k.system === system))} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

function AddForm({ system, form, name: start, onDone }: { system: string; form: KeyForm; name: string; onDone: () => void }) {
  const t = useT();
  const here = useHere();
  const u = t.keys;
  const say = useSay();
  const fields = useKeyFields(form);
  const [name, setName] = useState(start);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  return (
    <form
      className="space-y-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy || !fields.filled) return;
        if (fields.needsPage) return void fields.signIn.go();
        setBusy(true);
        setError(undefined);
        try {
          await addKey(system, { name: name.trim(), ...fields.body() });
          fields.clear();
          here(onDone);
        } catch (x) {
          setError(say(x));
          fields.lost(x);
        } finally {
          setBusy(false);
        }
      }}
    >
      <KeyFields form={form} state={fields} />
      {!fields.signIn.waiting && <Input label={u.name} description={u.nameHint} maxLength={80} value={name} onChange={(e) => setName(e.target.value)} />}
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" disabled={busy || !fields.filled || fields.signIn.opening}>
          {busy ? t.systems.checking : fields.needsPage ? <SignInWord title={form.title} signIn={fields.signIn} /> : u.save}
        </Button>
      </div>
    </form>
  );
}

// KeyChoice lists the keys the person has for the system, none chosen beforehand, and a new one beside them.
export const NEW = "new";
export function KeyChoice({ keys, value, onValue, onReplace, legend }: { legend?: string; keys: Key[]; value?: string; onValue: (v: string) => void; onReplace: (k: Key) => void }) {
  const u = useT().keys;
  return (
    <fieldset className="space-y-2">
      <legend className="mb-2 text-ui font-medium">{legend ?? u.choose}</legend>
      <div className="divide-y overflow-hidden rounded-[10px] border">
        {keys.map((k) => {
          const users = usersOf(k);
          const ok = works(k);
          return (
            <div key={k.id} className={cn("flex items-center gap-3 px-3 py-2.5", value === k.id && "bg-muted/50")}>
              <label className={cn("flex min-w-0 flex-1 items-start gap-2.5", ok && "cursor-pointer")}>
                <input type="radio" name="key" disabled={!ok} className="mt-1 accent-[var(--primary)]" checked={value === k.id} onChange={() => onValue(k.id)} />
                <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                  <span className="block text-item font-medium">{k.name}</span>
                  <span className="block text-small text-muted-foreground">
                    {[k.acts_as, users.length ? u.usedBy(users.map((a) => agentTitle(a, u.draft)).join(", ")) : !k.links && u.unused, k.links && u.readsLinks].filter(Boolean).join(" · ")}
                  </span>
                  {!ok && <span className="block text-small text-destructive">{keyWord(k, u)}</span>}
                </span>
              </label>
              {!ok && (
                <Button type="button" size="sm" variant="secondary" onClick={() => onReplace(k)}>
                  {u.replace}
                </Button>
              )}
            </div>
          );
        })}
        <label className={cn("flex cursor-pointer items-center gap-2.5 px-3 py-2.5 text-item", value === NEW && "bg-muted/50")}>
          <input type="radio" name="key" className="accent-[var(--primary)]" checked={value === NEW} onChange={() => onValue(NEW)} />
          {u.another}
        </label>
      </div>
    </fieldset>
  );
}

// SignInWord is the main button of a form while the person is to go to the page of the service, or to begin anew.
export function SignInWord({ title, signIn }: { title: string; signIn: { opening: boolean; waiting: boolean } }) {
  const u = useT().signIn;
  return (
    <>
      <LogIn size={14} /> {signIn.opening ? u.opening : signIn.waiting ? u.again : u.go(title)}
    </>
  );
}

// endsWord says when the person has to sign in again, as far as it is known: the service ends every sign-in after some
// time, or does not let this one go on by itself.
export const endsWord = (k: Key, u: ReturnType<typeof useT>["signIn"]) =>
  k.state !== "ok" || !k.sign_in ? undefined : k.token_ends_at ? u.stops(formatDateTime(k.token_ends_at)) : k.ends_at ? u.endsAt(formatDay(k.ends_at)) : undefined;

// keyWord is the state of a key in one word or two.
export const keyWord = (k: Key, u: ReturnType<typeof useT>["keys"]) => (k.state === "revoked" ? u.state.revoked : k.address_gone ? u.state.gone : k.state === "ok" && k.unproved ? u.state.unproved : k.sign_in && k.state === "refused" ? u.state.signAgain : u.state[k.state]);
