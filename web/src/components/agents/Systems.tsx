import { useState } from "react";
import { BookOpenText, CircleAlert, CircleCheck, KeyRound, Lock, PencilLine, Plug } from "lucide-react";
import { Badge, type BadgeTone } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { formatDateTime, useT } from "@/i18n";
import { agentSystems, agreeSystem, ApiError, checkMySystem, checkSystem, deleteMySystem, deleteSystem, putMySystem, putSystem, type Of, type SystemChoice, type SystemFunction, type SystemItem } from "@/lib/api";
import { cn } from "@/lib/utils";

// What the section does with the core: each answers with the connection as it is after; a refusal comes back
// by its code.
export type SystemActions = {
  enter: (name: string, address: string, fields: Record<string, string>) => Promise<SystemItem>;
  agree: (it: SystemItem, choices: Record<string, SystemChoice>) => Promise<SystemItem>;
  recheck: (name: string) => Promise<SystemItem>;
  disconnect: (name: string) => Promise<void>;
};

export function systemActionsOf(of: Of, after: () => void): SystemActions {
  const again = <T,>(p: Promise<T>) => p.finally(after);
  return {
    enter: (name, address, fields) => again(putSystem(of, name, { address, fields })),
    agree: (it, choices) =>
      again(agreeSystem(of, it.name, { digest: it.digest ?? "", functions: Object.fromEntries(it.functions.filter((f) => f.state !== "forbidden").map((f) => [f.name, choices[f.name] ?? {}])) })),
    recheck: (name) => again(checkSystem(of, name)),
    disconnect: (name) => again(deleteSystem(of, name)),
  };
}

// linkActionsOf are the actions on the keys the person reads links with: there is nothing to agree to.
export function linkActionsOf(after: () => void): SystemActions {
  const again = <T,>(p: Promise<T>) => p.finally(after);
  return {
    enter: (name, address, fields) => again(putMySystem(name, { address, fields })),
    agree: (it) => Promise.resolve(it),
    recheck: (name) => again(checkMySystem(name)),
    disconnect: (name) => again(deleteMySystem(name)),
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
const keyless = (s: SystemState) => s === "no_access" || s === "revoked" || s === "refused";

// Systems are the systems of the installation an agent works in with the key of its owner (027): what it reads
// and what it changes there, and the way to connect, agree or take it back. links: the keys are of the person for
// reading links, no agent works with them. bare – no title of the section; inside – a row of another list opened: its
// name, state and the way to connect stand there.
export function Systems({ items, actions, bare, links, when }: { items: SystemItem[]; actions?: SystemActions; bare?: boolean | "inside"; links?: boolean; when?: Record<string, string> }) {
  const t = useT();
  const u = t.systems;
  const [open, setOpen] = useState<string>();
  const [busy, setBusy] = useState<string>();
  const [note, setNote] = useState<Record<string, { text: string; good?: boolean }>>({});
  const say = useSay();
  if (!items.length) return null;
  const act = (name: string, f: () => Promise<SystemItem | void>, good?: string) => async () => {
    setBusy(name);
    try {
      const r = await f();
      setNote((n) => ({ ...n, [name]: r && r.state === "refused" ? { text: u.error.not_accepted } : { text: good ?? "", good: true } }));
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
                  {u.state[state]}
                </Badge>
              </div>}
              {it.stopped !== undefined && <p className="text-ui">{links ? t.links.stopped(it.stopped) : u.stopped(it.stopped)}</p>}
              {it.owner_left && <p className="text-ui">{u.ownerLeft}</p>}
              {it.waits && <p className="text-ui text-muted-foreground">{u.waits}</p>}
              {it.unused && <p className="text-ui text-muted-foreground">{u.unused}</p>}
              {it.functions.length > 0 && <Functions items={it.functions} />}
              {!keyless(state) && (
                <p className="text-small text-muted-foreground">
                  {it.acts_as ? (links ? t.links.keyOf(it.acts_as) : u.actsAs(it.acts_as)) : u.actsUnknown}
                  {it.checked_at && <span> · {u.checked(formatDateTime(it.checked_at))}</span>}
                </p>
              )}
              {said?.text && <p className={cn("text-small", said.good ? "text-success" : "text-destructive")}>{said.text}</p>}
              {actions && (
                <div className="flex flex-wrap gap-2 pt-0.5">
                  {state === "ok" && it.functions.some((f) => f.effect === "change" && f.state === "ok") && (
                    <Button size="sm" variant="secondary" onClick={() => setOpen(it.name)}>
                      {u.modes}
                    </Button>
                  )}
                  {bare !== "inside" && state !== "ok" && state !== "stopped" && !it.unused && (
                    <Button size="sm" onClick={() => setOpen(it.name)}>
                      <KeyRound size={14} /> {state === "refused" || state === "revoked" || links ? u.reconnect : state === "no_access" ? u.connect : u.review}
                    </Button>
                  )}
                  {!keyless(state) && state !== "stopped" && !it.unused && (
                    <Button size="sm" variant="secondary" disabled={busy === it.name} onClick={act(it.name, () => actions.recheck(it.name), u.works)}>
                      {u.recheck}
                    </Button>
                  )}
                  {state !== "no_access" && state !== "revoked" && (
                    <Button size="sm" variant="ghost" disabled={busy === it.name} onClick={act(it.name, () => actions.disconnect(it.name))}>
                      {u.disconnect}
                    </Button>
                  )}
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {actions && <SystemDialog item={items.find((i) => i.name === open)} onClose={() => setOpen(undefined)} actions={actions} links={links} when={when} />}
    </section>
  );
}

function useSay() {
  const u = useT().systems;
  return (e: unknown) => {
    if (!(e instanceof ApiError)) return String(e);
    const text = u.error[e.code] ?? e.message;
    return typeof e.body.detail === "string" && e.body.detail ? `${text} ${u.said(e.body.detail)}` : text;
  };
}

// Functions are what the agent does in the system in two lists, by the words of the installation: reading is
// apart from changing, and what is closed says why.
export function Functions({ items }: { items: SystemFunction[] }) {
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
                      {f.words && <span className="block text-small text-muted-foreground">{u.serverSays(f.words)}</span>}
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
  links,
  when,
}: {
  item?: SystemItem;
  onClose: () => void;
  onDone?: (it: SystemItem) => void;
  actions: SystemActions;
  links?: boolean;
  when?: Record<string, string>;
}) {
  const t = useT();
  const u = t.systems;
  const say = useSay();
  const [address, setAddress] = useState<string>();
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  // the answer of the core after a step: the list behind the dialog may lag
  const [now, setNow] = useState<SystemItem>();
  const it = now && now.name === item?.name ? now : item;
  // how each change goes: what is chosen here, else what was agreed; a new one is asked about
  const [chosen, setChosen] = useState<Record<string, SystemChoice>>({});
  const changes = (it?.functions ?? []).filter((f) => f.effect === "change" && f.state !== "forbidden");
  const choiceOf = (f: SystemFunction): SystemChoice => ({ mode: chosen[f.name]?.mode ?? (f.auto_allowed ? f.mode : undefined) ?? "approval", recipient: chosen[f.name]?.recipient ?? f.recipient?.value });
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
    setChosen({});
    setAddress(undefined);
    setValues({});
    setError(undefined);
    setNow(undefined);
    onClose();
  };
  const step = async (f: () => Promise<SystemItem>) => {
    setBusy(true);
    setError(undefined);
    try {
      const r = await f();
      setValues({});
      // the answer still tells of the files as they were before the word
      if (stateOf(r.placement && !keyless(r.state as SystemState) && r.functions.every((f) => f.state === "ok" || f.state === "forbidden") && !asksKey ? { ...r, placement: undefined } : r) === "ok") {
        close();
        onDone?.({ ...r, placement: undefined });
      } else setNow(r);
    } catch (e) {
      setError(say(e));
    } finally {
      setBusy(false);
    }
  };
  const asksKey = !!it && keyless(stateOf(it));
  const where = address ?? it?.address ?? it?.addresses[0] ?? "";
  const filled = (it?.fields ?? []).every((f) => (values[f.name] ?? "").trim() !== "") && (!it?.own_address || where.trim() !== "");
  return (
    <Dialog open={!!item} onOpenChange={(o) => !o && close()}>
      <DialogContent title={it ? (asksKey ? (links ? t.links.dialogTitle(it.title) : u.dialogTitle(it.title)) : u.agreeTitle) : ""} description={links ? t.links.dialogText : asksKey ? u.dialogText : u.agreeText}>
        {it && (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              if (busy || (asksKey ? !filled : !named)) return;
              void step(() => (asksKey ? actions.enter(it.name, where.trim(), Object.fromEntries(Object.entries(values).map(([k, v]) => [k, v.trim()]))) : actions.agree(it, choices)));
            }}
          >
            {!asksKey && (
              <p className="flex items-start gap-2 text-ui">
                <CircleCheck size={15} className="mt-0.5 shrink-0 text-success" aria-hidden />
                {it.acts_as ? u.worksAs(it.acts_as) : u.works}
              </p>
            )}
            {it.functions.length > 0 && (
              <div className="rounded-[10px] border bg-muted/40 px-3 py-2.5">
                <Functions items={it.functions} />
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
            {!asksKey && it.placement?.replaces && (
              <p className="flex items-start gap-2 text-ui">
                <CircleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
                {u.replaces(it.placement.replaces)}
              </p>
            )}
            {asksKey && (
              <>
                {it.hint?.trim() && (
                  <div>
                    <div className="text-ui font-medium">{u.howKey}</div>
                    <p className="mt-1 whitespace-pre-line text-ui text-muted-foreground">{it.hint.trim()}</p>
                  </div>
                )}
                {it.own_address ? (
                  <Input label={u.address} description={u.addressHint} placeholder="https://" inputMode="url" value={where} onChange={(e) => setAddress(e.target.value)} />
                ) : it.addresses.length > 1 ? (
                  <fieldset className="space-y-1.5">
                    <legend className="text-ui font-medium">{u.address}</legend>
                    {it.addresses.map((a) => (
                      <label key={a} className="flex items-center gap-2 text-ui">
                        <input type="radio" name="address" className="accent-[var(--primary)]" checked={where === a} onChange={() => setAddress(a)} />
                        <span className="[overflow-wrap:anywhere]">{a}</span>
                      </label>
                    ))}
                  </fieldset>
                ) : (
                  where && <p className="text-ui text-muted-foreground [overflow-wrap:anywhere]">{u.goesTo(where)}</p>
                )}
                {it.fields.map((f) => (
                  <Input
                    key={f.name}
                    label={f.label || u.field(f.name)}
                    type={f.secret ? "password" : "text"}
                    autoComplete="off"
                    value={values[f.name] ?? ""}
                    onChange={(e) => setValues((v) => ({ ...v, [f.name]: e.target.value }))}
                  />
                ))}
                <p className="flex items-start gap-2 text-small text-muted-foreground">
                  <CircleAlert size={14} className="mt-0.5 shrink-0" aria-hidden />
                  <span>
                    {links ? t.links.personal : u.personal}
                    {it.shared_with_live && ` ${u.shared}`}
                  </span>
                </p>
              </>
            )}
            {error && (
              <p role="alert" className="text-ui text-destructive [overflow-wrap:anywhere]">
                {error}
              </p>
            )}
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {u.cancel}
                </Button>
              </DialogClose>
              <Button type="submit" disabled={busy || (asksKey ? !filled : !named)}>
                {asksKey ? (
                  <>
                    <KeyRound size={14} /> {busy ? u.checking : u.check}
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
