import { useState } from "react";
import { Button } from "../arc/button/button";
import { Textarea } from "../arc/textarea/textarea";
import { Collapse } from "../blocks/Collapse";
import { useT } from "@/i18n";
import type { Question } from "@/lib/api";
import { answerQuestions, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { asksOf, stepNow, wayOf } from "./next";

// What only a person can answer before the agent is built (spec 032): the questions of the package with their
// ready answers. The core writes them down and goes on with the preparation by itself, no message is sent.

// What the person has said to a question so far; a question that reads otherwise now starts anew.
type Said = { option?: string; own?: string };
const keyOf = (q: Question) => `${q.id} ${q.text}`;
const answerOf = (s: Said | undefined) => (s?.option ? { option: s.option } : s?.own?.trim() ? { text: s.own.trim() } : undefined);

// QuestionCard stands over the prompt box while questions are open. Who has no part in the draft reads them.
export function QuestionCard({ d }: { d: Draft }) {
  const t = useT().prepare;
  const asks = asksOf(d);
  const [said, setSaid] = useState<Record<string, Said>>({});
  const [busy, setBusy] = useState(false);
  const mine = d.members.some((m) => m.person === d.me);
  const running = !!d.rooms.find((r) => r.id === d.room)?.running;
  const answers = Object.fromEntries(asks.flatMap((q) => (answerOf(said[keyOf(q)]) ? [[q.id, answerOf(said[keyOf(q)])!]] : [])));
  const given = Object.keys(answers).length;
  const all = given === asks.length;
  const send = async () => {
    setBusy(true);
    await answerQuestions(wayOf(d)!.tr.to, answers);
    setBusy(false);
  };
  return (
    <Collapse open={asks.length > 0}>
      {asks.length > 0 && (
        <section aria-label={t.questions(asks.length)} className="mx-auto mb-4 flex max-h-[min(56dvh,560px)] w-full max-w-[680px] flex-col overflow-hidden rounded-xl border bg-card shadow-[var(--elevation-raised)]">
          <header className="shrink-0 px-4 py-2.5" role="status">
            <h4 className="text-item font-medium">{t.questions(asks.length)}</h4>
            <p className="text-ui text-muted-foreground">{mine ? t.questionsThen : t.questionsOthers}</p>
          </header>
          <ul className="min-h-0 flex-1 divide-y overflow-y-auto border-t">
            {asks.map((q) => (
              <Ask key={keyOf(q)} q={q} said={said[keyOf(q)] ?? {}} locked={!mine || busy} onSay={(x) => setSaid((s) => ({ ...s, [keyOf(q)]: x }))} />
            ))}
          </ul>
          {mine && (
            <footer className="flex shrink-0 justify-end border-t px-4 py-2.5">
              <Button size="sm" variant={stepNow(d).kind === "questions" && (all || !given) ? "primary" : "secondary"} disabled={!given || busy || running} loading={busy} onClick={() => void send()}>
                {all || !given ? t.answerAll : t.answer}
              </Button>
            </footer>
          )}
        </section>
      )}
    </Collapse>
  );
}

function Ask({ q, said, locked, onSay }: { q: Question; said: Said; locked: boolean; onSay: (s: Said) => void }) {
  const t = useT().prepare;
  // without ready answers there is only one's own; with them it opens on its button
  const own = !q.options.length || said.own !== undefined;
  const chip = (on: boolean) =>
    cn(
      "min-h-8 max-w-full rounded-lg border px-2.5 py-1 text-left text-ui transition-colors [overflow-wrap:anywhere] disabled:cursor-default",
      on ? "border-foreground bg-accent text-foreground" : "text-muted-foreground enabled:hover:bg-accent enabled:hover:text-foreground",
    );
  return (
    <li className="px-4 py-3">
      <p className="text-item font-medium [overflow-wrap:anywhere]">{q.text}</p>
      {q.hint && <p className="mt-0.5 text-ui text-muted-foreground [overflow-wrap:anywhere]">{q.hint}</p>}
      {q.options.length > 0 && (
        <div role="group" aria-label={q.text} className="mt-2.5 flex flex-wrap gap-1.5">
          {q.options.map((o) => (
            <button key={o.label} type="button" aria-pressed={said.option === o.label} disabled={locked} onClick={() => onSay(said.option === o.label ? {} : { option: o.label })} className={chip(said.option === o.label)}>
              {o.label}
              {o.suggested && <span className="ml-1.5 text-small text-faint">{t.suggested}</span>}
            </button>
          ))}
          {q.own && !locked && (
            <button type="button" aria-pressed={own} onClick={() => onSay(own ? {} : { own: "" })} className={chip(own)}>
              {t.ownAnswer}
            </button>
          )}
        </div>
      )}
      {own && !(locked && !said.own) && (
        <div className="mt-2.5">
          <Textarea hideLabel label={`${t.ownAnswer}: ${q.text}`} rows={2} style={{ minHeight: 60 }} maxLength={2000} autoFocus={q.options.length > 0} disabled={locked} value={said.own ?? ""} onChange={(e) => onSay({ own: e.target.value })} placeholder={t.ownHint} />
        </div>
      )}
    </li>
  );
}
