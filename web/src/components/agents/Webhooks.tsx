import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Check, ChevronDown, CircleAlert, CirclePause, Hourglass, Play, ScrollText, Webhook as WebhookIcon } from "lucide-react";
import { Button } from "../arc/button/button";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Collapse } from "../blocks/Collapse";
import { CopyButton } from "../blocks/CopyButton";
import { formatDateTime, useT } from "@/i18n";
import {
  ApiError,
  clearWebhookEvents,
  deleteWebhookKey,
  putWebhookKey,
  replayWebhookEvent,
  webhookEvents,
  webhookTrials,
  type IssuedKey,
  type Of,
  type TrialResult,
  type WebhookEvent,
  type WebhookItem,
  type WebhookMode,
} from "@/lib/api";
import { cn } from "@/lib/utils";

// What the section does with the core: each returns when the core answered; a refusal comes back by its code.
export type WebhookActions = {
  issue: (w: WebhookItem, mode: WebhookMode, secret?: string) => Promise<IssuedKey>;
  revoke: (w: WebhookItem) => Promise<void>;
  events: (w: WebhookItem) => Promise<WebhookEvent[]>;
  replay: (w: WebhookItem, event: string) => Promise<void>;
  clear: (w: WebhookItem) => Promise<void>;
  // what the draft would do on an event; an agent that is published has runs instead
  trials: (w: WebhookItem, event: string) => Promise<TrialResult[]>;
};

// webhookActionsOf are the actions on the webhooks of an agent or of a draft, one for the tab of settings and
// for the card in the chat; again looks at the webhooks after each that changes something.
export function webhookActionsOf(of: Of, again: () => void): WebhookActions {
  const then = <T,>(p: Promise<T>) => p.finally(again);
  return {
    issue: (w, mode, secret) => then(putWebhookKey(of, w, mode, secret)),
    revoke: (w) => then(deleteWebhookKey(of, w)),
    events: (w) => webhookEvents(of, w),
    replay: (w, id) => then(replayWebhookEvent(of, w, id)),
    clear: (w) => then(clearWebhookEvents(of, w)),
    trials: (w, id) => webhookTrials(of, w, id),
  };
}

// An event came to a source that says nothing yet of how to read it: no failure, the next step of connecting.
const unread = (w: WebhookItem) => w.state === "rejected" && !w.event && w.last_event?.reason !== "not_json";

const keyOf = (w: { connection: string; source: string }) => `${w.connection}/${w.source}`;

// Webhooks are the addresses other systems send events of an agent to (026): a row for each source with
// what happens there, the key given in a dialog, the last events under the row. live names the
// connections that act for real: an event run again there acts too.
export function Webhooks({
  items,
  modes,
  live,
  actions,
  onRun,
  bare,
}: {
  // the rows alone, without the title: the card in the chat has its own
  bare?: boolean;
  items: WebhookItem[];
  modes: WebhookMode[];
  live: string[];
  actions: WebhookActions;
  onRun?: (run: string) => void;
}) {
  const u = useT().webhooks;
  const [open, setOpen] = useState<string>();
  const [asked, setAsked] = useState<string>(); // the webhook of the dialog, kept while it closes
  const [dialog, setDialog] = useState(false);
  if (!items.length) return null;
  const several = new Set(items.map((w) => w.connection)).size > 1;
  const current = items.find((w) => keyOf(w) === asked);
  const connect = (w: WebhookItem) => {
    setAsked(keyOf(w));
    setDialog(true);
  };
  return (
    <section className="space-y-3">
      {!bare && (
        <div>
          <h3 className="text-[15px] font-semibold">{u.title}</h3>
          <p className="mt-0.5 text-[13px] text-muted-foreground">{u.intro}</p>
        </div>
      )}
      <ul className={cn("divide-y overflow-hidden", !bare && "rounded-xl border bg-card shadow-panel")}>
        {items.map((w) => (
          <Row
            key={keyOf(w)}
            w={w}
            name={several ? keyOf(w) : w.source}
            live={live.includes(w.connection)}
            open={open === keyOf(w) && !!w.key}
            onToggle={() => setOpen((o) => (o === keyOf(w) ? undefined : keyOf(w)))}
            onConnect={() => connect(w)}
            actions={actions}
            onRun={onRun}
          />
        ))}
      </ul>
      <ConnectDialog item={current} open={dialog} modes={modes} issue={actions.issue} onClose={() => setDialog(false)} />
    </section>
  );
}

function StateMark({ state, fresh }: { state: WebhookItem["state"]; fresh: boolean }) {
  if (fresh) return <Check size={15} className="text-success" aria-hidden />;
  switch (state) {
    case "ok":
      return <Check size={15} className="text-success" aria-hidden />;
    case "waiting":
      return <Hourglass size={14} className="text-muted-foreground" aria-hidden />;
    case "held":
      return <CirclePause size={15} className="text-warning" aria-hidden />;
    default:
      return <CircleAlert size={15} className="text-warning" aria-hidden />;
  }
}

function Row({
  w,
  name,
  live,
  open,
  onToggle,
  onConnect,
  actions,
  onRun,
}: {
  w: WebhookItem;
  name: string;
  live: boolean;
  open: boolean;
  onToggle: () => void;
  onConnect: () => void;
  actions: WebhookActions;
  onRun?: (run: string) => void;
}) {
  const u = useT().webhooks;
  const id = useId();
  const last = w.last_event;
  const state = unread(w) ? u.unread : u.state[w.state];
  const line = !w.key
    ? u.idle
    : w.state === "unused"
      ? u.unused
      : last
        ? [u.lastEvent(formatDateTime(last.at)), last.sender].filter(Boolean).join(" · ")
        : u.waitingLine;
  return (
    <li>
      <div className="flex min-h-[62px] items-center gap-3 px-4 py-2.5">
        <WebhookIcon size={18} className="shrink-0 text-muted-foreground" aria-hidden />
        <div className="min-w-0 flex-1">
          <div className="truncate text-[14px] font-medium">{name}</div>
          {/* on a phone the state is under the name: next to it there is no room for both */}
          <p className="text-[12px] text-muted-foreground sm:truncate">
            {w.key && <span className="sm:hidden">{state}. </span>}
            {line}
          </p>
        </div>
        {w.key ? (
          <button
            type="button"
            aria-label={state}
            aria-expanded={open}
            aria-controls={id}
            onClick={onToggle}
            className="-mr-2 flex h-9 shrink-0 items-center gap-2 rounded-md px-2 text-[13px] text-muted-foreground transition-colors hover:bg-surface hover:text-foreground"
          >
            <StateMark state={w.state} fresh={unread(w)} />
            <span className="hidden sm:inline">{state}</span>
            <ChevronDown size={14} className={cn("transition-transform", open && "rotate-180")} aria-hidden />
          </button>
        ) : (
          <Button size="sm" variant="secondary" onClick={onConnect}>
            {u.connect}
          </Button>
        )}
      </div>
      <Collapse open={open} id={id}>
        {open && <Details w={w} live={live} onConnect={onConnect} actions={actions} onRun={onRun} />}
      </Collapse>
    </li>
  );
}

function Details({
  w,
  live,
  onConnect,
  actions,
  onRun,
}: {
  w: WebhookItem;
  live: boolean;
  onConnect: () => void;
  actions: WebhookActions;
  onRun?: (run: string) => void;
}) {
  const u = useT().webhooks;
  const [events, setEvents] = useState<WebhookEvent[]>();
  const [failed, setFailed] = useState<string>();
  const [asked, setAsked] = useState(0);
  // the list follows the last event the poll of the webhooks saw, and what the person did here
  const mark = `${w.last_event?.id ?? ""} ${w.last_event?.outcome ?? ""} ${w.last_event?.runs.length ?? 0}`;
  const read = useRef(actions.events);
  read.current = actions.events;
  useEffect(() => {
    let on = true;
    read.current(w).then(
      (list) => on && setEvents(list),
      () => on && setEvents((e) => e ?? []),
    );
    return () => {
      on = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mark, asked]);
  const act = async (f: () => Promise<void>) => {
    setFailed(undefined);
    try {
      await f();
      setAsked((n) => n + 1);
    } catch (e) {
      setFailed(e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e));
    }
  };
  const key = w.key!;
  const refused = w.last_refused_at && (!key.last_used_at || w.last_refused_at > key.last_used_at) ? w.last_refused_at : undefined;
  return (
    <div className="space-y-4 border-t bg-muted/30 px-4 py-4">
      <div className="space-y-1.5 text-[13px]">
        {w.url ? <Field label={u.address} value={w.url} /> : <p className="text-muted-foreground">{u.addressSecret}</p>}
        <p className="text-muted-foreground">
          {u.keyLine(u.mode[key.mode].label, key.set_by ?? "", formatDateTime(key.set_at))}
        </p>
      </div>
      {unread(w) && <p className="text-[13px]">{u.unreadText}</p>}
      {w.state === "rejected" && w.event && <p className="text-[13px]">{u.readNow}</p>}
      {(refused || w.dropped_at || w.warnings.length > 0) && (
        <ul className="space-y-1 text-[12px] text-warning">
          {refused && <li>{u.refused(formatDateTime(refused))}</li>}
          {w.dropped_at && <li>{u.dropped(formatDateTime(w.dropped_at))}</li>}
          {w.warnings.map((x) => u.warning[x] && <li key={x}>{u.warning[x]}</li>)}
        </ul>
      )}
      {events && events.length > 0 && (
        <ul className="divide-y rounded-lg border bg-card">
          {events.map((ev) => (
            <EventRow key={ev.id} ev={ev} live={live} fresh={!w.event} onRun={onRun} replay={() => act(() => actions.replay(w, ev.id))} trials={() => actions.trials(w, ev.id)} />
          ))}
        </ul>
      )}
      {events?.length === 0 && <p className="text-[13px] text-muted-foreground">{u.noEvents}</p>}
      {failed && <p className="text-[12px] text-destructive">{failed}</p>}
      <div className="flex flex-wrap gap-2">
        <Button size="sm" variant="secondary" onClick={onConnect}>
          {u.newKey}
        </Button>
        <Sure label={u.revoke} sure={u.revokeSure} onSure={() => act(() => actions.revoke(w))} />
        {events?.some((e) => e.has_body) && <Sure label={u.clear} sure={u.clearSure} onSure={() => act(() => actions.clear(w))} />}
      </div>
    </div>
  );
}

// Sure asks in place: the first click names what happens, the second does it; looking away takes it back.
function Sure({ label, sure, onSure, icon }: { label: string; sure: string; onSure: () => Promise<void>; icon?: ReactNode }) {
  const [asked, setAsked] = useState(false);
  const [busy, setBusy] = useState(false);
  return (
    <Button
      size="sm"
      variant={asked ? "danger" : "ghost"}
      disabled={busy}
      onBlur={() => setAsked(false)}
      onClick={() => {
        if (!asked) return setAsked(true);
        setAsked(false);
        setBusy(true);
        void onSure().finally(() => setBusy(false));
      }}
    >
      {icon}
      {asked ? sure : label}
    </Button>
  );
}

function EventRow({
  ev,
  fresh,
  live,
  replay,
  trials,
  onRun,
}: {
  ev: WebhookEvent;
  // the source does not say yet how to read an event
  fresh: boolean;
  live: boolean;
  replay: () => Promise<void>;
  trials: () => Promise<TrialResult[]>;
  onRun?: (run: string) => void;
}) {
  const [tried, setTried] = useState(false);
  const u = useT().webhooks;
  const [busy, setBusy] = useState(false);
  const again = async () => {
    setBusy(true);
    await replay().finally(() => setBusy(false));
  };
  // of a field not found the core says "field: path why": the field goes into the words, the path under them
  const [field, rest] = ev.reason === "missing_field" ? [ev.detail?.split(": ")[0], ev.detail?.split(": ")[1]?.split(" ")[0]] : [undefined, ev.detail];
  const early = fresh && ev.outcome === "rejected" && ev.reason !== "not_json";
  const why = field ? u.missingField(field) : ev.reason ? (u.reason[ev.reason] ?? ev.reason) : "";
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-[13px]">
      <span className="w-[132px] shrink-0 whitespace-nowrap tabular-nums text-muted-foreground">{formatDateTime(ev.at)}</span>
      <span className="order-3 min-w-0 basis-full sm:order-none sm:flex-1 sm:basis-0">
        <span className="flex flex-wrap items-baseline gap-x-2">
          {ev.object_key && <span className="font-medium">{ev.object_key}</span>}
          <span className={!early && (ev.outcome === "rejected" || ev.outcome === "held") ? "text-warning" : "text-muted-foreground"}>
            {early ? u.unreadEvent : u.outcome[ev.outcome]}
            {!early && why && `: ${why}`}
          </span>
        </span>
        {ev.reason === "not_json" && <span className="block text-[12px] text-muted-foreground">{u.notJsonHint}</span>}
        {rest && (
          <details className="text-[12px] text-muted-foreground">
            <summary className="cursor-pointer select-none">{u.details}</summary>
            <span className="block break-words font-mono">{rest}</span>
          </details>
        )}
      </span>
      <span className="ml-auto flex h-8 shrink-0 items-center gap-1">
        {!!ev.trials?.length && (
          <Button size="sm" variant="ghost" aria-expanded={tried} onClick={() => setTried(!tried)}>
            {u.trial}
          </Button>
        )}
        {onRun &&
          ev.runs.map((r) => (
            <Button key={r} size="sm" variant="ghost" onClick={() => onRun(r)}>
              <ScrollText size={14} /> {u.openRun}
            </Button>
          ))}
        {ev.has_body &&
          ["rejected", "held", "trial", "sample"].includes(ev.outcome) &&
          !early &&
          ev.reason !== "not_json" &&
          (live ? (
            <Sure label={u.replay} sure={u.replaySure} onSure={again} icon={<Play size={13} />} />
          ) : (
            <Button size="sm" variant="ghost" disabled={busy} onClick={() => void again()}>
              <Play size={13} /> {u.replay}
            </Button>
          ))}
      </span>
      {tried && <Tried read={trials} />}
    </li>
  );
}

// Tried is what the draft would do on an event: asked again until the trial ends.
function Tried({ read }: { read: () => Promise<TrialResult[]> }) {
  const u = useT().webhooks;
  const [list, setList] = useState<TrialResult[]>();
  const [turn, setTurn] = useState(0);
  const ask = useRef(read);
  ask.current = read;
  const going = !list || list.some((r) => r.state === "queued" || r.state === "running");
  useEffect(() => {
    if (!going) return;
    let on = true;
    const t = window.setTimeout(
      () =>
        ask.current().then(
          (r) => on && (setList(r), setTurn((n) => n + 1)),
          () => on && setList([]),
        ),
      turn ? 1500 : 0,
    );
    return () => {
      on = false;
      window.clearTimeout(t);
    };
  }, [turn, going]);
  return (
    <div className="order-4 basis-full space-y-2 rounded-md bg-muted/50 px-3 py-2 text-[13px]" aria-busy={going}>
      {going && <p className="text-muted-foreground">{u.trying}</p>}
      {list?.length === 0 && <p className="text-muted-foreground">{u.trialGone}</p>}
      {!going &&
        list?.map((r) => (
          <div key={r.id} className="space-y-1.5">
            {r.state === "failed" && (
              <p className="text-warning">
                {u.trialFailed}
                {r.detail && `: ${r.detail}`}
              </p>
            )}
            {r.result?.problem && <p className="text-warning">{u.trialProblem(r.result.problem)}</p>}
            {r.answer && <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{r.answer}</p>}
            {r.result?.action && <p className="text-muted-foreground [overflow-wrap:anywhere]">{u.trialAction(JSON.stringify(r.result.action_args ?? {}))}</p>}
          </div>
        ))}
    </div>
  );
}

// Field is a value to take to another system: whole on the clipboard, cut on the screen.
function Field({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <div className="text-[12px] text-muted-foreground">{label}</div>
      <div className="mt-1 flex h-9 items-center gap-1 rounded-md border bg-card pl-3 pr-1">
        <code className="min-w-0 flex-1 truncate font-mono text-[12px]">{value}</code>
        <CopyButton text={value} label={label} small />
      </div>
    </div>
  );
}

// ConnectDialog gives a key in two steps: how the system proves itself, then what to copy to it. The key
// is on the screen until the dialog closes and nowhere after.
function ConnectDialog({
  item,
  open,
  modes,
  issue,
  onClose,
}: {
  item?: WebhookItem;
  open: boolean;
  modes: WebhookMode[];
  issue: WebhookActions["issue"];
  onClose: () => void;
}) {
  const u = useT().webhooks;
  const [mode, setMode] = useState<WebhookMode>("header");
  const [secret, setSecret] = useState("");
  const [issued, setIssued] = useState<IssuedKey>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  useEffect(() => {
    if (!open) return;
    setMode("header");
    setSecret("");
    setIssued(undefined);
    setError(undefined);
  }, [open]);
  if (!item) return null;
  const submit = async () => {
    setBusy(true);
    setError(undefined);
    try {
      setIssued(await issue(item, mode, mode === "signature" && secret ? secret : undefined));
    } catch (e) {
      setError(e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e));
    } finally {
      setBusy(false);
    }
  };
  const fields = item.event ? Object.keys(item.event.input) : [];
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={issued ? u.copyTitle : u.dialogTitle(item.source)} description={issued ? u.copyText : u.dialogText}>
        {issued ? (
          <div className="space-y-4">
            <Field label={u.address} value={issued.url} />
            {issued.key && issued.mode === "header" && (
              <>
                <Field label={u.headerName} value="Authorization" />
                <Field label={u.headerValue} value={`Bearer ${issued.key}`} />
              </>
            )}
            {issued.key && issued.mode === "signature" && <Field label={u.secret} value={issued.key} />}
            {item.event ? (
              <p className="text-[13px] text-muted-foreground">{u.takes(fields.join(", "))}</p>
            ) : (
              <Field label={u.body} value={sample(item.input_schema)} />
            )}
            <div className="flex justify-end pt-1">
              <Button onClick={onClose}>{u.done}</Button>
            </div>
          </div>
        ) : (
          <div className="space-y-4">
            <SegmentedControl
              fullWidth
              label={u.how}
              value={mode}
              onValueChange={(v) => setMode(v as WebhookMode)}
              options={modes.map((m) => ({ value: m, label: u.mode[m].label }))}
            />
            <p className="min-h-[60px] text-[13px] sm:min-h-[40px] text-muted-foreground">{u.mode[mode].text}</p>
            {mode === "signature" && (
              <Input label={u.ownSecret} description={u.ownSecretHint} type="password" autoComplete="off" value={secret} onChange={(e) => setSecret(e.target.value)} />
            )}
            {item.key && <p className="text-[13px] text-warning">{u.replaces}</p>}
            {error && <p className="text-[13px] text-destructive">{error}</p>}
            <div className="flex justify-end gap-2 pt-1">
              <Button variant="ghost" onClick={onClose}>
                {u.cancel}
              </Button>
              <Button disabled={busy} onClick={() => void submit()}>
                {u.create}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

// sample is a body the agent takes as it is, from the schema of its input: names with a place for a value.
function sample(schema: unknown): string {
  const s = (schema ?? {}) as { properties?: Record<string, { type?: string | string[]; enum?: unknown[] }>; required?: string[] };
  const props = s.properties ?? {};
  const names = s.required?.length ? s.required : Object.keys(props);
  const value = (n: string) => {
    const p = props[n] ?? {};
    if (p.enum?.length) return p.enum[0];
    const type = Array.isArray(p.type) ? p.type[0] : p.type;
    return type === "number" || type === "integer" ? 0 : type === "boolean" ? false : type === "array" ? [] : type === "object" ? {} : `<${n}>`;
  };
  return JSON.stringify(Object.fromEntries(names.map((n) => [n, value(n)])));
}
