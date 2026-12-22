import { useEffect, useRef, useState } from "react";
import { CircleAlert, GitBranch } from "lucide-react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { Switch } from "../arc/switch/switch";
import type { Connection } from "./topo-data";
import { useT } from "@/i18n";
import { ApiError, type AgentSettings, type SettingChange, type SettingsConnection, type SettingsPlan } from "@/lib/api";
import { cn } from "@/lib/utils";

// What the section does with the core: each returns when the core answered.
export type SettingsActions = {
  preview: (base: string, changes: SettingChange[]) => Promise<SettingsPlan>;
  save: (base: string, changes: SettingChange[], digest: string) => Promise<{ version: string | null; problem: { code: string; message: string } | null }>;
  sendCode: (channel: string) => Promise<string>;
  confirm: (channel: string, code: string) => Promise<void>;
};

type Asked = { kind: "on" | "off" | "channel"; connection: string };

// Modes are the connections of an agent with the switch between the shadow and the live mode, and the
// channel of the shadow (026). A setting lives in the package: every change is shown first as the core
// would make it – the lines, the number of the version, what starts to run – and saved after that.
export function Modes({ settings, off, actions }: { settings: AgentSettings; off: Connection[]; actions: SettingsActions }) {
  const u = useT().settings;
  const [asked, setAsked] = useState<Asked>(); // kept while the dialog closes
  const [open, setOpen] = useState(false);
  const ask = (a: Asked) => {
    setAsked(a);
    setOpen(true);
  };
  if (!settings.connections.length) return null;
  return (
    <section className="space-y-3">
      <div>
        <h3 className="text-[15px] font-semibold">{u.title}</h3>
        <p className="mt-0.5 text-[13px] text-muted-foreground">{u.intro}</p>
      </div>
      {settings.editable && (
        <p className="flex items-start gap-2 text-[13px] text-muted-foreground">
          <GitBranch size={15} className="mt-0.5 shrink-0" aria-hidden /> {u.editable[settings.editable.code] ?? settings.editable.message}
        </p>
      )}
      <ul className="divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
        {settings.connections.map((c) => (
          <Row key={c.name} c={c} latest={settings.version} off={off.find((x) => x.name === c.name)?.off} onAsk={(kind) => ask({ kind, connection: c.name })} />
        ))}
      </ul>
      <ChangeDialog
        asked={asked}
        open={open}
        base={settings.version}
        current={settings.connections.find((c) => c.name === asked?.connection)}
        actions={actions}
        onClose={() => setOpen(false)}
      />
    </section>
  );
}

// ShadowPlace asks where the answers of an agent in shadow go, when nobody has said it: without a channel they
// stay in the journal and the agent looks silent. It stands where the person is, and opens the same dialog.
export function ShadowPlace({ settings, name, actions, onLater }: { settings: AgentSettings; name: string; actions: SettingsActions; onLater: () => void }) {
  const u = useT().settings;
  const [open, setOpen] = useState(false);
  const c = silentIn(settings);
  // kept while the dialog closes
  const [last, setLast] = useState(c);
  if (c && c !== last) setLast(c);
  const [asked, setAsked] = useState<Asked>();
  if (!last) return null;
  return (
    <>
      {c && (
        <section aria-label={u.silentTitle(name)} className="mx-auto mb-4 flex w-full max-w-[680px] flex-wrap items-center gap-x-3 gap-y-2 rounded-xl border bg-card px-4 py-3 shadow-[var(--elevation-raised)]">
          <div className="min-w-0 flex-1 basis-64">
            <h3 className="text-[14px] font-medium [overflow-wrap:anywhere]">{u.silentTitle(name)}</h3>
            <p className="mt-0.5 text-[13px] text-muted-foreground">{u.silentText}</p>
          </div>
          <div className="flex shrink-0 gap-1.5">
            <Button size="sm" variant="ghost" onClick={onLater}>
              {u.later}
            </Button>
            <Button
              size="sm"
              onClick={() => {
                setAsked({ kind: "channel", connection: c.name });
                setOpen(true);
              }}
            >
              {u.choose}
            </Button>
          </div>
        </section>
      )}
      <ChangeDialog asked={asked} open={open} base={settings.version} current={last} actions={actions} onClose={() => setOpen(false)} />
    </>
  );
}

// silentIn is a connection in shadow that something but a person starts and whose answers nobody gets.
export const silentIn = (s: AgentSettings) =>
  s.connections.find((c) => c.effective !== "active" && c.effective !== "paused" && !c.shadow_channel && !!c.surface && ((c.surface.schedules?.length ?? 0) > 0 || !!c.surface.sources?.some((x) => !["web", "chat", "call"].includes(x.kind))));

function Row({ c, latest, off, onAsk }: { c: SettingsConnection; latest: string; off?: Connection["off"]; onAsk: (kind: Asked["kind"]) => void }) {
  const t = useT();
  const u = t.settings;
  const live = c.effective === "active";
  const waits = c.pending.filter((f) => f !== "mode");
  const paused = c.effective === "paused";
  const place = c.shadow_channel;
  return (
    <li className="px-4 py-3">
      <div className="flex min-h-[38px] items-center gap-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="truncate text-[14px] font-medium">{c.name}</span>
            <Badge size="sm" tone={live ? "success" : "neutral"}>
              {paused ? u.paused : live ? t.agentsView.modes.live : t.agentsView.modes.shadow}
            </Badge>
            {off && (
              <Badge size="sm" tone="neutral" dot>
                {t.agentsView.states[off.state.startsWith("paused_") ? "paused" : "stopped"]}
              </Badge>
            )}
          </div>
          <p className="mt-0.5 text-[12px] text-muted-foreground">{paused ? u.pausedText : live ? u.liveText : c.off_by_owner ? u.offText : u.shadowText}</p>
        </div>
        <Switch aria-label={u.switch(c.name)} checked={live} disabled={paused} onCheckedChange={(on) => onAsk(on ? "on" : "off")} />
      </div>
      {waits.length > 0 && (
        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg bg-muted/50 px-3 py-2 text-[13px]">
          <span className="min-w-0 flex-1 basis-52">{u.waits(latest, c.version ?? "", waits.map((f) => u.takes[f] ?? f).join(", "))}</span>
          <Button size="sm" variant="secondary" onClick={() => onAsk("on")}>
            {u.look}
          </Button>
        </div>
      )}
      {!paused && (
        <div className="mt-2 flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-muted-foreground">
          <span>{u.place}</span>
          {place ? <code className="max-w-full truncate font-mono text-[12px] text-foreground">{place.value}</code> : <span className={live ? undefined : "text-warning"}>{u.noPlace}</span>}
          {place && !place.allowed && <span className="text-warning">{u.notAllowed}</span>}
          <button type="button" onClick={() => onAsk("channel")} className="h-8 rounded-md font-medium text-foreground underline-offset-2 hover:underline">
            {place ? u.change : u.choose}
          </button>
        </div>
      )}
    </li>
  );
}

// ChangeDialog shows what the core would do and does it. The channel is asked first, and proved by a code
// when nobody gave the agent the right to write there.
function ChangeDialog({
  asked,
  open,
  base,
  current,
  actions,
  onClose,
}: {
  asked?: Asked;
  open: boolean;
  base: string;
  current?: SettingsConnection;
  actions: SettingsActions;
  onClose: () => void;
}) {
  const u = useT().settings;
  const [plan, setPlan] = useState<SettingsPlan>();
  const [step, setStep] = useState<"channel" | "code" | "plan">("plan");
  const [channel, setChannel] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [stopped, setStopped] = useState<string>(); // turned off, but the package was not changed: why
  const say = (e: unknown) => setError(e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e));
  const changes = (ch = channel): SettingChange[] =>
    !asked ? [] : asked.kind === "channel" ? [{ connection: asked.connection, field: "channels.shadow", value: ch }] : [{ connection: asked.connection, field: "status", value: asked.kind === "on" ? "active" : "shadow" }];
  const turn = useRef(0); // an answer for a dialog closed meanwhile is dropped
  // the base is the version the dialog was opened on: another one published meanwhile is a refusal, not a silent change
  const at = useRef(base);
  const doing = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(undefined);
    await f().catch(say);
    setBusy(false);
  };
  const look = async (ch?: string) => {
    const mine = turn.current;
    const p = await actions.preview(at.current, changes(ch));
    if (mine !== turn.current) return;
    if (p.problem?.code === "not_confirmed") {
      await actions.sendCode(ch ?? channel);
      if (mine === turn.current) setStep("code");
      return;
    }
    setPlan(p);
    setStep("plan");
  };
  // the bot opens the direct messages and sends the code there: nobody has to look for the id of a channel
  const direct = async () => {
    const mine = turn.current;
    const ch = await actions.sendCode("@me");
    if (mine !== turn.current) return;
    setChannel(ch);
    setStep("code");
  };
  useEffect(() => {
    turn.current++;
    if (!open || !asked) return;
    at.current = base;
    setPlan(undefined);
    setCode("");
    setError(undefined);
    setStopped(undefined);
    setChannel(asked.kind === "channel" ? (current?.shadow_channel?.value ?? "") : "");
    setStep(asked.kind === "channel" ? "channel" : "plan");
    if (asked.kind !== "channel") void doing(() => look());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, asked]);
  if (!asked) return null;
  const save = () =>
    doing(async () => {
      const r = await actions.save(at.current, changes(), plan?.digest ?? "");
      if (r.problem) setStopped(u.error[r.problem.code] ?? r.problem.message);
      else onClose();
    });
  const problem = plan?.problem;
  // turning off works whatever is wrong with the package
  const can = asked.kind === "off" || (!!plan && !problem);
  const git = problem?.code === "source_git" || problem?.code === "no_files" || problem?.code === "edit_unsupported";
  const title = stopped ? u.stopped : step === "code" ? u.codeTitle : u.dialog[asked.kind].title(asked.connection);
  const text = stopped ? stopped : step === "code" ? u.codeText(channel) : u.dialog[asked.kind].text;
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={title} description={text}>
        {stopped ? (
          <div className="flex justify-end pt-1">
            <Button onClick={onClose}>{u.done}</Button>
          </div>
        ) : step === "channel" ? (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              void doing(() => look(channel.trim()));
            }}
          >
            <Button type="button" variant="secondary" disabled={busy} onClick={() => void doing(direct)}>
              {u.toMe}
            </Button>
            <Input label={u.channel} description={u.channelHint} autoComplete="off" value={channel} onChange={(e) => setChannel(e.target.value)} />
            <Failure text={error} />
            <Buttons busy={busy} label={u.next} disabled={!channel.trim() || channel.trim() === current?.shadow_channel?.value} onClose={onClose} />
          </form>
        ) : step === "code" ? (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              void doing(async () => {
                await actions.confirm(channel.trim(), code.trim());
                await look();
              });
            }}
          >
            <Input label={u.code} inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ""))} />
            <Failure text={error} />
            <Buttons busy={busy} label={u.next} disabled={code.length !== 6} onClose={onClose} />
          </form>
        ) : (
          <div className="space-y-4">
            <div className="min-h-[132px] space-y-3" aria-busy={!plan && !error}>
              {plan && <Plan plan={plan} kind={asked.kind} git={git} />}
            </div>
            <Failure text={error} />
            <div className="flex justify-end gap-2 pt-1">
              <Button variant="ghost" onClick={onClose}>
                {can ? u.cancel : u.done}
              </Button>
              {(can || !plan) && (
                <Button variant={asked.kind === "off" ? "danger" : "primary"} disabled={busy || !can} onClick={() => void save()}>
                  {asked.kind === "off" ? u.turnOff : asked.kind === "on" ? u.turnOn : u.save}
                </Button>
              )}
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

function Buttons({ busy, label, disabled, onClose }: { busy: boolean; label: string; disabled: boolean; onClose: () => void }) {
  const u = useT().settings;
  return (
    <div className="flex justify-end gap-2 pt-1">
      <Button type="button" variant="ghost" onClick={onClose}>
        {u.cancel}
      </Button>
      <Button type="submit" disabled={busy || disabled}>
        {label}
      </Button>
    </div>
  );
}

function Failure({ text }: { text?: string }) {
  return text ? (
    <p role="alert" className="text-[13px] text-destructive">
      {text}
    </p>
  ) : null;
}

function Plan({ plan, kind, git }: { plan: SettingsPlan; kind: Asked["kind"]; git: boolean }) {
  const u = useT().settings;
  const problem = plan.problem;
  const takes = plan.effects.flatMap((e) => e.takes);
  return (
    <>
      {problem && (
        <p className={cn("flex items-start gap-2 text-[13px]", kind === "off" ? "text-muted-foreground" : "text-warning")}>
          <CircleAlert size={15} className="mt-0.5 shrink-0" aria-hidden />
          <span>
            {kind === "off" && `${u.offAnyway} `}
            {u.error[problem.code] ?? problem.message}
          </span>
        </p>
      )}
      {plan.needs.length > 0 && (
        <ul className="divide-y rounded-lg border text-[13px]">
          {plan.needs.map((n) => (
            <li key={`${n.connection} ${n.kind} ${n.name}`} className="px-3 py-2">
              <div>
                {u.need[n.kind] ?? n.kind} <code className="break-all font-mono text-[12px]">{n.name}</code>
              </div>
              <div className="text-[12px] text-muted-foreground">{u.who[n.kind] ?? u.who.other}</div>
            </li>
          ))}
        </ul>
      )}
      {plan.files.length > 0 && (!problem || git) && (
        <div className="space-y-2">
          <p className="text-[13px]">{plan.version && !problem ? u.newVersion(plan.version) : u.byHand}</p>
          <ul className="overflow-hidden rounded-lg border bg-muted/30">
            {plan.files.map((f) => (
              <li key={`${f.path}:${f.line}`} className="border-b px-3 py-2 font-mono text-[12px] last:border-b-0">
                <div className="truncate text-muted-foreground">
                  {f.path}
                  {f.line > 0 && `:${f.line}`}
                </div>
                {f.before != null && (
                  <div className="overflow-x-auto whitespace-pre text-destructive">
                    <span aria-label={u.was}>– </span>
                    {f.before.trim()}
                  </div>
                )}
                {f.after.split("\n").map((l) => (
                  <div key={l} className="overflow-x-auto whitespace-pre text-success">
                    <span aria-label={u.becomes}>+ </span>
                    {l.trim()}
                  </div>
                ))}
              </li>
            ))}
          </ul>
        </div>
      )}
      {!problem && plan.files.length === 0 && <p className="text-[13px] text-muted-foreground">{u.noVersion}</p>}
      {!problem && takes.length > 0 && <p className="text-[13px]">{u.takesLine(takes.map((f) => u.takes[f] ?? f).join(", "))}</p>}
      {!problem &&
        plan.warnings.map((w) => (
          <p key={w} className="text-[12px] text-warning">
            {w}
          </p>
        ))}
    </>
  );
}
