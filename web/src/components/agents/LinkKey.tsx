import { useEffect, useState } from "react";
import { CircleAlert, KeyRound } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { useT } from "@/i18n";
import { putMySystem, type LinkItem } from "@/lib/api";
import { addKey, keysOf, loadKeys, type Key } from "@/lib/keys";
import { Failed, KeyChoice, KeyFields, NEW, nextName, ReplaceForm, SignInWord, useKeyFields, useSay } from "./keys";

// LinkKeyDialog gives the links to an address a key of the person: one they have, or a new one, which is then a key
// like the others.
export function LinkKeyDialog({ item, address, onClose, onDone }: { item?: LinkItem; address: string; onClose: () => void; onDone: (it?: LinkItem) => void }) {
  const t = useT();
  const u = t.links;
  // undefined – not known yet: the dialog opens whole
  const [keys, setKeys] = useState<Key[]>();
  const [unread, setUnread] = useState(false);
  const [again, setAgain] = useState(0);
  const [replacing, setReplacing] = useState<Key>();
  const system = item?.name;
  useEffect(() => {
    setKeys(undefined);
    setUnread(false);
    setReplacing(undefined);
    if (!system) return;
    let live = true;
    keysOf(system).then(
      (r) => live && setKeys(r),
      () => live && setUnread(true),
    );
    return () => {
      live = false;
    };
  }, [system, address, again]);
  const form = item && { name: item.name, title: item.title, addresses: [address], hint: item.hint, fields: item.fields };
  return (
    <Dialog open={!!item && (!!keys || unread)} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={replacing ? t.keys.replaceTitle(replacing.name) : item ? u.dialogTitle(item.title) : ""} description={replacing ? t.keys.replaceText : u.dialogText}>
        {item && !keys && (
          <div className="flex flex-wrap items-center gap-3 text-ui">
            <p role="alert" className="min-w-0 flex-1">
              {t.keys.failed}
            </p>
            <Button variant="secondary" size="sm" onClick={() => setAgain((n) => n + 1)}>
              {t.keys.retry}
            </Button>
          </div>
        )}
        {form && replacing && (
          <ReplaceForm
            k={replacing}
            form={form}
            onCancel={() => setReplacing(undefined)}
            onDone={(r) => {
              void loadKeys().catch(() => undefined);
              // the one that reads is good again: nothing is left to choose
              if (r.links) return onDone();
              setReplacing(undefined);
              setKeys((v) => v?.map((x) => (x.id === r.id ? r : x)));
            }}
          />
        )}
        {item && form && keys && !replacing && <Choice item={item} form={form} address={address} keys={keys} onReplace={setReplacing} onDone={onDone} />}
      </DialogContent>
    </Dialog>
  );
}

function Choice({ item, form, address, keys, onReplace, onDone }: { item: LinkItem; form: Parameters<typeof KeyFields>[0]["form"]; address: string; keys: Key[]; onReplace: (k: Key) => void; onDone: (it?: LinkItem) => void }) {
  const t = useT();
  const u = t.links;
  const say = useSay();
  const here = keys.filter((k) => k.address === address && k.state !== "revoked");
  const [picked, setPicked] = useState<string>();
  const [name, setName] = useState(() => nextName(item.title, keys));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const fields = useKeyFields(form, address);
  const typing = !here.length || picked === NEW;
  const ready = typing ? fields.filled : !!picked;
  return (
    <form
      className="space-y-4"
      onSubmit={async (e) => {
        e.preventDefault();
        if (busy || !ready) return;
        if (typing && fields.needsPage) return void fields.signIn.go();
        setBusy(true);
        setError(undefined);
        let made: Key | undefined;
        try {
          if (typing) {
            made = await addKey(item.name, { name: name.trim(), ...fields.body() });
            fields.clear();
          }
          const r = made?.links ? undefined : await putMySystem(item.name, made?.id ?? picked!);
          void loadKeys().catch(() => undefined);
          onDone(r);
        } catch (x) {
          // the key is kept by now, and only the choice failed: the list has it
          if (made) onDone();
          else {
            setError(say(x));
            fields.lost(x);
          }
        } finally {
          setBusy(false);
        }
      }}
    >
      {here.length > 0 && (
        <KeyChoice
          legend={u.choose}
          keys={here}
          value={picked}
          onReplace={onReplace}
          onValue={(v) => {
            setPicked(v);
            setError(undefined);
          }}
        />
      )}
      {typing && <KeyFields form={form} state={fields} />}
      {typing && !fields.signIn.waiting && <Input label={t.keys.name} description={t.keys.nameHint} maxLength={80} value={name} onChange={(e) => setName(e.target.value)} />}
      <p className="flex items-start gap-2 text-small text-muted-foreground">
        <CircleAlert size={14} className="mt-0.5 shrink-0" aria-hidden />
        {u.personal}
      </p>
      <Failed text={error} />
      <div className="flex justify-end gap-2 pt-1">
        <DialogClose asChild>
          <Button type="button" variant="ghost">
            {t.systems.cancel}
          </Button>
        </DialogClose>
        <Button type="submit" disabled={busy || !ready || fields.signIn.opening}>
          {typing && fields.needsPage && !busy ? (
            <SignInWord title={form.title} signIn={fields.signIn} />
          ) : (
            <>
              <KeyRound size={14} /> {busy ? t.systems.checking : typing ? t.systems.check : t.keys.use}
            </>
          )}
        </Button>
      </div>
    </form>
  );
}
