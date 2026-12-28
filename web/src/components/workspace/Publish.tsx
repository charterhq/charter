import { ChevronDown } from "lucide-react";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button } from "../arc/button/button";
import { Input } from "../arc/input/input";
import { Collapse } from "../blocks/Collapse";
import { locale, useT, type Messages } from "@/i18n";
import { ApiError, confirmPlace, lookPlace, sendPlaceCode, type PlaceAsked, type PublishPlace, type PublishSummary, type Wait } from "@/lib/api";
import { whenOf } from "@/lib/cron";
import { startTransition, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";

// What a publication does, in the words of people (spec 032): when the agent starts, what it reads and changes, where
// its answers go while it is in shadow. The names the package has for it stand beside, small; the rest is folded.

// whenWords says a timetable in words; undefined when words would not say it exactly.
function whenWords(cron: string, t: Messages): string | undefined {
  const w = whenOf(cron);
  const u = t.publish.when;
  if (!w) return;
  if (w.kind === "minutes") return u.minutes(w.every);
  if (w.kind === "hours") return u.hours(w.every, String(w.minute).padStart(2, "0"));
  const at = w.times.join(", ");
  if (w.kind === "month") return u.month(w.day, at);
  if (!w.days) return u.daily(at);
  if (w.days.join() === "1,2,3,4,5") return u.workdays(at);
  // 4 January 1970 was a Sunday
  const name = new Intl.DateTimeFormat(locale(), { weekday: w.days.length > 1 ? "short" : "long", timeZone: "UTC" });
  return u.weekly([...w.days].sort((a, b) => ((a + 6) % 7) - ((b + 6) % 7)).map((d) => name.format(new Date(Date.UTC(1970, 0, 4 + d)))).join(", "), at);
}

const Tech = ({ children }: { children: ReactNode }) => <code className="font-mono text-small text-faint [overflow-wrap:anywhere]">{children}</code>;

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-1 gap-0.5 sm:grid-cols-[minmax(0,7rem)_minmax(0,1fr)] sm:gap-3">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0 space-y-1 [overflow-wrap:anywhere]">{children}</dd>
    </div>
  );
}

// Does is what the agent will do; a line without anything to say is not there.
export function Does({ s }: { s: PublishSummary }) {
  const t = useT();
  const u = t.publish;
  const systems = s.systems ?? [];
  const of = (effect: string) => systems.flatMap((y) => y.functions.filter((f) => f.effect === effect).map((f) => ({ y, f })));
  const [reads, changes] = [of("read"), of("change")];
  // what no system of the installation knows is told by its name: whether it reads or changes is not guessed
  const other = s.tools.flatMap((x) => (systems.some((y) => y.name === x.tool) ? [] : x.functions.length ? x.functions.map((f) => `${x.tool}.${f}`) : [x.tool]));
  const events = s.launches.filter((l) => !l.startsWith("schedule:")).map((l) => l.split(":")[0]);
  const starts = [...new Set(events)];
  return (
    <dl className="space-y-2.5 text-ui">
      {(!!s.schedules?.length || starts.length > 0) && (
        <Row label={u.starts}>
          {s.schedules?.map((x) => (
            <p key={`${x.connection} ${x.scenario} ${x.cron}`}>
              {whenWords(x.cron, t) ?? u.when.other} <Tech>{x.cron}</Tech> <span className="text-small text-faint">{x.tz}</span>
            </p>
          ))}
          {starts.map((x) => (
            <p key={x}>{u.launch[x] ?? x}</p>
          ))}
        </Row>
      )}
      {[
        { label: u.reads, list: reads },
        { label: u.changes, list: changes },
      ].map(
        ({ label, list }) =>
          list.length > 0 && (
            <Row key={label} label={label}>
              {list.map(({ y, f }) => (
                <p key={`${y.name}.${f.name}`}>
                  {y.title}: {f.title} <Tech>{f.name}</Tech>
                  {f.effect === "change" && <span className="block text-small text-muted-foreground">{f.mode === "auto" ? u.byItself : u.asks}</span>}
                </p>
              ))}
            </Row>
          ),
      )}
      {!!s.access?.sources?.length && (
        <Row label={u.sees}>
          <p>{u.seen[s.access.visible_to]}</p>
          {s.access.visible_to !== "owner" && s.access.sources.every((x) => x.users.length + x.groups.length > 0) && <p className="text-small text-muted-foreground">{u.seenNamed}</p>}
          {s.access.visible_to === "owner" && <p className="text-small text-muted-foreground">{u.seenHow}</p>}
        </Row>
      )}
      {other.length > 0 && (
        <Row label={u.calls}>
          {other.map((x) => (
            <p key={x}>
              <Tech>{x}</Tech>
            </p>
          ))}
        </Row>
      )}
    </dl>
  );
}

// Folded holds what few people read: the package, the model, the scripts.
export function Folded({ label, children }: { label: string; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <section className="border-t">
      <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex w-full items-center gap-1.5 px-4 py-2.5 text-left text-ui text-muted-foreground hover:text-foreground">
        {label}
        <ChevronDown size={14} className={cn("transition-transform", open && "rotate-180")} aria-hidden />
      </button>
      <Collapse open={open} id={id}>
        <div className="px-4 pb-3">{children}</div>
      </Collapse>
    </section>
  );
}

type Step = "channel" | "send" | "code";

// Places asks where the answers of a new agent go while it is in shadow. A choice is a part of what people confirm:
// the core closes the confirmation that is open and opens one with the channel in it.
export function Places({ d, wait, mine }: { d: Draft; wait: Wait; mine: boolean }) {
  const list = (wait.summary?.places ?? []).filter((p) => p.needed);
  return list.map((p) => <Place key={p.connection} d={d} wait={wait} place={p} many={list.length > 1} mine={mine} />);
}

function Place({ d, wait, place, many, mine }: { d: Draft; wait: Wait; place: PublishPlace; many: boolean; mine: boolean }) {
  const t = useT();
  const u = t.publish;
  const [step, setStep] = useState<Step>();
  const [ref, setRef] = useState("");
  const [asked, setAsked] = useState<PlaceAsked>();
  const [code, setCode] = useState("");
  const [working, setBusy] = useState(false);
  const busy = working || (!!d.moving && !!d.replacing);
  const [error, setError] = useState<string>();
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => void (alive.current = false);
  }, []);
  const mineNow = place.title?.startsWith("@");
  const at = step === "code" || step === "send" ? (asked?.title.startsWith("@") ? "me" : "channel") : (step ?? (!place.channel ? "journal" : mineNow ? "me" : "channel"));
  const doing = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(undefined);
    try {
      await f();
    } catch (e) {
      const bot = e instanceof ApiError && typeof e.body.bot === "string" ? e.body.bot : "";
      if (alive.current) setError(e instanceof ApiError ? (e.code === "channel_not_found" ? u.notFound(bot) : (u.error[e.code] ?? t.settings.error[e.code] ?? e.message)) : String(e));
    }
    if (alive.current) setBusy(false);
  };
  // choose asks for the publication again with the channel; without one the answers stay in the journal
  const choose = async (channel?: string) => {
    const places = Object.fromEntries((wait.summary?.places ?? []).flatMap((p) => (p.connection === place.connection ? (channel ? [[p.connection, channel]] : []) : p.channel ? [[p.connection, p.channel]] : [])));
    await startTransition(wait.to!, places);
    if (alive.current) setStep(undefined);
  };
  // look finds the place and sends nothing: a code goes only by its own button, and one sent before is still good
  const look = (channel: string) =>
    doing(async () => {
      const r = await lookPlace("draft", channel, d.id);
      if (r.confirmed) return choose(r.channel);
      setAsked(r);
      setCode("");
      setStep(r.waiting ? "code" : "send");
    });
  const send = () =>
    doing(async () => {
      const r = await sendPlaceCode("draft", asked!.channel, d.id);
      if (r.confirmed) return choose(r.channel);
      setCode("");
      setStep("code");
    });
  const chip = (on: boolean) =>
    cn("min-h-8 max-w-full rounded-lg border px-2.5 py-1 text-left text-ui transition-colors [overflow-wrap:anywhere] disabled:cursor-default", on ? "border-foreground bg-accent text-foreground" : "text-muted-foreground enabled:hover:bg-accent enabled:hover:text-foreground");
  const reply = place.reply_title || place.reply;
  return (
    <section aria-label={u.where} aria-busy={busy} className="border-t px-4 py-3">
      <h4 className="text-item font-medium">{many ? u.whereOf(place.connection) : u.where}</h4>
      <p className="mt-0.5 text-ui text-muted-foreground">{reply ? u.whereReply(reply) : u.whereText}</p>
      <div role="group" aria-label={u.where} className="mt-2.5 flex flex-wrap gap-1.5">
        <button type="button" aria-pressed={at === "me"} disabled={!mine || busy} onClick={() => at !== "me" && void look("@me")} className={chip(at === "me")}>
          {mineNow ? u.toMe(place.title!) : u.toMe(at === "me" && asked ? asked.title : "")}
        </button>
        <button type="button" aria-pressed={at === "channel"} disabled={!mine || busy} onClick={() => (setStep("channel"), setError(undefined))} className={chip(at === "channel")}>
          {place.channel && !mineNow ? u.toThis(place.title || place.channel) : u.toChannel}
        </button>
        <button type="button" aria-pressed={at === "journal"} disabled={!mine || busy} onClick={() => (place.channel ? void doing(() => choose()) : setStep(undefined), setError(undefined))} className={chip(at === "journal")}>
          {u.toJournal}
        </button>
      </div>
      {step === "channel" && (
        <form
          className="mt-2.5 flex items-start gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (ref.trim()) void look(ref.trim());
          }}
        >
          <div className="min-w-0 flex-1">
            <Input label={u.channel} hideLabel autoFocus autoComplete="off" placeholder={u.channel} value={ref} onChange={(e) => setRef(e.target.value)} />
          </div>
          <Button type="submit" variant="secondary" disabled={busy || !ref.trim()} loading={busy}>
            {u.find}
          </Button>
        </form>
      )}
      {step === "send" && asked && (
        <div className="mt-2.5 flex flex-wrap items-center gap-x-3 gap-y-2">
          <p className="min-w-0 flex-1 basis-64 text-ui text-muted-foreground [overflow-wrap:anywhere]">{asked.title.startsWith("@") ? u.sendMe(asked.title) : u.sendIn(asked.title || asked.channel)}</p>
          <Button variant="secondary" size="sm" disabled={busy} loading={busy} onClick={() => void send()}>
            {u.send}
          </Button>
        </div>
      )}
      {step === "code" && asked && (
        <form
          className="mt-2.5"
          onSubmit={(e) => {
            e.preventDefault();
            void doing(async () => {
              await confirmPlace("draft", asked.channel, code, d.id);
              await choose(asked.channel);
            });
          }}
        >
          <p className="mb-2 text-ui text-muted-foreground">{asked.title.startsWith("@") ? u.codeMe(asked.title) : u.codeIn(asked.title || asked.channel)}</p>
          <div className="flex flex-wrap items-start gap-2">
            <div className="w-32">
              <Input label={u.code} hideLabel autoFocus placeholder={u.code} inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ""))} />
            </div>
            <Button type="submit" variant="secondary" disabled={busy || code.length !== 6} loading={busy}>
              {u.confirm}
            </Button>
            <Button type="button" variant="ghost" disabled={busy} onClick={() => void send()}>
              {u.sendAgain}
            </Button>
          </div>
        </form>
      )}
      {error && (
        <p role="alert" className="mt-2 text-ui text-destructive">
          {error}
        </p>
      )}
    </section>
  );
}
