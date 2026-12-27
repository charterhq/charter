import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ChevronDown, CircleAlert, CircleCheck } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Select } from "../arc/select/select";
import { Failed, useSay } from "../agents/keys";
import { Functions } from "../agents/Systems";
import { Collapse } from "../blocks/Collapse";
import { useT } from "@/i18n";
import { ApiError, type CatalogSystem } from "@/lib/api";
import { addedSystem, addSystem, checkNewSystem, editSystem, removeSystem, shortName, type AddedSystem, type Checked, type Whose } from "@/lib/org-systems";
import { cn } from "@/lib/utils";

// The MCP server of an organization (039): it is added by its address and a key, then it is a system like the others.

const HEADER = "Authorization";
const PREFIX = "Bearer";
const NONE = "none";

// useSayMcp is a refusal in the words of these forms: a field that is wrong, a name that is free, a list that is too long.
function useSayMcp() {
  const u = useT().mcp;
  const say = useSay(u.error);
  return (e: unknown) => {
    if (e instanceof ApiError) {
      if (e.code === "invalid" && typeof e.body.field === "string" && u.field[e.body.field]) return u.field[e.body.field];
      if (e.code === "too_many_tools") return u.tooMany(Number(e.body.tools), Number(e.body.limit));
      if (e.code === "name_taken" && typeof e.body.free === "string") return u.nameFree(e.body.free);
    }
    return say(e);
  };
}

const local = (url: string) => /^https?:\/\/(localhost|127\.|\[::1\])/i.test(url.trim());

function Note({ good, children }: { good?: boolean; children: ReactNode }) {
  const Icon = good ? CircleCheck : CircleAlert;
  return (
    <p className="flex items-start gap-2 text-ui">
      <Icon size={15} className={cn("mt-0.5 shrink-0", good ? "text-success" : "text-warning")} aria-hidden />
      <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
    </p>
  );
}

function More({ open, onOpen, children }: { open: boolean; onOpen: (o: boolean) => void; children: ReactNode }) {
  const u = useT().mcp;
  return (
    <div>
      <button type="button" aria-expanded={open} onClick={() => onOpen(!open)} className="flex items-center gap-1 rounded-md text-ui text-muted-foreground hover:text-foreground">
        {u.more}
        <ChevronDown size={14} aria-hidden className={cn("transition-transform duration-200", open && "rotate-180")} />
      </button>
      <Collapse open={open}>
        <div className="space-y-4 pt-3">{children}</div>
      </Collapse>
    </div>
  );
}

// AddMcpDialog adds a server in two steps: its address and a key, then what it answered. alone – the person is the only
// one here, and nothing is asked about others.
export function AddMcpDialog({ open, alone, onClose, onAdded }: { open: boolean; alone: boolean; onClose: () => void; onAdded: (s: AddedSystem) => void }) {
  const u = useT().mcp;
  const [found, setFound] = useState<{ title: string; reads: number; changes: number }>();
  const close = () => {
    setFound(undefined);
    onClose();
  };
  return (
    <Dialog open={open} onOpenChange={(o) => !o && close()}>
      <DialogContent
        title={found ? u.foundTitle(found.title) : u.formTitle}
        description={found ? u.foundText(found.reads, found.changes) : u.formText}
        // a press beside the dialog would lose what is typed
        onPointerDownOutside={(e) => e.preventDefault()}
      >
        {open && (
          <AddForm
            alone={alone}
            onFound={setFound}
            onAdded={(s) => {
              setFound(undefined);
              onAdded(s);
            }}
          />
        )}
      </DialogContent>
    </Dialog>
  );
}

function AddForm({ alone, onFound, onAdded }: { alone: boolean; onFound: (f?: { title: string; reads: number; changes: number }) => void; onAdded: (s: AddedSystem) => void }) {
  const t = useT();
  const u = t.mcp;
  const say = useSayMcp();
  // an answer that comes after the dialog closed changes nothing
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  const [title, setTitle] = useState("");
  const [url, setUrl] = useState("");
  const [key, setKey] = useState("");
  const [keyless, setKeyless] = useState(false);
  const [header, setHeader] = useState(HEADER);
  const [prefix, setPrefix] = useState(PREFIX);
  const [more, setMore] = useState(false);
  const [allowed, setAllowed] = useState(false);
  const [closed, setClosed] = useState<{ origin: string; why: string; may: boolean }>();
  const [checked, setChecked] = useState<Checked>();
  // the function the shown answer was got with, and the one chosen for the next try
  const [tried, setTried] = useState<string>();
  const [chosen, setChosen] = useState(NONE);
  const [whose, setWhose] = useState<Whose>("one");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [wrong, setWrong] = useState<string>();
  const clear = () => {
    setError(undefined);
    setWrong(undefined);
  };
  const system = (allow: boolean, fn?: string, called = name) => ({
    name: called.trim() || shortName(title),
    title: title.trim(),
    url: url.trim(),
    ...(keyless ? { auth: { type: "none" as const } } : { auth: { type: "header" as const, header: header.trim(), prefix: prefix.trim() }, values: { key: key.trim() } }),
    ...(fn && { check_function: fn }),
    ...(allow && { allow_private: true }),
  });
  const fail = (e: unknown) => {
    const b = e instanceof ApiError ? e.body : {};
    if (e instanceof ApiError && e.code === "address_private" && typeof b.origin === "string") {
      setClosed({ origin: b.origin, why: String(b.why), may: !!b.may_allow });
      return;
    }
    setClosed(undefined);
    const field = e instanceof ApiError && e.code === "invalid" ? String(b.field) : undefined;
    setWrong(field);
    if (field === "header" || field === "prefix") setMore(true);
    setError(say(e) + (e instanceof ApiError && e.code === "server_unreachable" && local(url) ? ` ${u.localhost}` : ""));
  };
  const check = async (allow: boolean, fn?: string) => {
    const r = await checkNewSystem(system(allow, fn));
    if (!here.current) return;
    setChecked(r);
    setTried(fn);
    setClosed(undefined);
    setMore(false);
    setName(r.name ?? system(allow).name);
    if (r.proof === "none") setWhose("one");
    onFound({ title: title.trim(), reads: r.reads, changes: r.changes });
  };
  const run = async (f: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    clear();
    try {
      await f();
    } catch (e) {
      if (here.current) fail(e);
    } finally {
      if (here.current) setBusy(false);
    }
  };
  const back = () => {
    setChecked(undefined);
    setTried(undefined);
    setChosen(NONE);
    setMore(false);
    clear();
    onFound(undefined);
  };
  const add = () =>
    run(async () => {
      if (!checked) return;
      try {
        const s = await addSystem({ ...system(allowed, tried), digest: checked.digest, ...(!keyless && { key_name: title.trim(), ...(!alone && { keys: whose }) }) });
        if (here.current) onAdded(s);
      } catch (e) {
        if (!(e instanceof ApiError) || !here.current) throw e;
        if (e.code === "name_taken" && typeof e.body.free === "string") setName(e.body.free);
        if (e.code === "name_taken" || e.code === "name_invalid") {
          setMore(true);
          setWrong("name");
          setError(say(e));
        } else if (e.code === "changed") {
          // what it shows now stands at once: the person looks at it and presses again
          await check(allowed, tried);
          setError(say(e));
        } else if (e.code === "invalid" || e.code === "address_private") {
          back();
          fail(e);
        } else throw e;
      }
    });
  // another address or key is another question: what was allowed or said about the one before does not hold
  const edit = (set: (v: string) => void) => (e: { target: { value: string } }) => {
    set(e.target.value);
    clear();
  };
  const ready = title.trim() !== "" && url.trim() !== "" && (keyless || (key.trim() !== "" && header.trim() !== "")) && (!closed || closed.may);

  if (!checked)
    return (
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!ready) return;
          const allow = allowed || !!closed?.may;
          setAllowed(allow);
          void run(() => check(allow));
        }}
      >
        <Input label={u.title} placeholder={u.titleHint} maxLength={80} autoComplete="off" value={title} onChange={edit(setTitle)} error={wrong === "title" ? error : undefined} />
        <Input
          label={u.url}
          description={u.urlHint}
          placeholder="https://"
          inputMode="url"
          autoComplete="off"
          spellCheck={false}
          value={url}
          onChange={(e) => {
            edit(setUrl)(e);
            setAllowed(false);
            setClosed(undefined);
          }}
          error={wrong === "url" ? error : undefined}
        />
        {closed && (
          <div role="status" className="space-y-1.5 rounded-[10px] border bg-muted/40 px-3 py-2.5">
            <Note>{!closed.may ? u.privateNo(closed.origin) : closed.why === "private" ? u.privateAsk(closed.origin) : u.plainAsk(closed.origin)}</Note>
            {closed.may && closed.origin.startsWith("http://") && <p className="pl-[23px] text-small text-muted-foreground">{keyless ? u.plainNoteKeyless : u.plainNote}</p>}
          </div>
        )}
        <div className="space-y-1.5">
          <div className="text-ui font-medium">{u.way}</div>
          <SegmentedControl
            label={u.way}
            value={keyless ? "none" : "header"}
            onValueChange={(v) => {
              setKeyless(v === "none");
              clear();
            }}
            options={[
              { value: "header", label: u.byKey },
              { value: "none", label: u.noKey },
            ]}
          />
          {keyless && <p className="text-small text-muted-foreground">{u.noKeyHint}</p>}
        </div>
        {!keyless && <Input label={u.key} description={u.keyHint} type="password" autoComplete="off" value={key} onChange={edit(setKey)} />}
        {!keyless && <More open={more} onOpen={setMore}>
          <Input label={u.header} autoComplete="off" spellCheck={false} value={header} onChange={edit(setHeader)} error={wrong === "header" ? error : undefined} />
          <Input label={u.prefix} description={u.prefixHint} autoComplete="off" spellCheck={false} value={prefix} onChange={edit(setPrefix)} error={wrong === "prefix" ? error : undefined} />
        </More>}
        {!["title", "url", "header", "prefix"].includes(wrong ?? "") && <Failed text={error} />}
        <div className="flex justify-end gap-2 pt-1">
          <DialogClose asChild>
            <Button type="button" variant="ghost">
              {t.systems.cancel}
            </Button>
          </DialogClose>
          <Button type="submit" disabled={busy || !ready}>
            {busy ? t.systems.checking : closed ? u.allow : u.check}
          </Button>
        </div>
      </form>
    );

  const checks = checked.tools.filter((f) => f.checks);
  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        void add();
      }}
    >
      {/* a long list is looked through with the keyboard too */}
      <div tabIndex={0} role="group" aria-label={u.foundText(checked.reads, checked.changes)} className="max-h-[min(34vh,300px)] overflow-y-auto rounded-[10px] border bg-muted/40 px-3 py-2.5">
        <Functions told items={checked.tools.map((f) => ({ name: f.name, title: f.title, words: f.words, effect: f.effect, listed: true, undo: false, auto_allowed: false, state: "ok" as const }))} />
      </div>
      {checked.keyless ? (
        <Note>{alone ? u.oneAccount : t.systems.sharedAccount}</Note>
      ) : checked.proof !== "none" ? (
        <Note good>{u.proved}</Note>
      ) : (
        <>
          <Note>
            {u.unproved} {!alone && u.unprovedOne} {tried && u.stillUnproved}
          </Note>
          {checks.length > 0 && (
            <div className="space-y-2">
              <Select
                label={u.tryWith}
                description={u.tryHint}
                value={chosen}
                onValueChange={setChosen}
                options={[{ value: NONE, label: u.tryNone }, ...checks.map((f) => ({ value: f.name, label: f.title }))]}
              />
              {chosen !== NONE && chosen !== tried && (
                <Button type="button" size="sm" variant="secondary" disabled={busy} onClick={() => void run(() => check(allowed, chosen))}>
                  {busy ? t.systems.checking : u.tryIt}
                </Button>
              )}
            </div>
          )}
        </>
      )}
      {!alone && checked.proof !== "none" && (
        <fieldset className="space-y-1.5">
          <legend className="mb-1.5 text-ui font-medium">{u.whose}</legend>
          {(["one", "each"] as const).map((w) => (
            <label key={w} className="flex items-center gap-2 text-ui">
              <input type="radio" name="whose" className="accent-[var(--primary)]" checked={whose === w} onChange={() => setWhose(w)} />
              {u[w]}
            </label>
          ))}
          <p className="text-small text-muted-foreground">{u.whoseHint}</p>
        </fieldset>
      )}
      <More open={more} onOpen={setMore}>
        <Input label={u.name} description={u.nameHint} maxLength={32} autoComplete="off" spellCheck={false} value={name} onChange={edit(setName)} error={wrong === "name" ? error : undefined} />
      </More>
      {wrong !== "name" && <Failed text={error} />}
      <div className="flex justify-end gap-2 pt-1">
        <Button type="button" variant="ghost" disabled={busy} onClick={back}>
          {u.back}
        </Button>
        <Button type="submit" disabled={busy || !name.trim()}>
          {busy ? u.adding : u.submit}
        </Button>
      </div>
    </form>
  );
}

// WhoseKeys is asked of an administrator who is not alone: one person connects, or each with their own key.
export function WhoseKeys({ system, onChange }: { system: CatalogSystem; onChange: () => Promise<void> }) {
  const u = useT().mcp;
  const say = useSayMcp();
  // what is chosen stands at once, until the core has answered
  const [chosen, setChosen] = useState<Whose>();
  const [error, setError] = useState<string>();
  const now = chosen ?? system.keys ?? "one";
  const choose = async (keys: Whose) => {
    if (chosen || keys === now) return;
    setChosen(keys);
    setError(undefined);
    try {
      await editSystem(system.name, { keys });
      await onChange();
    } catch (e) {
      setError(say(e));
    } finally {
      setChosen(undefined);
    }
  };
  const never = system.proof === "none";
  return (
    <section className="mt-8">
      <h2 className="text-body font-semibold">{u.whoseTitle}</h2>
      <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-3 rounded-xl border bg-card px-4 py-3 shadow-panel">
        <p className="min-w-0 flex-1 basis-72 text-ui text-muted-foreground">{never ? u.whoseNever : now === "each" ? u.whoseText : u.whoseOne}</p>
        {!never && (
          <SegmentedControl
            label={u.whoseTitle}
            value={now}
            onValueChange={(v) => void choose(v as Whose)}
            options={[
              { value: "one", label: u.oneNow },
              { value: "each", label: u.eachShort },
            ]}
          />
        )}
      </div>
      {error && (
        <div className="mt-2">
          <Failed text={error} />
        </div>
      )}
    </section>
  );
}

function useSend(done: () => void) {
  const say = useSayMcp();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const send = async (f: () => Promise<unknown>) => {
    if (busy) return;
    setBusy(true);
    setError(undefined);
    try {
      await f();
      done();
    } catch (e) {
      setError(say(e));
      setBusy(false);
    }
  };
  return { busy, error, send };
}

export function EditMcpDialog({ system, onClose, onDone }: { system?: CatalogSystem; onClose: () => void; onDone: () => void }) {
  const u = useT().mcp;
  return (
    <Dialog open={!!system} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={u.editTitle} description={u.editText}>
        {system && <EditForm key={system.name} system={system} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

function EditForm({ system, onDone }: { system: CatalogSystem; onDone: () => void }) {
  const t = useT();
  const u = t.mcp;
  const [title, setTitle] = useState(system.title);
  const [about, setAbout] = useState(system.about ?? "");
  const [category, setCategory] = useState(system.category || NONE);
  const { busy, error, send } = useSend(onDone);
  // one the interface has no word for stays as it is
  const kinds = [...new Set([...Object.keys(t.keys.categories), ...(system.category ? [system.category] : [])])];
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (title.trim()) void send(() => editSystem(system.name, { title: title.trim(), about: about.trim(), category: category === NONE ? "" : category }));
  };
  return (
    <form className="space-y-4" onSubmit={submit}>
      <Input label={u.title} maxLength={80} value={title} onChange={(e) => setTitle(e.target.value)} />
      <Input label={u.about} description={u.aboutHint} maxLength={160} value={about} onChange={(e) => setAbout(e.target.value)} />
      <Select label={u.category} value={category} onValueChange={setCategory} options={[{ value: NONE, label: u.noCategory }, ...kinds.map((c) => ({ value: c, label: t.keys.categories[c] ?? c }))]} />
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" disabled={busy || !title.trim()}>
          {t.keys.save}
        </Button>
      </div>
    </form>
  );
}

// RemoveMcpDialog says who loses the server before it goes; it opens once that is known.
export function RemoveMcpDialog({ system, onClose, onDone }: { system?: CatalogSystem; onClose: () => void; onDone: () => void }) {
  const u = useT().mcp;
  const say = useSayMcp();
  const [it, setIt] = useState<AddedSystem>();
  const [error, setError] = useState<string>();
  const name = system?.name;
  useEffect(() => {
    setIt(undefined);
    setError(undefined);
    if (!name) return;
    let live = true;
    addedSystem(name).then(
      (r) => live && setIt(r),
      (e) => live && setError(say(e)),
    );
    return () => {
      live = false;
    };
  }, [name]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <Dialog open={!!system && (!!it || !!error)} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={system ? u.removeTitle(system.title) : ""} description={u.removeText}>
        <Failed text={error} />
        {it && <RemoveForm it={it} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

function RemoveForm({ it, onDone }: { it: AddedSystem; onDone: () => void }) {
  const t = useT();
  const u = t.mcp;
  const { busy, error, send } = useSend(onDone);
  return (
    <div className="space-y-4">
      <div className="space-y-1.5 text-ui">
        {it.agents.length > 0 && <p className="[overflow-wrap:anywhere]">{u.removeStops(it.agents.join(", "))}</p>}
        {it.drafts > 0 && <p>{u.removeDrafts(it.drafts)}</p>}
        {it.waits > 0 && <p>{t.keys.closes(it.waits)}</p>}
        {it.key_count > 0 && <p className="text-muted-foreground">{u.removeKeys(it.key_count)}</p>}
        {!it.agents.length && !it.drafts && !it.key_count && <p className="text-muted-foreground">{u.removeNobody}</p>}
      </div>
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button variant="danger" disabled={busy} onClick={() => void send(() => removeSystem(it.name))}>
          {u.remove}
        </Button>
      </div>
    </div>
  );
}
