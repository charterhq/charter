import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { ChevronDown, CircleAlert, CircleCheck, ExternalLink } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Select } from "../arc/select/select";
import { Failed, SignInWait, SignInWord, useSay } from "../agents/keys";
import { Functions } from "../agents/Systems";
import { Collapse } from "../blocks/Collapse";
import { useLang, useT } from "@/i18n";
import { ApiError, type CatalogSystem } from "@/lib/api";
import { addedSystem, addSystem, beginNewSignIn, checkNewSystem, editSystem, isShortName, newSignInApp, removeSystem, serverAt, shortName, type AddedSystem, type Checked, type Entry, type NewSystem, type SignInApp, type SignInAppForm, type Whose } from "@/lib/org-systems";
import { useSignIn } from "@/lib/sign-in";
import { cn } from "@/lib/utils";
import { AppFields, appFilled, AppSteps, NO_APP, useAppWord } from "./SignInApp";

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

// Added is what follows a server that is kept; here says whether the dialog still stands
type Added = (s: AddedSystem, here: () => boolean) => Promise<void>;

// AddMcpDialog adds a server in two steps: its address and a key, then what it answered. alone – the person is the only
// one here, and nothing is asked about others. entry – the server is of the catalogue: its address and header are known.
export function AddMcpDialog({ open, entry, alone, onClose, onAdded }: { open: boolean; entry?: Entry; alone: boolean; onClose: () => void; onAdded: Added }) {
  const u = useT().mcp;
  const lang = useLang();
  const [found, setFound] = useState<{ title: string; reads: number; changes: number }>();
  useEffect(() => {
    if (!open) setFound(undefined);
  }, [open]);
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent
        title={found ? u.foundTitle(found.title) : (entry?.title ?? u.formTitle)}
        description={found ? u.foundText(found.reads, found.changes) : (entry?.about[lang] ?? u.formText)}
        // a press beside the dialog would lose what is typed
        onPointerDownOutside={(e) => e.preventDefault()}
      >
        {open && (
          // of its own for every server: one opened while the last is still closing takes nothing of it, its address least of all
          <AddForm
            key={entry?.name ?? ""}
            entry={entry}
            alone={alone}
            onFound={setFound}
            onAdded={onAdded}
          />
        )}
      </DialogContent>
    </Dialog>
  );
}

function AddForm({ entry, alone, onFound, onAdded }: { entry?: Entry; alone: boolean; onFound: (f?: { title: string; reads: number; changes: number }) => void; onAdded: Added }) {
  const t = useT();
  const u = t.mcp;
  const lang = useLang();
  const sayMcp = useSayMcp();
  // a service of the catalogue is an MCP server for sure: so it answers to a key that is wrong or of another kind. Not
  // so for an address a person wrote
  const say = (e: unknown) => (entry && !keyless && e instanceof ApiError && ["sign_in_needed", "not_accepted", ...(entry.path ? [] : ["not_mcp"])].includes(e.code ?? "") ? u.entryRefused(entry.title) : sayMcp(e));
  // an answer that comes after the dialog closed changes nothing
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  const [title, setTitle] = useState(entry?.title ?? "");
  // of a server inside a product it is the address of the product
  const [address, setUrl] = useState(entry?.url ?? "");
  const url = entry?.path ? serverAt(address, entry.path) : address;
  const [asked, setAsked] = useState<Record<string, string>>(() => Object.fromEntries((entry?.asks ?? []).flatMap((a) => (a.options ? [[a.header, a.options[0].value]] : []))));
  const [key, setKey] = useState("");
  // how the person gets in: on the page of the service, by a key, or as everybody
  const page = !!entry?.sign_in;
  const [way, setWay] = useState<"page" | "header" | "none">(page ? "page" : entry?.key === "none" ? "none" : "header");
  const keyless = way === "none";
  const byPage = way === "page";
  const signIn = useSignIn((s: NewSystem & { app?: SignInApp }) => beginNewSignIn(s));
  // the service lets in only an application of the organization: what to do there, and what was entered
  const [appForm, setAppForm] = useState<SignInAppForm>();
  const [app, setApp] = useState(NO_APP);
  const appWord = useAppWord();
  const wantsApp = byPage && (!!appForm || entry?.sign_in?.as === "app");
  const appWorks = appForm?.app?.state === "ok";
  // the same application only has to know the address Charter has now
  const appMoved = appForm?.app?.state === "address" && !app.client_id;
  // the server said that it takes no pasted key
  const [turned, setTurned] = useState(false);
  const [header, setHeader] = useState(entry?.auth?.header ?? HEADER);
  const [prefix, setPrefix] = useState(entry?.auth?.prefix ?? PREFIX);
  const [more, setMore] = useState(false);
  const [allowed, setAllowed] = useState(false);
  const [closed, setClosed] = useState<{ origin: string; why: string; may: boolean }>();
  const [checked, setChecked] = useState<Checked>();
  // the function the shown answer was got with, and the one chosen for the next try
  const [tried, setTried] = useState<string>();
  const [chosen, setChosen] = useState(NONE);
  const [whose, setWhose] = useState<Whose>(page ? "each" : "one");
  const [name, setName] = useState("");
  // a name the person wrote stays; one that was offered goes with the title it was made of
  const [named, setNamed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [wrong, setWrong] = useState<string>();
  const clear = () => {
    setError(undefined);
    setWrong(undefined);
  };
  const system = (allow: boolean, fn?: string, called = name) => ({
    name: called.trim() || (entry?.name ?? shortName(title)),
    title: title.trim(),
    url: url.trim(),
    ...(keyless ? { auth: { type: "none" as const } } : { auth: { type: "header" as const, header: header.trim(), prefix: prefix.trim(), ...(entry?.asks && { fixed: Object.fromEntries(entry.asks.map((a) => [a.header, (asked[a.header] ?? "").trim()])) }) }, ...(byPage ? signIn.came && { sign_in: signIn.came } : { values: { key: key.trim() } }) }),
    ...(entry && { about: entry.about[lang], category: entry.category, entry: entry.name }),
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
    if (!entry && !byPage && e instanceof ApiError && e.code === "sign_in_needed") {
      setWay("page");
      setTurned(true);
      return;
    }
    if (byPage && e instanceof ApiError && ["sign_in_expired", "not_accepted"].includes(e.code)) {
      // the sign-in is of no more use: back to where another one begins
      if (checked) back();
      signIn.clear();
      setError(t.signIn.error[e.code] ?? say(e));
      return;
    }
    if (checked && e instanceof ApiError && e.code === "name_invalid") {
      setMore(true);
      setWrong("name");
      setError(say(e));
      return;
    }
    const field = e instanceof ApiError && e.code === "invalid" ? String(b.field) : undefined;
    setWrong(field);
    if (!entry && (field === "header" || field === "prefix")) setMore(true);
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
    if (!named || !isShortName(name.trim())) {
      setName("");
      setNamed(false);
    }
    clear();
    onFound(undefined);
  };
  const add = () =>
    run(async () => {
      if (!checked) return;
      try {
        const s = await addSystem({ ...system(allowed, tried), digest: checked.digest, ...(!keyless && { key_name: title.trim(), ...(!alone && { keys: whose }) }) });
        // the button waits too: a second press would add another one
        await onAdded(s, () => here.current);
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
  const readApp = (allow: boolean) =>
    run(async () => {
      const f = await newSignInApp(system(allow));
      if (here.current) setAppForm(f);
    });
  useEffect(() => {
    if (entry?.sign_in?.as === "app" && !entry.path) void readApp(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const { came, error: refused, clear: leave } = signIn;
  // the person is back: what the server shows stands by itself
  useEffect(() => {
    if (came) void run(() => check(allowed));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [came]);
  // an address that is to be allowed is asked about as with a key
  useEffect(() => {
    if (!(refused instanceof ApiError) || !["address_private", "invalid", "app_needed", "app_address"].includes(refused.code)) return;
    leave();
    if (refused.code.startsWith("app_")) void readApp(allowed);
    else fail(refused);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refused]);
  // another address or key is another question: what was allowed or said about the one before does not hold
  const edit = (set: (v: string) => void) => (e: { target: { value: string } }) => {
    set(e.target.value);
    clear();
    if (byPage) signIn.clear();
    if (!entry) {
      setAppForm(undefined);
      setApp(NO_APP);
    }
  };
  const ready = title.trim() !== "" && url.trim() !== "" && (way !== "header" || (key.trim() !== "" && header.trim() !== "")) && (!closed || closed.may) && (entry?.asks ?? []).every((a) => asked[a.header]?.trim()) && (!wantsApp || !appForm || appWorks || appMoved || appFilled(appForm, app));

  if (!checked)
    return (
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!ready) return;
          const allow = allowed || !!closed?.may;
          setAllowed(allow);
          if (byPage && !came) {
            clear();
            setClosed(undefined);
            if (wantsApp && !appForm) return void readApp(allow);
            const entered: SignInApp | undefined = !wantsApp || appWorks ? undefined : appMoved ? { same: true } : { client_id: app.client_id.trim(), client_secret: app.client_secret.trim() };
            return void signIn.go({ ...system(allow), ...(entered && { app: entered }) });
          }
          void run(() => check(allow, keyless ? undefined : entry?.check));
        }}
      >
        {(!entry || entry.path || entry.several) && (
          <Input label={u.title} placeholder={u.titleHint} maxLength={80} autoComplete="off" value={title} onChange={edit(setTitle)} error={wrong === "title" ? error : undefined} />
        )}
        {(!entry || entry.path) && (
          <Input
            label={entry ? u.address : u.url}
            description={entry ? u.addressHint(entry.title) : u.urlHint}
            placeholder={entry?.example ?? "https://"}
            inputMode="url"
            autoComplete="off"
            spellCheck={false}
            value={address}
            onChange={(e) => {
              edit(setUrl)(e);
              setAllowed(false);
              setClosed(undefined);
            }}
            error={wrong === "url" ? error : undefined}
          />
        )}
        {entry && url && (
          <p className="text-ui [overflow-wrap:anywhere]">
            <span className="text-muted-foreground">{u.server}: </span>
            {url}
          </p>
        )}
        {entry?.regions && (
          <Select
            label={u.region}
            value={url}
            onValueChange={(v) => {
              setUrl(v);
              clear();
            }}
            options={entry.regions.map((r) => ({ value: r.url, label: r.title }))}
          />
        )}
        {closed && (
          <div role="status" className="space-y-1.5 rounded-[10px] border bg-muted/40 px-3 py-2.5">
            <Note>{!closed.may ? u.privateNo(closed.origin) : closed.why === "private" ? u.privateAsk(closed.origin) : u.plainAsk(closed.origin)}</Note>
            {closed.may && closed.origin.startsWith("http://") && <p className="pl-[23px] text-small text-muted-foreground">{keyless ? u.plainNoteKeyless : u.plainNote}</p>}
          </div>
        )}
        {(!entry || entry.key === "optional" || (page && !entry.sign_in!.only)) && (
          <div className="space-y-1.5">
            <div className="text-ui font-medium">{u.way}</div>
            <SegmentedControl
              label={u.way}
              value={way}
              onValueChange={(v) => {
                setWay(v as typeof way);
                setTurned(false);
                signIn.clear();
                clear();
              }}
              options={[
                ...(!entry || page ? [{ value: "page", label: u.byPage }] : []),
                { value: "header", label: u.byKey },
                ...(!entry || entry.key === "optional" ? [{ value: "none", label: u.noKey }] : []),
              ]}
            />
            {byPage && !wantsApp && <p className="text-small text-muted-foreground">{turned ? u.turnedToPage : u.byPageHint}</p>}
            {keyless && <p className="text-small text-muted-foreground">{entry ? u.optionalHint : u.noKeyHint}</p>}
          </div>
        )}
        {wantsApp && appForm && !came && (
          <>
            <p className="text-ui text-muted-foreground">
              {appWorks ? t.signInApp.there(title.trim(), appForm.host) : alone ? t.signInApp.whyAlone(title.trim()) : t.signInApp.why(title.trim())}
            </p>
            {appWord(appForm.app) && <Note>{appWord(appForm.app)}</Note>}
            {!appWorks && (
              <>
                <AppSteps form={appForm} moved={appMoved} />
                <AppFields
                  form={appForm}
                  value={app}
                  onChange={(v) => {
                    setApp(v);
                    clear();
                    signIn.clear();
                  }}
                  wrong={wrong}
                  error={error}
                />
              </>
            )}
          </>
        )}
        {entry?.note && !appWorks && <Note>{entry.note[lang]}</Note>}
        {byPage && <SignInWait title={title.trim() || u.formTitle} signIn={signIn} />}
        {way === "header" && <Input label={u.key} description={entry?.hint?.[lang] ?? u.keyHint} type="password" autoComplete="off" value={key} onChange={edit(setKey)} />}
        {!keyless &&
          entry?.asks?.map((a) =>
            a.options ? (
              <Select
                key={a.header}
                label={a.label[lang]}
                description={a.hint[lang]}
                value={asked[a.header]}
                onValueChange={(v) => {
                  setAsked((was) => ({ ...was, [a.header]: v }));
                  clear();
                }}
                options={a.options.map((o) => ({ value: o.value, label: o.title[lang] }))}
              />
            ) : (
              <Input
                key={a.header}
                label={a.label[lang]}
                description={a.hint[lang]}
                maxLength={200}
                autoComplete="off"
                spellCheck={false}
                value={asked[a.header] ?? ""}
                onChange={edit((v) => setAsked((was) => ({ ...was, [a.header]: v })))}
                error={wrong === "fixed" ? error : undefined}
              />
            ),
          )}
        {entry && (
          <a href={entry.docs} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 rounded-md text-ui text-muted-foreground underline underline-offset-4 hover:text-foreground">
            {way !== "header" ? u.docs : u.whereKey}
            <ExternalLink size={13} aria-hidden />
          </a>
        )}
        {way === "header" && !entry && <More open={more} onOpen={setMore}>
          <Input label={u.header} autoComplete="off" spellCheck={false} value={header} onChange={edit(setHeader)} error={wrong === "header" ? error : undefined} />
          <Input label={u.prefix} description={u.prefixHint} autoComplete="off" spellCheck={false} value={prefix} onChange={edit(setPrefix)} error={wrong === "prefix" ? error : undefined} />
        </More>}
        {!(entry ? ["fixed", ...(entry.path || entry.several ? ["title"] : []), ...(entry.path ? ["url"] : []), "client_id", "client_secret"] : ["title", "url", "header", "prefix", "client_id", "client_secret"]).includes(wrong ?? "") && <Failed text={error} />}
        <div className="flex justify-end gap-2 pt-1">
          <DialogClose asChild>
            <Button type="button" variant="ghost">
              {t.systems.cancel}
            </Button>
          </DialogClose>
          <Button type="submit" disabled={busy || !ready || signIn.opening}>
            {busy ? t.systems.checking : byPage && !came && !closed ? <SignInWord title={title.trim() || "MCP"} signIn={signIn} /> : closed ? (byPage ? u.allowSignIn : u.allow) : u.check}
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
        <Note good>{byPage ? u.signedIn : u.proved}</Note>
      ) : (
        <>
          <Note>
            {byPage ? u.unprovedSignIn : u.unproved} {!alone && u.unprovedOne} {tried && u.stillUnproved}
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
              {w === "each" && byPage ? u.eachSignsIn : u[w]}
            </label>
          ))}
          {!byPage && <p className="text-small text-muted-foreground">{u.whoseHint}</p>}
        </fieldset>
      )}
      <More open={more} onOpen={setMore}>
        <Input label={u.name} description={u.nameHint} maxLength={32} autoComplete="off" spellCheck={false} value={name} onChange={edit((v) => (setName(v), setNamed(true)))} error={wrong === "name" ? error : undefined} />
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
  const t = useT();
  const u = t.mcp;
  const say = useSayMcp();
  // what is chosen stands at once, until the core has answered
  const [chosen, setChosen] = useState<Whose>();
  const [error, setError] = useState<string>();
  const now = chosen ?? system.keys ?? "one";
  const choose = async (keys: Whose) => {
    if (chosen || (system.keys_asked && keys === now)) return;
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
  const [asking, setAsking] = useState(false);
  return (
    <section className="mt-8">
      <h2 className="text-body font-semibold">{u.whoseTitle}</h2>
      <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-3 rounded-xl border bg-card px-4 py-3 shadow-panel">
        <p className="min-w-0 flex-1 basis-72 text-ui text-muted-foreground">{never ? u.whoseNever : now === "each" ? u.whoseText : system.keys_asked ? u.whoseOne : u.whoseAsk}</p>
        {!never && !system.keys_asked && !chosen && (
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="ghost" onClick={() => void choose("one")}>
              {u.keepOne}
            </Button>
            <Button size="sm" onClick={() => setAsking(true)}>
              {u.letAll}
            </Button>
          </div>
        )}
        {!never && (system.keys_asked || chosen) && (
          <SegmentedControl
            label={u.whoseTitle}
            value={now}
            onValueChange={(v) => (v === "each" ? now !== "each" && setAsking(true) : void choose("one"))}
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
      {/* a server that keeps the first key it saw would act for one person with the key of another: the check cannot tell */}
      <Dialog open={asking} onOpenChange={setAsking}>
        <DialogContent title={u.letAllTitle(system.title)} description={u.letAllText}>
          <div className="space-y-4">
            <p className="text-ui">{u.letAllIf}</p>
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {t.systems.cancel}
                </Button>
              </DialogClose>
              <Button
                onClick={() => {
                  setAsking(false);
                  void choose("each");
                }}
              >
                {u.letAll}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>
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
