import { useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { ArrowRight, Check, ChevronDown, KeyRound, Plug, Webhook as WebhookIcon } from "lucide-react";
import { Button } from "../arc/button/button";
import { ConnectDialog, Integrations, type IntegrationActions } from "../agents/Integrations";
import { usePoll } from "../agents/poll";
import { connectWord, stateOf, SystemDialog, systemActionsOf, Systems, wordOf } from "../agents/Systems";
import { Webhooks, webhookActionsOf } from "../agents/Webhooks";
import { Collapse } from "../blocks/Collapse";
import { useT } from "@/i18n";
import { agentSystem, agentWebhooks, ApiError, checkAccess, consentAccess, deleteAccess, previewAccess, putAccess, type Of } from "@/lib/api";
import { openJournal } from "@/lib/nav";
import { draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { connectKey, type Ask, type Asked } from "./asks";

// once the draft is published its connections are the agent's: the card looks there when the draft has it no more
async function ofDraftOrAgent<T>(asked: Asked, read: (of: Of) => Promise<T | undefined>): Promise<{ of: Of; it: T } | null> {
  const places: Of[] = asked.object ? [{ agent: asked.agent, object: asked.object, functions: asked.functions, scenario: asked.scenario }, { agent: asked.agent }] : [{ agent: asked.agent }];
  for (const of of places) {
    try {
      const it = await read(of);
      if (it) return { of, it };
    } catch (e) {
      if (!(e instanceof ApiError) || (e.status !== 404 && e.status !== 422)) throw e;
    }
  }
  return null;
}

// AFTER is how long the core has to give the agent its turn once everything is connected: it does so before it
// answers the form. Past it the person gets the button that asks for one.
const AFTER = 3000;

// ConnectCard is everything one answer asks to connect: a row for each system, over the same record of the core and
// with the same dialogs as the settings tab of an agent. The state is read from the core, never from the call: a card
// of yesterday shows it as it is now. main is the key of the row whose button is the main one of the screen. When the
// last of them is made the core gives the agent its turn; onDone asks for it by a message when it did not.
export function ConnectCard({ asks, answer, fresh, main, onDone }: { asks: Ask[]; answer?: string; fresh: boolean; main?: string; onDone?: (titles: string) => void }) {
  const u = useT().connect;
  const [known, setKnown] = useState<Record<string, { ok: boolean; title: string }>>({});
  const tell = (key: string, ok: boolean, title: string) => {
    setKnown((k) => (k[key]?.ok === ok && k[key].title === title ? k : { ...k, [key]: { ok, title } }));
    // the buttons elsewhere on the screen give way while something is left here
    if (fresh && answer) draft.set((d) => ({ connects: { ...d.connects, [`${answer} ${key}`]: ok } }));
  };
  const made = asks.filter((a) => known[connectKey(a.asked)]?.ok ?? a.ok).length;
  const all = made === asks.length;
  // the agent saw all of it connected when it answered: there is nothing to go on with. With a scenario the place in
  // the draft waited for the word of the owner
  const told = asks.every((a) => a.ok && !a.asked.scenario);
  // an agent that works already goes on by a message alone
  const wait = asks.every((a) => a.asked.object) ? AFTER : 0;
  const [late, setLate] = useState(false);
  useEffect(() => {
    setLate(false);
    if (!all || told || !fresh || !onDone) return;
    const id = window.setTimeout(() => setLate(true), wait);
    return () => window.clearTimeout(id);
  }, [all, told, fresh, !onDone, wait]); // eslint-disable-line react-hooks/exhaustive-deps
  const title = all ? u.allDone : asks.length > 1 ? u.several : u.one;
  return (
    <section aria-label={title} className="my-3 overflow-hidden rounded-xl border bg-card shadow-panel">
      <header className="flex min-h-[46px] items-center gap-3 px-4 py-2.5" role="status">
        <h4 className="min-w-0 flex-1 text-item font-medium">{title}</h4>
        {asks.length > 1 && !all && <span className="shrink-0 text-ui tabular-nums text-muted-foreground">{u.count(made, asks.length)}</span>}
      </header>
      <ul className="divide-y border-t">
        {asks.map((a) => {
          const key = connectKey(a.asked);
          const Row = a.asked.kind === "system" ? SystemRow : AccessRow;
          return <Row key={key} ask={a} fresh={fresh} main={main === key} tell={(ok, title) => tell(key, ok, title)} />;
        })}
      </ul>
      {all && !told && late && onDone && (
        <footer className="flex items-center justify-end border-t px-4 py-2.5">
          <Button size="sm" variant="secondary" onClick={() => onDone(asks.map((a) => known[connectKey(a.asked)]?.title ?? a.asked.name).join(", "))}>
            {u.next} <ArrowRight size={14} aria-hidden />
          </Button>
        </footer>
      )}
    </section>
  );
}

type RowProps = { ask: Ask; fresh: boolean; main: boolean; tell: (ok: boolean, title: string) => void };

function SystemRow({ ask: { asked, note }, fresh, main, tell }: RowProps) {
  const u = useT().systems;
  const { data, error, refresh } = usePoll(() => ofDraftOrAgent(asked, (of) => agentSystem(of, asked.name)), [asked.agent, asked.object, asked.name], { interval: fresh ? 5000 : 30_000 });
  const of = data?.of;
  const it = data?.it;
  const actions = useMemo(() => systemActionsOf(of ?? { agent: asked.agent }, refresh), [of, asked.agent, refresh]);
  const [dialog, setDialog] = useState(false);
  const state = it && stateOf(it);
  useEffect(() => {
    if (it && state) tell(state === "ok", it.title);
  }, [state, it?.title]); // eslint-disable-line react-hooks/exhaustive-deps
  if (!it || !state) return <Unknown name={asked.name} gone={data === null} failed={!!error} />;
  const does = (effect: "read" | "change") => it.functions.filter((f) => f.effect === effect && f.state !== "forbidden").map((f) => f.title);
  const line = [
    [u.reads, does("read")],
    [u.changes, does("change")],
  ].flatMap(([label, fns]) => (fns.length ? [`${label as string}: ${(fns as string[]).join(", ")}`] : []));
  return (
    <Row
      title={it.title}
      line={line.join(". ")}
      ok={state === "ok"}
      state={wordOf(it, u)}
      note={note}
      action={
        state === "ok" || state === "stopped" ? undefined : (
          <Button size="sm" variant={main ? "primary" : "secondary"} onClick={() => setDialog(true)}>
            {it.keyless ? <Plug size={14} aria-hidden /> : <KeyRound size={14} aria-hidden />} {connectWord(it, u)}
          </Button>
        )
      }
    >
      <Systems bare="inside" items={[it]} actions={actions} when={asked.when} />
      <SystemDialog item={dialog ? it : undefined} onClose={() => setDialog(false)} actions={actions} when={asked.when} />
    </Row>
  );
}

function AccessRow({ ask: { asked, note }, fresh, main, tell }: RowProps) {
  const u = useT().integrations;
  const { data, error, refresh } = usePoll(() => ofDraftOrAgent(asked, (of) => previewAccess(of, asked.name)), [asked.agent, asked.object, asked.name], { interval: fresh ? 5000 : 30_000 });
  const of = data?.of;
  const it = data?.it;
  const actions: IntegrationActions = useMemo(() => {
    const again = <T,>(p: Promise<T>) => p.finally(refresh);
    return {
      connect: (i, url, fields, d) => again(putAccess(asked.agent, i, { url, fields, ops_digest: d, object: of?.object })),
      agree: (i, d) => again(consentAccess(asked.agent, i, d, of?.object)),
      disconnect: (i) => again(deleteAccess(asked.agent, i, of?.object)),
      recheck: (i) => again(checkAccess(asked.agent, i, of?.object)),
    };
  }, [asked.agent, of, refresh]);
  const [dialog, setDialog] = useState(false);
  useEffect(() => {
    if (it) tell(it.state === "ok", it.title);
  }, [it?.state, it?.title]); // eslint-disable-line react-hooks/exhaustive-deps
  if (!it) return <Unknown name={asked.name} gone={data === null} failed={!!error} />;
  const keyless = it.state === "no_access" || it.state === "refused";
  return (
    <Row
      title={it.title}
      line={`${u.rightRead}: ${it.rights.map((r) => r.label || r.path).join(", ")}`}
      ok={it.state === "ok"}
      state={u.state[it.state]}
      note={note}
      // what is agreed to is read first: the button of the word stands under it, in the open row
      shown={it.state === "needs_consent"}
      action={
        keyless ? (
          <Button size="sm" variant={main ? "primary" : "secondary"} onClick={() => setDialog(true)}>
            <KeyRound size={14} aria-hidden /> {it.state === "refused" ? u.reconnect : u.connect}
          </Button>
        ) : undefined
      }
    >
      <Integrations bare="inside" main={main} items={[it]} actions={actions} />
      <ConnectDialog item={dialog ? it : null} onClose={() => setDialog(false)} connect={actions.connect} />
    </Row>
  );
}

// Row is one connection: its name, what the agent does there in the words of the installation, and the way to make
// it. The rest – whose key, the check, the way back – opens under it.
function Row({ title, line, ok, state, note, action, shown = false, children }: { title: string; line: string; ok: boolean; state: string; note?: string; action?: ReactNode; shown?: boolean; children: ReactNode }) {
  const u = useT().connect;
  const [asked, setOpen] = useState<boolean>();
  const open = asked ?? shown;
  const id = useId();
  return (
    <li>
      <div className="flex min-h-[62px] items-center gap-3 pr-4 max-sm:flex-wrap max-sm:pb-2.5">
        <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex min-w-0 flex-1 items-center gap-3 py-2.5 pl-4 text-left max-sm:basis-full max-sm:pb-0">
          <span aria-hidden className="grid size-8 shrink-0 place-items-center rounded-lg bg-surface text-ui font-semibold text-muted-foreground">
            {title.slice(0, 1).toUpperCase()}
          </span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-item font-medium">{title}</span>
            {!ok && line && <span className="line-clamp-2 text-ui text-muted-foreground [overflow-wrap:anywhere]">{line}</span>}
          </span>
          {(ok || !action) && (
            <span className={cn("flex shrink-0 items-center gap-1.5 text-ui", ok ? "text-success" : "text-muted-foreground")}>
              {ok && <Check size={14} aria-hidden />}
              {state}
            </span>
          )}
          <ChevronDown size={15} aria-hidden className={cn("shrink-0 text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
        {action && <span className="shrink-0 max-sm:pl-[60px]">{action}</span>}
      </div>
      <Collapse open={open} id={id}>
        <div className="border-t bg-surface/40">
          {/* the words of the agent stand apart from what the core says */}
          {note && <p className="px-4 pt-3.5 text-ui text-muted-foreground [overflow-wrap:anywhere]">{u.says(note)}</p>}
          {children}
        </div>
      </Collapse>
    </li>
  );
}

// Unknown holds the place of the row until the core answers; what the caller may not see is not there for them.
function Unknown({ name, gone, failed }: { name: string; gone: boolean; failed: boolean }) {
  const u = useT().connect;
  return (
    <li className="flex min-h-[62px] items-center gap-3 px-4 text-ui text-muted-foreground" aria-busy={!gone && !failed}>
      <span className="font-medium text-foreground">{name}</span>
      {gone ? u.notYours : failed ? u.failed : ""}
    </li>
  );
}

// HookCard is one address another system sends events to. It holds nothing else up: the event comes when it comes,
// and a system that sends one does not wake the agent, a person does.
export function HookCard({ asked, note, fresh, onDone }: { asked: Asked; note?: string; fresh: boolean; onDone?: () => void }) {
  const u = useT().connect;
  const { data, error, refresh } = usePoll(
    () =>
      ofDraftOrAgent(asked, async (of) => {
        const r = await agentWebhooks(of);
        const w = r.items.find((x) => `${x.connection}/${x.source}` === asked.name);
        return w && { w, modes: r.modes };
      }),
    [asked.agent, asked.object, asked.name],
    { interval: fresh ? 3000 : 30_000 },
  );
  const of = data?.of;
  const actions = useMemo(() => webhookActionsOf(of ?? { agent: asked.agent }, refresh), [of, asked.agent, refresh]);
  const w = data?.it.w;
  return (
    <section aria-label={u.title(asked.name)} className="my-3 overflow-hidden rounded-xl border bg-card shadow-panel">
      <header className="flex items-start gap-3 border-b px-4 py-3">
        <WebhookIcon size={18} className="mt-0.5 shrink-0 text-muted-foreground" aria-hidden />
        <div className="min-w-0 flex-1">
          <h4 className="text-item font-medium">{asked.agent === "draft" ? u.newAgentEvents : u.webhook(asked.agent)}</h4>
          {note && <p className="mt-0.5 text-ui text-muted-foreground [overflow-wrap:anywhere]">{u.says(note)}</p>}
        </div>
      </header>
      {w ? (
        <Webhooks bare items={[w]} modes={data!.it.modes} live={[]} actions={actions} onRun={of?.object ? undefined : (run) => openJournal(asked.agent, undefined, run)} />
      ) : (
        <ul>
          <Unknown name={asked.name} gone={data === null} failed={!!error} />
        </ul>
      )}
      {w?.key && fresh && onDone && (
        <footer className="flex min-h-[53px] flex-wrap items-center gap-x-3 gap-y-2 border-t bg-muted/30 px-4 py-2.5 text-ui text-muted-foreground">
          <span className="min-w-0 flex-1 basis-52">{w.last_event ? u.eventCame : u.waits}</span>
          {w.last_event && (
            <Button size="sm" variant="secondary" onClick={onDone}>
              {u.lookAtEvent}
            </Button>
          )}
        </footer>
      )}
    </section>
  );
}
