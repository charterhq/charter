import { ChevronDown, CircleAlert, LoaderCircle, Minus, Play } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { Button } from "../arc/button/button";
import { Collapse } from "../blocks/Collapse";
import { formatDateTime, useT } from "@/i18n";
import { ApiError, draftTrials, tryOnInput, type InputTrial, type InputTrials } from "@/lib/api";
import { cn } from "@/lib/utils";

// Trials are what the draft answers on the inputs that came: a line each, open to read whole (spec 031, slice 2).
// Nothing of it changes another system. Only the one who made the draft reads them.

const goes = (t: InputTrial) => t.state === "queued" || t.state === "running";

// useTrials reads the trials of a draft and reads them again: often while one of them goes, now and then for what
// comes meanwhile.
export function useTrials(object: string, on: boolean, key: string) {
  const [data, setData] = useState<InputTrials>();
  const last = useRef(0);
  const load = useCallback(() => {
    const n = ++last.current; // an answer that comes after a later one is dropped
    return draftTrials(object).then((x) => void (n === last.current && setData(x)), () => undefined);
  }, [object]);
  useEffect(() => {
    if (on) void load();
  }, [on, load, key]);
  const going = !!data?.items.some(goes);
  useEffect(() => {
    if (!on) return;
    const t = setInterval(() => document.hidden || void load(), going ? 2000 : 15000);
    return () => clearInterval(t);
  }, [on, going, load]);
  return { data, load };
}

// held is why the preparation did not start some of them; real: nothing starts them by itself, a person does.
export function Trials({ object, data, load, held, real, className = "border-t" }: { object: string; data: InputTrials; load: () => void; held?: string; real?: boolean; className?: string }) {
  const t = useT().trials;
  const fresh = data.items.filter((x) => !x.stale || goes(x));
  const [give, setGive] = useState(false);
  const [asked, setAsked] = useState<{ held: string; none: boolean }>();
  const [busy, setBusy] = useState(false);
  if (!data.can_try) return null;
  const why = asked ? asked.held : held;
  const none = !fresh.length && !why && (asked ? asked.none : !real && !data.items.length);
  const again = !fresh.some(goes) && !none && (!!why || !fresh.length);
  const start = async () => {
    setBusy(true);
    try {
      const r = await tryOnInput(object, { real: true });
      setAsked({ held: r.held, none: !r.ids?.length });
      load();
    } catch {
      setAsked({ held: "error", none: false });
    }
    setBusy(false);
  };
  return (
    <div className={className}>
      <h5 className="px-4 pb-1 pt-2.5 text-ui text-muted-foreground">{fresh.length ? t.title : none ? t.none : t.before}</h5>
      <ul className="max-h-[26vh] overflow-y-auto">
        {fresh.map((x) => (
          <Row key={x.id} x={x} />
        ))}
      </ul>
      {why && <p className="px-4 py-1.5 text-small text-muted-foreground">{t.held[why as keyof typeof t.held] ?? t.held.error}</p>}
      {again && (
        <div className="px-4 py-1.5">
          <Button size="sm" variant="secondary" loading={busy} disabled={busy} onClick={() => void start()}>
            {t.again}
          </Button>
        </div>
      )}
      {data.takes.length > 0 && (
        <div className="px-4 pb-3 pt-1.5">
          <button type="button" aria-expanded={give} onClick={() => setGive(!give)} className="text-ui underline-offset-2 hover:underline">
            {t.give}
          </button>
          <Collapse open={give}>{give && <Give object={object} takes={data.takes} after={() => (setGive(false), load())} />}</Collapse>
        </div>
      )}
    </div>
  );
}

function Row({ x }: { x: InputTrial }) {
  const t = useT().trials;
  const [open, setOpen] = useState(false);
  const id = useId();
  const failed = x.state === "failed";
  const says = goes(x) ? t.going : failed ? (x.reason === "unread" ? t.unread : t.failed) : (x.outcome?.label ?? firstLine(x.answer) ?? t.noAnswer);
  const does = x.state !== "done" ? undefined : x.actions?.length ? t.would : x.acts ? t.nothing : undefined;
  return (
    <li className="border-t first:border-t-0">
      <button type="button" aria-expanded={open} aria-controls={id} disabled={goes(x)} onClick={() => setOpen(!open)} className="flex w-full items-start gap-2.5 px-4 py-2 text-left hover:bg-accent/50 disabled:hover:bg-transparent">
        <span className="mt-[3px] shrink-0">
          {goes(x) ? (
            <LoaderCircle size={14} className="animate-spin text-muted-foreground motion-reduce:animate-none" aria-hidden />
          ) : failed ? (
            <CircleAlert size={14} className="text-destructive" aria-hidden />
          ) : x.actions?.length || !x.acts ? (
            <Play size={14} className="text-success" aria-hidden />
          ) : (
            <Minus size={14} className="text-warning" aria-hidden />
          )}
        </span>
        <span className="min-w-0 flex-1">
          <span className="block truncate text-ui">{x.title || formatDateTime(x.at)}</span>
          <span className="line-clamp-2 text-small text-muted-foreground [overflow-wrap:anywhere]">
            {says}
            {does && ` · ${does}`}
          </span>
        </span>
        {!goes(x) && <ChevronDown size={14} className={cn("mt-1 shrink-0 text-muted-foreground transition-transform", open && "rotate-180")} aria-hidden />}
      </button>
      <Collapse open={open} id={id}>
        {open && (
          <div className="space-y-2.5 px-4 pb-3 pl-[42px] text-ui">
            {x.detail && <p className="text-muted-foreground [overflow-wrap:anywhere]">{x.detail}</p>}
            {x.answer && <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{plain(x.answer)}</p>}
            {x.actions?.map((a) => (
              <div key={a.id}>
                <p className="text-muted-foreground">{t.wouldCall(a.title === a.id ? a.function : a.title)}</p>
                <dl className="mt-1 space-y-1 rounded-lg border bg-surface/60 px-3 py-2">
                  {Object.entries(a.args ?? {}).map(([k, v]) => (
                    <div key={k}>
                      <dt className="text-small text-muted-foreground">{k}</dt>
                      <dd className="whitespace-pre-wrap [overflow-wrap:anywhere]">{typeof v === "string" ? v : JSON.stringify(v, null, 2)}</dd>
                    </div>
                  ))}
                </dl>
              </div>
            ))}
          </div>
        )}
      </Collapse>
    </li>
  );
}

// plain is an answer without the marks of the chat it is written for.
const plain = (s: string) => s.replace(/\*\*|`|^#+ /gm, "").replace(/^_(.+)_$/gm, "$1").trim();
const firstLine = (s?: string) => (s ? plain(s).split("\n").find((l) => l.trim()) : undefined);

// Give is an input of the person's own: a text when the scenario takes one, else its JSON.
function Give({ object, takes, after }: { object: string; takes: InputTrials["takes"]; after: () => void }) {
  const t = useT().trials;
  const [at, setAt] = useState(0);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const s = takes[at];
  const id = useId();
  const go = async () => {
    let body: { scenario: string; text?: string; input?: unknown };
    if (s.text) body = { scenario: s.scenario, text: value };
    else
      try {
        body = { scenario: s.scenario, input: JSON.parse(value) };
      } catch {
        return setError(t.notJson);
      }
    setBusy(true);
    setError(undefined);
    try {
      await tryOnInput(object, body);
      after();
    } catch (e) {
      setError(e instanceof ApiError && Array.isArray(e.body.problems) ? (e.body.problems as string[]).join("; ") : e instanceof Error ? e.message : String(e));
      setBusy(false);
    }
  };
  return (
    <div className="space-y-2 pt-2">
      {takes.length > 1 && (
        <select value={at} onChange={(e) => setAt(Number(e.target.value))} aria-label={t.what} className="h-8 rounded-lg border bg-card px-2 text-ui">
          {takes.map((x, i) => (
            <option key={x.scenario} value={i}>
              {x.title || x.scenario}
            </option>
          ))}
        </select>
      )}
      <label htmlFor={id} className="block text-small text-muted-foreground">
        {s.text ? t.text : t.json(fields(s.schema))}
      </label>
      <textarea id={id} rows={4} value={value} onChange={(e) => setValue(e.target.value)} className={cn("w-full rounded-lg border bg-card px-3 py-2 text-ui outline-none focus-visible:ring-2 focus-visible:ring-ring", !s.text && "font-mono text-small")} />
      {error && (
        <p role="alert" className="text-small text-destructive [overflow-wrap:anywhere]">
          {error}
        </p>
      )}
      <Button size="sm" loading={busy} disabled={busy || !value.trim()} onClick={() => void go()}>
        {t.try}
      </Button>
    </div>
  );
}

const fields = (schema: unknown) => Object.keys((schema as { properties?: object } | undefined)?.properties ?? {}).join(", ");
