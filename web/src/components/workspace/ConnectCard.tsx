import { useMemo } from "react";
import { ArrowRight, Check, Plug, Webhook as WebhookIcon } from "lucide-react";
import { Button } from "../arc/button/button";
import { Integrations, type IntegrationActions } from "../agents/Integrations";
import { usePoll } from "../agents/poll";
import { stateOf, systemActionsOf, Systems } from "../agents/Systems";
import { Webhooks, webhookActionsOf } from "../agents/Webhooks";
import { useT } from "@/i18n";
import { agentSystem, agentWebhooks, ApiError, checkAccess, consentAccess, deleteAccess, previewAccess, putAccess, type Of } from "@/lib/api";
import { openJournal } from "@/lib/nav";

// CONNECT_TOOL is the call a model asks a person to connect something by (026): the core answers it with
// whose connection it is, and the card stands for the call.
export const CONNECT_TOOL = "charter.request_connection";

// functions, scenario and when are of a system the draft need not name yet (030)
export type Asked = { kind: "webhook" | "access" | "system"; name: string; agent: string; object?: string; functions?: string[]; scenario?: string; when?: Record<string, string> };

// askedIn is the connection a call asks for; nothing for a call that looked at the states or failed.
export function askedIn(args: unknown, result: unknown): { asked: Asked; note?: string } | undefined {
  const a = args as { kind?: string; note?: string; functions?: { name: string; when?: string }[] } | undefined;
  const r = (typeof result === "string" ? parse(result) : result) as Partial<Asked> | undefined;
  if (!a?.kind || !r || (r.kind !== "webhook" && r.kind !== "access" && r.kind !== "system") || !r.name || !r.agent) return undefined;
  const bare = (n: string) => (n.startsWith(`${r.name}.`) ? n.slice(r.name!.length + 1) : n);
  const wish = r.kind === "system" && Array.isArray(a.functions) ? a.functions.filter((f) => f?.name) : [];
  const more = wish.length ? { functions: wish.map((f) => bare(f.name)), scenario: r.scenario, when: Object.fromEntries(wish.map((f) => [bare(f.name), f.when ?? ""])) } : {};
  return { asked: { kind: r.kind, name: r.name, agent: r.agent, object: r.object, ...more }, note: a.note };
}

function parse(s: string): unknown {
  try {
    return JSON.parse(s);
  } catch {
    return undefined;
  }
}

// ConnectCard is the form of one connection in the thread: the same row and the same dialogs as on the
// settings tab of an agent, over the same record of the core. The words of the agent stand apart from what the
// core says. The state is read from the core, never from the call: a card of yesterday shows it as it is now.
// onDone says to the agent that the person is through; without it nobody can answer here.
export function ConnectCard({ asked, note, fresh, onDone }: { asked: Asked; note?: string; fresh: boolean; onDone?: () => void }) {
  const u = useT().connect;
  const Icon = asked.kind === "webhook" ? WebhookIcon : Plug;
  return (
    <section aria-label={u.title(asked.name)} className="my-3 overflow-hidden rounded-xl border bg-card shadow-panel">
      <header className="flex items-start gap-3 border-b px-4 py-3">
        <Icon size={18} className="mt-0.5 shrink-0 text-muted-foreground" aria-hidden />
        <div className="min-w-0 flex-1">
          <h4 className="text-[14px] font-medium">{asked.agent === "draft" ? u.newAgent : u[asked.kind](asked.agent)}</h4>
          {note && <p className="mt-0.5 text-[13px] text-muted-foreground [overflow-wrap:anywhere]">{u.says(note)}</p>}
        </div>
      </header>
      {asked.kind === "webhook" ? <Hook asked={asked} fresh={fresh} onDone={onDone} /> : asked.kind === "system" ? <System asked={asked} fresh={fresh} onDone={onDone} /> : <Access asked={asked} fresh={fresh} onDone={onDone} />}
    </section>
  );
}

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

function Hook({ asked, fresh, onDone }: { asked: Asked; fresh: boolean; onDone?: () => void }) {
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
  if (!data) return <Unknown gone={data === null} failed={!!error} />;
  const { w, modes } = data.it;
  const came = !!w.last_event;
  return (
    <>
      <Webhooks bare items={[w]} modes={modes} live={[]} actions={actions} onRun={of?.object ? undefined : (run) => openJournal(asked.agent, undefined, run)} />
      {w.key && fresh && onDone && <Next text={came ? u.eventCame : u.waits} ready={came} onDone={onDone} />}
    </>
  );
}

function Access({ asked, fresh, onDone }: { asked: Asked; fresh: boolean; onDone?: () => void }) {
  const u = useT().connect;
  const { data, error, refresh } = usePoll(() => ofDraftOrAgent(asked, (of) => previewAccess(of, asked.name)), [asked.agent, asked.object, asked.name], {
    interval: fresh ? 5000 : 30_000,
  });
  const of = data?.of;
  const actions: IntegrationActions = useMemo(() => {
    const again = <T,>(p: Promise<T>) => p.finally(refresh);
    return {
      connect: (i, url, fields, d) => again(putAccess(asked.agent, i, { url, fields, ops_digest: d, object: of?.object })),
      agree: (i, d) => again(consentAccess(asked.agent, i, d, of?.object)),
      disconnect: (i) => again(deleteAccess(asked.agent, i, of?.object)),
      recheck: (i) => again(checkAccess(asked.agent, i, of?.object)),
    };
  }, [asked.agent, of, refresh]);
  if (!data) return <Unknown gone={data === null} failed={!!error} />;
  return (
    <>
      <Integrations bare items={[data.it]} actions={actions} />
      {data.it.state === "ok" && fresh && onDone && <Next text={u.connected} ready onDone={onDone} />}
    </>
  );
}

function System({ asked, fresh, onDone }: { asked: Asked; fresh: boolean; onDone?: () => void }) {
  const u = useT().connect;
  const { data, error, refresh } = usePoll(() => ofDraftOrAgent(asked, (of) => agentSystem(of, asked.name)), [asked.agent, asked.object, asked.name], {
    interval: fresh ? 5000 : 30_000,
  });
  const of = data?.of;
  const actions = useMemo(() => systemActionsOf(of ?? { agent: asked.agent }, refresh), [of, asked.agent, refresh]);
  if (!data) return <Unknown gone={data === null} failed={!!error} />;
  return (
    <>
      <Systems bare items={[data.it]} actions={actions} when={asked.when} />
      {stateOf(data.it) === "ok" && fresh && onDone && <Next text={u.allowed} ready onDone={onDone} />}
    </>
  );
}

// Unknown holds the place of the row until the core answers; what the caller may not see is not there for them.
function Unknown({ gone, failed }: { gone: boolean; failed: boolean }) {
  const u = useT().connect;
  return (
    <p className="flex min-h-[62px] items-center px-4 text-[13px] text-muted-foreground" aria-busy={!gone && !failed}>
      {gone ? u.notYours : failed ? u.failed : ""}
    </p>
  );
}

function Next({ text, ready, onDone }: { text: string; ready: boolean; onDone: () => void }) {
  const u = useT().connect;
  return (
    <footer className="flex flex-wrap items-center gap-x-3 gap-y-2 border-t bg-muted/30 px-4 py-2.5 text-[13px]">
      <span className="flex min-w-0 flex-1 basis-52 items-center gap-2 text-muted-foreground">
        {ready && <Check size={15} className="shrink-0 text-success" aria-hidden />}
        {text}
      </span>
      <Button size="sm" variant={ready ? "primary" : "secondary"} onClick={onDone}>
        {u.next} <ArrowRight size={14} />
      </Button>
    </footer>
  );
}
