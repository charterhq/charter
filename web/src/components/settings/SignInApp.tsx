import { useEffect, useRef, useState } from "react";
import { ExternalLink } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { CopyButton } from "../blocks/CopyButton";
import { Failed, SignInWait, SignInWord, useSay } from "../agents/keys";
import { formatDay, useLang, useT } from "@/i18n";
import { ApiError, type CatalogSystem } from "@/lib/api";
import { beginSignInByApp, signInApp, type SignInApp, type SignInAppForm, type SignInAppNow } from "@/lib/org-systems";
import { useSignIn } from "@/lib/sign-in";

// The application of the organization at a service that lets in only those it knows (045): an administrator makes it once
// and enters it here, and everybody else just signs in.

export type AppTyped = { client_id: string; client_secret: string };
export const NO_APP: AppTyped = { client_id: "", client_secret: "" };
export const appFilled = (form: SignInAppForm, a: AppTyped) => a.client_id.trim() !== "" && (form.secret === "optional" || a.client_secret.trim() !== "");

function Address({ value }: { value: string }) {
  const u = useT().signInApp;
  return (
    <div className="mt-1.5 flex items-center gap-1 rounded-lg border bg-muted/40 py-1 pl-2.5 pr-1">
      <code className="min-w-0 flex-1 text-small [overflow-wrap:anywhere]">{value}</code>
      <CopyButton small text={value} label={u.copy} />
    </div>
  );
}

// AppSteps is what to do at the service. moved – the application is there and only has to know another address.
export function AppSteps({ form, moved }: { form: SignInAppForm; moved?: boolean }) {
  const u = useT().signInApp;
  const lang = useLang();
  if (moved || !form.steps.length)
    return (
      <div className="text-ui">
        <p>{moved ? u.addAddress : u.anyService}</p>
        <Address value={form.callback} />
      </div>
    );
  return (
    <ol className="space-y-3">
      {form.steps.map((s, i) => (
        <li key={i} className="flex gap-2.5 text-ui">
          <span aria-hidden className="grid size-5 shrink-0 place-items-center rounded-full bg-muted text-small font-medium tabular-nums">
            {i + 1}
          </span>
          <div className="min-w-0 flex-1">
            <p>{s.text[lang]}</p>
            {s.open && (
              <a href={s.open} target="_blank" rel="noreferrer" className="mt-1 inline-flex items-center gap-1 rounded-md text-info underline underline-offset-2">
                {u.open}
                <ExternalLink size={13} aria-hidden />
              </a>
            )}
            {s.callback && <Address value={form.callback} />}
          </div>
        </li>
      ))}
    </ol>
  );
}

// AppFields takes the data of the application; wrong is the field the core did not take.
export function AppFields({ form, value, onChange, wrong, error }: { form: SignInAppForm; value: AppTyped; onChange: (v: AppTyped) => void; wrong?: string; error?: string }) {
  const u = useT().signInApp;
  return (
    <>
      <Input
        label={u.clientId}
        autoComplete="off"
        spellCheck={false}
        value={value.client_id}
        onChange={(e) => onChange({ ...value, client_id: e.target.value })}
        error={wrong === "client_id" ? error : undefined}
      />
      <Input
        label={form.secret === "optional" ? u.secretOptional : u.secret}
        description={u.secretGoes(form.token_host)}
        type="password"
        autoComplete="off"
        value={value.client_secret}
        onChange={(e) => onChange({ ...value, client_secret: e.target.value })}
        error={wrong === "client_secret" ? error : undefined}
      />
    </>
  );
}

// appWord is what an administrator has to know of the application that is there; nothing when it works.
export function useAppWord() {
  const u = useT().signInApp;
  return (a?: SignInAppNow | null) => (a && a.state !== "ok" ? u.state[a.state] : undefined);
}

// AppDialog changes the application of a system the organization has: what there is works until somebody signs in by the new one.
export function AppDialog({ system, onClose, onDone }: { system?: CatalogSystem; onClose: () => void; onDone: () => void }) {
  const u = useT().signInApp;
  return (
    <Dialog open={!!system} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={u.title} description={system && u.text(system.title)} onPointerDownOutside={(e) => e.preventDefault()}>
        {system && <AppChange key={system.name} system={system} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

function AppChange({ system, onDone }: { system: CatalogSystem; onDone: () => void }) {
  const t = useT();
  const u = t.signInApp;
  const say = useSay(t.signIn.error);
  const word = useAppWord();
  const [form, setForm] = useState<SignInAppForm>();
  const [failed, setFailed] = useState<string>();
  const [typed, setTyped] = useState(NO_APP);
  const signIn = useSignIn((a: SignInApp) => beginSignInByApp(system.name, a));
  const name = system.name;
  useEffect(() => {
    let live = true;
    signInApp(name).then(
      (f) => live && setForm(f),
      (e) => live && setFailed(say(e)),
    );
    return () => {
      live = false;
    };
  }, [name]); // eslint-disable-line react-hooks/exhaustive-deps
  const done = useRef(onDone);
  done.current = onDone;
  useEffect(() => {
    if (signIn.came) done.current();
  }, [signIn.came]);
  if (!form) return failed ? <Failed text={failed} /> : <div className="min-h-40" aria-busy />;
  const now = form.app;
  const moved = now?.state === "address" && !typed.client_id;
  const body = signIn.error instanceof ApiError && signIn.error.code === "invalid" ? String(signIn.error.body.field) : undefined;
  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        if (moved) void signIn.go({ same: true });
        else if (appFilled(form, typed)) void signIn.go({ client_id: typed.client_id.trim(), client_secret: typed.client_secret.trim() });
      }}
    >
      {now && (
        <div className="space-y-1 text-ui">
          <p className="text-muted-foreground">{[now.entered_by ? u.entered(now.entered_by, formatDay(now.entered_at)) : u.enteredAt(formatDay(now.entered_at)), u.people(now.people)].join(" · ")}</p>
          {word(now) && <p className="text-warning">{word(now)}</p>}
        </div>
      )}
      <AppSteps form={form} moved={moved} />
      <AppFields
        form={form}
        value={typed}
        onChange={(v) => {
          setTyped(v);
          signIn.clear();
        }}
        wrong={body}
        error={body && u.field[body]}
      />
      {now && <p className="text-small text-muted-foreground">{u.change}</p>}
      <SignInWait title={system.title} signIn={body ? { ...signIn, error: undefined } : signIn} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" disabled={signIn.opening || (!moved && !appFilled(form, typed))}>
          <SignInWord title={system.title} signIn={signIn} />
        </Button>
      </div>
    </form>
  );
}
